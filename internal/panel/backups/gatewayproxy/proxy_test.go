package gatewayproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/halvo/halvo/internal/shared/ids"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func writeTestCredentials(t *testing.T, budgets string, passwords map[string]string) {
	t.Helper()
	var data strings.Builder
	for id, password := range passwords {
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&data, "%s:%s\n", id, hash)
	}
	if err := writePanelFile(filepath.Join(filepath.Dir(budgets), "htpasswd"), []byte(data.String())); err != nil {
		t.Fatal(err)
	}
}

func newTestProxy(t *testing.T, bound, total, free int64, tr http.RoundTripper) (*Proxy, string) {
	t.Helper()
	dir := t.TempDir()
	id := ids.New(ids.BackupRepository)
	b := Budgets{Revision: 1, MaxBytes: &total, MinFreeBytes: 5, DiskRoot: dir, Repositories: map[string]Budget{id: {Bound: bound}}}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "budgets.json")
	writeTestCredentials(t, file, map[string]string{id: "fixture"})
	if err := writePanelFile(file, data); err != nil {
		t.Fatal(err)
	}
	if tr == nil {
		tr = transportFunc(func(r *http.Request) (*http.Response, error) {
			var err error
			if r.Body != nil {
				_, err = io.Copy(io.Discard, r.Body)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, err
		})
	}
	p, err := New(Config{BudgetsFile: file, StateFile: filepath.Join(dir, "state.json"), Transport: tr, FreeBytes: func() (int64, error) { return free, nil }})
	if err != nil {
		t.Fatal(err)
	}
	return p, id
}

// objectID names an object by the SHA-256 of its bytes, as restic does (TASK-0472).
func objectID(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func upload(p *Proxy, id string, size int64) int {
	body := strings.Repeat("x", int(size))
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/"+id+"/data/"+objectID([]byte(body)), strings.NewReader(body))
	r.SetBasicAuth(id, "fixture")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w.Code
}

// AC: SPEC-0006 AC-53
func TestBudgetBoundariesAndRestart(t *testing.T) {
	for _, tt := range []struct {
		name               string
		bound, total, free int64
		size               int64
		want               int
	}{
		{"repository", 10, 100, 100, 11, 507}, {"target", 100, 10, 100, 11, 507}, {"reserve", 100, 100, 15, 11, 507},
		{"exact", 10, 10, 15, 10, 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, id := newTestProxy(t, tt.bound, tt.total, tt.free, nil)
			if got := upload(p, id, tt.size); got != tt.want {
				t.Fatalf("status %d want %d", got, tt.want)
			}
			if tt.want == 200 {
				p2, err := New(p.cfg)
				if err != nil {
					t.Fatal(err)
				}
				if got := upload(p2, id, 1); got != 507 {
					t.Fatalf("restart released bytes: %d", got)
				}
			}
			info, err := os.Stat(p.cfg.StateFile)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("counter permissions: %v", err)
			}
		})
	}
}

// AC: SPEC-0006 AC-53
func TestPartialUploadRemainsCharged(t *testing.T) {
	tr := transportFunc(func(r *http.Request) (*http.Response, error) {
		b := make([]byte, 3)
		_, err := io.ReadFull(r.Body, b)
		return &http.Response{StatusCode: 400, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, err
	})
	p, id := newTestProxy(t, 10, 100, 100, tr)
	if got := upload(p, id, 8); got != 400 {
		t.Fatal(got)
	}
	if p.Usage()[id].Used != 3 {
		t.Fatalf("partial usage: %+v", p.Usage())
	}
	p2, err := New(p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if p2.Usage()[id].Used != 3 {
		t.Fatal("lost partial bytes on restart")
	}
	if got := upload(p2, id, 8); got != 507 {
		t.Fatal(got)
	}
}

// AC: SPEC-0006 AC-53
func TestConcurrentAdmissionAndCrashReservation(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	tr := transportFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-release
		_, err := io.Copy(io.Discard, r.Body)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, err
	})
	p, id := newTestProxy(t, 10, 100, 100, tr)
	var wg sync.WaitGroup
	wg.Go(func() { upload(p, id, 8) })
	<-started
	if got := upload(p, id, 3); got != 507 {
		t.Fatal(got)
	}
	// Simulated process loss while the upload is still in flight: only the
	// state file survives, so the entire reservation must stay charged.
	p2, err := New(p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if p2.Usage()[id].Used != 8 {
		t.Fatal("crash lost reservation")
	}
	close(release)
	wg.Wait()
	if got := p.Usage()[id]; got.Used != 8 || got.InFlight != 0 {
		t.Fatalf("usage %+v", got)
	}
}

// AC: SPEC-0006 AC-53
// AC: SPEC-0006 AC-61
func TestGatewayLayoutAndChunked(t *testing.T) {
	p, id := newTestProxy(t, 100, 100, 100, nil)
	for _, path := range []string{
		"/" + id + "/sub/config", "/" + id + "/../config", "/" + id + "/%2e%2e/config", "/" + id + "/%63onfig", "/" + id + "/data/bb/" + strings.Repeat("a", 64),
		"/" + id + "/snapshots/short", "/.halvo-recovery/file", "/" + id + "//config", "/" + id + "/keys/" + strings.Repeat("a", 64) + "/",
	} {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/"+id+"/config", io.NopCloser(strings.NewReader("x")))
	r.ContentLength = -1
	r.SetBasicAuth(id, "fixture")
	r.TransferEncoding = []string{"chunked"}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != 411 {
		t.Fatal(w.Code)
	}
	for _, path := range []string{"/" + id + "/", "/" + id + "/keys/", "/" + id + "/snapshots/", "/" + id + "/data/" + strings.Repeat("a", 64)} {
		if _, ok := Layout(httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)); !ok {
			t.Errorf("valid layout rejected: %s", path)
		}
	}
}

func TestMeasurementNeverReleasesConcurrentUploads(t *testing.T) {
	p, id := newTestProxy(t, 100, 100, 100, nil)
	if upload(p, id, 10) != 200 {
		t.Fatal("initial upload failed")
	}
	// The panel captures the monotonic watermark before scanning storage.
	before := p.Usage()[id].Uploaded
	if upload(p, id, 10) != 200 {
		t.Fatal("concurrent upload failed")
	}
	b, err := readJSON[Budgets](p.cfg.BudgetsFile)
	if err != nil {
		t.Fatal(err)
	}
	b.Revision++
	b.Used = 10
	b.UploadedAtStart = before
	b.Repositories[id] = Budget{Bound: 100, Used: 10, UploadedAtStart: before}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePanelFile(p.cfg.BudgetsFile, data); err != nil {
		t.Fatal(err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := p.Usage()[id].Used; got != 20 {
		t.Fatalf("measurement released a concurrent upload: %d", got)
	}
	// Repeated HUP of the same snapshot is idempotent.
	if upload(p, id, 5) != 200 {
		t.Fatal("next upload failed")
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := p.Usage()[id].Used; got != 25 {
		t.Fatalf("repeated measurement released bytes: %d", got)
	}
}

func TestReloadAppliesBoundsRepositoriesAndRefusalAcksDuringUpload(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	tr := transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.ContentLength == 8 {
			close(started)
			<-release
		}
		_, err := io.Copy(io.Discard, r.Body)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, err
	})
	p, id := newTestProxy(t, 100, 1000, 1000, tr)
	var wg sync.WaitGroup
	wg.Go(func() { upload(p, id, 8) })
	<-started
	var stop sync.Once
	finish := func() { stop.Do(func() { close(release) }); wg.Wait() }
	t.Cleanup(finish)
	if got := upload(p, id, 101); got != 507 {
		t.Fatal(got)
	}
	j, err := ReadRefusals(p.cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	other := ids.New(ids.BackupRepository)
	writeTestCredentials(t, p.cfg.BudgetsFile, map[string]string{id: "fixture", other: "fixture"})
	b := p.budgets
	b.Repositories = map[string]Budget{id: {Bound: 5}, other: {Bound: 20, Used: 2}}
	b.Revision++
	b.Used = 2
	b.RefusalAckJournalID, b.RefusalAckSequence = j.ID, j.Through
	data, err := json.Marshal(b)
	if err != nil || writePanelFile(p.cfg.BudgetsFile, data) != nil {
		t.Fatal("budgets")
	}
	if err := p.Reload(); err != nil {
		t.Fatalf("in-flight upload blocked configuration reload: %v", err)
	}
	after, err := ReadRefusals(p.cfg.StateFile)
	if err != nil || len(after.Events) != 0 {
		t.Fatal("in-flight upload blocked refusal acknowledgment")
	}
	if got := upload(p, id, 1); got != 507 {
		t.Fatalf("new bound not active: %d", got)
	}
	if got := upload(p, other, 1); got != 200 {
		t.Fatalf("new repository not active: %d", got)
	}
	if u := p.Usage()[id]; u.InFlight != 8 || u.Used != 0 {
		t.Fatalf("reload released or reset a live reservation: %+v", u)
	}
	state, err := readJSON[counters](p.cfg.StateFile)
	if err != nil || state.AppliedRevision != 2 || state.Revision != 1 {
		t.Fatal("applied configuration acknowledgment waited for measurement")
	}
	finish()
	state, err = readJSON[counters](p.cfg.StateFile)
	if err != nil || state.Revision != 2 || state.Repos[id] != 8 || state.Repos[other] != 3 || state.Used != 11 {
		t.Fatalf("deferred measurement was lost or released bytes: %+v %v", state, err)
	}
}

func TestRepositoryMeasurementReconcilesWhileAnotherRepositoryUploads(t *testing.T) {
	started := make(chan int64, 2)
	releaseA, releaseB := make(chan struct{}), make(chan struct{})
	p, a := newTestProxy(t, 100, 100, 1000, transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.ContentLength == 6 {
			started <- 6
			<-releaseA
		}
		if r.ContentLength == 7 {
			started <- 7
			<-releaseB
		}
		_, err := io.Copy(io.Discard, r.Body)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, err
	}))
	b := ids.New(ids.BackupRepository)
	budgets := p.budgets
	budgets.Repositories[b] = Budget{Bound: 100}
	data, _ := json.Marshal(budgets)
	if err := writePanelFile(p.cfg.BudgetsFile, data); err != nil {
		t.Fatal(err)
	}
	writeTestCredentials(t, p.cfg.BudgetsFile, map[string]string{a: "fixture", b: "fixture"})
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := upload(p, a, 8); got != 200 {
		t.Fatal(got)
	}
	doneA, doneB := make(chan int, 1), make(chan int, 1)
	var wg sync.WaitGroup
	wg.Go(func() { doneA <- upload(p, a, 6) })
	wg.Go(func() { doneB <- upload(p, b, 7) })
	<-started
	<-started
	var onceA, onceB sync.Once
	t.Cleanup(func() { onceA.Do(func() { close(releaseA) }); onceB.Do(func() { close(releaseB) }); wg.Wait() })
	budgets.Revision = 2
	budgets.UploadedAtStart = 8
	budgets.Repositories[a] = Budget{Bound: 100, UploadedAtStart: 8}
	data, _ = json.Marshal(budgets)
	if err := writePanelFile(p.cfg.BudgetsFile, data); err != nil {
		t.Fatal(err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	onceA.Do(func() { close(releaseA) })
	if status := <-doneA; status != 200 {
		t.Fatal(status)
	}
	if u := p.Usage()[a]; u.Used != 6 || u.InFlight != 0 {
		t.Fatalf("repository reset waited for target idle: %+v", u)
	}
	if u := p.Usage()[b]; u.InFlight != 7 {
		t.Fatal("other repository reservation was released")
	}
	if status := upload(p, a, 85); status != 200 {
		t.Fatalf("quiescent repository did not release its target charge: %d", status)
	}
	onceB.Do(func() { close(releaseB) })
	if status := <-doneB; status != 200 {
		t.Fatal(status)
	}
	state, err := readJSON[counters](p.cfg.StateFile)
	if err != nil || state.Used != 98 || state.Repos[a] != 91 || state.Repos[b] != 7 || state.Revision != 2 {
		t.Fatalf("final mixed-revision accounting: %+v %v", state, err)
	}
}

func TestConfiguredGatewayPathPrefix(t *testing.T) {
	p, id := newTestProxy(t, 100, 100, 100, nil)
	cfg := p.cfg
	cfg.PathPrefix = "/restic"
	cfg.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/"+id+"/config" {
			t.Errorf("forwarded path %q", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path   string
		status int
	}{{"/restic/" + id + "/config", 200}, {"/" + id + "/config", 403}, {"/other/" + id + "/config", 403}, {"/restic%2f" + id + "/config", 403}, {"/restic/" + id + "/sub/config", 403}} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, test.path, nil)
		r.SetBasicAuth(id, "fixture")
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != test.status {
			t.Errorf("%s: %d", test.path, w.Code)
		}
	}
}

// An upstream can still be completing an accepted request when its proxy dies.
// Measurement alone does not prove that writer has ended.
func TestOrphanReservationsRequireBackendEndProof(t *testing.T) {
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprint(ended), func(t *testing.T) {
			p, id := newTestProxy(t, 10, 100, 100, nil)
			state := counters{Revision: 1, Used: 8, Repos: map[string]int64{id: 8}, Uploaded: map[string]int64{id: 8}, TotalUploaded: 8, Reserved: map[string]int64{id: 8}}
			data, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := writePanelFile(p.cfg.StateFile, data); err != nil {
				t.Fatal(err)
			}
			cfg := p.cfg
			cfg.RecoveredRequestsEnded = ended
			recovered, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			b := p.budgets
			b.Revision = 2
			b.UploadedAtStart = 8
			b.Repositories[id] = Budget{Bound: 10, UploadedAtStart: 8}
			data, err = json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			if err := writePanelFile(cfg.BudgetsFile, data); err != nil {
				t.Fatal(err)
			}
			if err := recovered.Reload(); err != nil {
				t.Fatal(err)
			}
			want := int64(8)
			if ended {
				want = 0
			}
			if got := recovered.Usage()[id].Used; got != want {
				t.Fatalf("usage=%d want=%d", got, want)
			}
		})
	}
}

func TestMeasurementWatermarkExcludesLiveReservations(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	tr := transportFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-release
		_, err := io.Copy(io.Discard, r.Body)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, err
	})
	p, id := newTestProxy(t, 100, 100, 100, tr)
	done := make(chan int, 1)
	go func() { done <- upload(p, id, 8) }()
	<-entered
	mark, err := ReadWatermark(p.cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	if mark.TotalUploaded != 0 || mark.Uploaded[id] != 0 {
		t.Fatal("unwritten reservation became a measurement watermark")
	}
	close(release)
	if status := <-done; status != 200 {
		t.Fatal(status)
	}
	b := p.budgets
	b.Revision = 2
	b.Used = 3
	b.UploadedAtStart = mark.TotalUploaded
	b.Repositories[id] = Budget{Bound: 100, Used: 3, UploadedAtStart: mark.Uploaded[id]}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if writePanelFile(p.cfg.BudgetsFile, data) != nil {
		t.Fatal("write measurement")
	}
	if p.Reload() != nil {
		t.Fatal("reload")
	}
	if p.Usage()[id].Used < 8 {
		t.Fatal("measurement released bytes uploaded after its start")
	}
}

func TestWireAndStorageLayoutsAreDistinct(t *testing.T) {
	id := ids.New(ids.BackupRepository)
	hash := strings.Repeat("a", 64)
	for _, tt := range []struct {
		path          string
		wire, storage bool
	}{{"data/" + hash, true, false}, {"data/aa/" + hash, false, true}, {"data/bb/" + hash, false, false}, {"data/aa/nested/" + hash, false, false}, {"keys/" + hash, true, true}} {
		_, wire := Layout(httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/"+id+"/"+tt.path, nil))
		if wire != tt.wire || StorageLayout(id, tt.path) != tt.storage {
			t.Fatalf("layout %s", tt.path)
		}
	}
}
