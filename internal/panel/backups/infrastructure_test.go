package backups_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	backupfile "github.com/halvo/halvo/gen/backup"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

type gateway struct {
	mu     sync.Mutex
	syncs  int
	fail   bool
	frozen []string
}

func (g *gateway) Probe(context.Context, backups.Target) error {
	if g.fail {
		return errors.New("fixture-secret-external-error")
	}
	return nil
}
func (g *gateway) FreezeWrites(_ context.Context, _ backups.Target, repository string, _ time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.frozen = append(g.frozen, "freeze:"+repository)
	return nil
}
func (g *gateway) ThawWrites(_ backups.Target, repository string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.frozen = append(g.frozen, "thaw:"+repository)
	return nil
}
func (g *gateway) Sync(context.Context, backups.Target, []backups.Credential) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.syncs++
	if g.fail {
		return errors.New("fixture-secret-external-error")
	}
	return nil
}

type world struct {
	p                            *paneltest.Panel
	s                            *backups.Service
	subj                         authz.Subject
	cookie, node, server, target string
	root                         string
	runner                       *runner
}

func setup(t *testing.T) *world {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	admin := p.CreateUser("backupadmin", true)
	cookie := p.Login(admin)
	d := p.EnrollNode("backups")
	d.MustHello(t)
	server, _ := p.CreateServer(cookie, d.NodeID, admin.ID)
	s := p.App.Backups
	// The suites set ThrottleLimit/ThrottlePeriod directly, not the
	// settings store (SPEC-0010 D18, TASK-0092).
	s.ThrottleSettings = nil
	s.Gateway = &gateway{}
	s.ValidateEndpoint = func(context.Context, string, bool) ([]string, error) { return []string{"93.184.216.34"}, nil }
	s.Backend = backups.DiskBackend{}
	s.Recovery = cryptoFixture{}
	rr := &runner{keys: map[string][]backups.Key{}, snapshots: map[string]backups.Snapshot{}}
	s.Runner = rr
	root := t.TempDir()
	// SPEC-0012 D57: the suite's roots live below its temporary directory.
	s.DiskRootBases = []string{filepath.Dir(root)}
	u := "https://gateway.example.test"
	v, err := s.SaveTarget(t.Context(), paneltest.Subject(admin), "", backups.TargetInput{Name: "disk", Kind: openapi.GatewayDisk, Root: &root, GatewayURL: &u, IsDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	return &world{p: p, s: s, subj: paneltest.Subject(admin), cookie: cookie, node: d.NodeID, server: server, target: v.Id, root: root, runner: rr}
}
func (w *world) repository(t *testing.T) backups.Repository {
	t.Helper()
	var r backups.Repository
	err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		var err error
		r, err = w.s.EnsureRepositoryTx(t.Context(), tx, w.server)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// SPEC-0012 D57 (TASK-0157 F6): a gateway_disk root must lie below
// /srv/halvo-backups or /var/lib/halvo/backup-targets (the panel's
// ReadWritePaths=); any other root is a 422 validation_failed on /root.
func TestDiskRootsLieBelowTheBases(t *testing.T) {
	w := setup(t)
	w.s.DiskRootBases = nil
	u := "https://gateway-three.example.test"
	for _, root := range []string{"/srv/other", "/srv/halvo-backups", "/var/lib/halvo/backup-targets", "/var/lib/halvo/panel", "/srv/halvo-backups-x/a", w.root + "/x"} {
		_, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "outside", Kind: openapi.GatewayDisk, Root: &root, GatewayURL: &u})
		var p *problem.Error
		if problem.CodeOf(err) != apierrors.ValidationFailed || !errors.As(err, &p) || len(p.Fields) != 1 || p.Fields[0].Pointer != "/root" {
			t.Fatalf("%s: %v", root, err)
		}
	}
	// Review R1: no two targets share or nest their roots.
	w.s.DiskRootBases = []string{filepath.Dir(w.root)}
	for _, root := range []string{w.root, w.root + "/nested", filepath.Dir(w.root) + "/" + filepath.Base(w.root)} {
		_, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "overlap", Kind: openapi.GatewayDisk, Root: &root, GatewayURL: &u})
		if problem.CodeOf(err) != apierrors.ValidationFailed {
			t.Fatalf("overlapping %s: %v", root, err)
		}
	}
	w.s.DiskRootBases = nil
	for i, root := range []string{"/srv/halvo-backups/panel-disk", "/var/lib/halvo/backup-targets/a/b"} {
		if _, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: fmt.Sprintf("inside %d", i), Kind: openapi.GatewayDisk, Root: &root, GatewayURL: &u}); err != nil {
			t.Fatalf("%s: %v", root, err)
		}
	}
}

// Re-check N3: concurrent creates and updates with overlapping roots are
// serialized; exactly one of them is saved.
func TestConcurrentOverlappingRootsSaveOnce(t *testing.T) {
	w := setup(t)
	base := filepath.Dir(w.root)
	w.s.DiskRootBases = []string{base}
	u := "https://gateway-race.example.test"
	// Free targets to update into the contested root, created first.
	var spare []string
	for i := range 4 {
		root := filepath.Join(base, fmt.Sprintf("spare-%d", i))
		v, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: fmt.Sprintf("spare %d", i), Kind: openapi.GatewayDisk, Root: &root, GatewayURL: &u})
		if err != nil {
			t.Fatal(err)
		}
		spare = append(spare, v.Id)
	}
	contested := filepath.Join(base, "contested")
	roots := []string{contested, contested + "/nested", contested, contested + "/nested/deeper"}
	start := make(chan struct{})
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			root := roots[i%len(roots)]
			id := ""
			if i%2 == 1 {
				id = spare[i/2]
			}
			<-start
			_, err := w.s.SaveTarget(context.Background(), w.subj, id, backups.TargetInput{Name: fmt.Sprintf("racer %d", i), Kind: openapi.GatewayDisk, Root: &root, GatewayURL: &u})
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	saved := 0
	for err := range errs {
		switch {
		case err == nil:
			saved++
		case problem.CodeOf(err) != apierrors.ValidationFailed:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	var stored int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM backups.targets WHERE root = $1 OR root LIKE $1 || '/%'`, contested).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if saved != 1 || stored != 1 {
		t.Fatalf("%d saves succeeded, %d overlapping roots stored; want exactly one", saved, stored)
	}
}

// AC: SPEC-0006 AC-16
// AC: SPEC-0006 AC-27
func TestTargetsSecretsBindingAndDefault(t *testing.T) {
	w := setup(t)
	p := w.p
	resp := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/backup-targets", Cookie: w.cookie})
	if resp.Status != 200 {
		t.Fatalf("list %d %s", resp.Status, resp.Body)
	}
	if err := w.s.BindTarget(t.Context(), w.subj, w.node, &w.target); err != nil {
		t.Fatal(err)
	}
	_, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "second", Kind: openapi.NodeLocal, IsDefault: true})
	if err == nil {
		t.Fatal("two default targets")
	}
	r := w.repository(t)
	if err := w.s.DeleteTarget(t.Context(), w.subj, w.target); err == nil {
		t.Fatal("deleted target in use")
	}
	other := openapi.NodeLocal
	res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/backup-targets/" + w.target, Cookie: w.cookie, Body: map[string]any{"kind": other}})
	if res.Status != 409 {
		t.Fatalf("changed kind in use: %d %s", res.Status, res.Body)
	}
	plain := secret.New("s3-fixture-password-never-printed")
	u := "https://gateway.example.test"
	v, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "s3", Kind: openapi.GatewayS3, GatewayURL: &u, S3: &openapi.BackupTargetS3{Endpoint: "https://s3.example.test", Region: "test", Bucket: "bucket", AccessKeyId: "public-id"}, Secret: plain})
	if err != nil {
		t.Fatal(err)
	}
	response := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/backup-targets/" + v.Id, Cookie: w.cookie})
	if response.Status != 200 || strings.Contains(string(response.Body), plain.Reveal()) || strings.Contains(p.Logs.String(), plain.Reveal()) {
		t.Fatal("secret escaped public view")
	}
	var stored []byte
	if err := p.Pool.QueryRow(t.Context(), `SELECT s3_credentials FROM backups.targets WHERE id=$1`, v.Id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), plain.Reveal()) {
		t.Fatal("S3 secret stored clear")
	}
	if len(r.ServerKey) == 0 {
		t.Fatal("missing encrypted server key")
	}
	// Other users must be refused before target existence or a body is read.
	user := p.CreateUser("backupstranger", false)
	denied := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/backup-targets/" + v.Id, Cookie: p.Login(user), Body: "not-json"})
	if denied.Status != 403 {
		t.Fatalf("permission before parsing: %d", denied.Status)
	}
}

// AC: SPEC-0006 AC-17
// AC: SPEC-0006 AC-57
func TestLeaseProofSurvivesRestartAndReenrollment(t *testing.T) {
	w := setup(t)
	r := w.repository(t)
	ctx := t.Context()
	attempt := ids.New(ids.BackupAttempt)
	var lease string
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		var err error
		lease, err = w.s.AcquireLeaseTx(ctx, tx, backups.Lease{RepositoryID: r.ID, NodeID: w.node, Kind: "download", Epoch: 1, AttemptID: attempt, Duration: time.Hour, CommandExpiresAt: w.p.Clock.Now().Add(time.Minute)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A fresh service reloads all lease state from PostgreSQL.
	restarted, err := backups.NewService(w.s.Deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.RotateCredential(ctx, w.subj, r.ID); err == nil {
		t.Fatal("partition released a lease")
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET enrollment_epoch=enrollment_epoch+1 WHERE id=$1`, w.node); err != nil {
		t.Fatal(err)
	}
	if err := restarted.RotateCredential(ctx, w.subj, r.ID); err == nil {
		t.Fatal("re-enrollment released old lease")
	}
	w.p.Clock.Advance(time.Hour + time.Minute + backups.ClockAllowance)
	if err := restarted.RotateCredential(ctx, w.subj, r.ID); err == nil {
		t.Fatal("expiry used >= instead of strict >")
	}
	w.p.Clock.Advance(time.Microsecond)
	if err := restarted.RotateCredential(ctx, w.subj, r.ID); err != nil {
		t.Fatal(err)
	}
	// Explicit process-end proof allows a subsequent lease to end immediately.
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repository_leases SET command_expires_at=$2 WHERE id=$1`, lease, w.p.Clock.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	e := &daemonv1.LeaseEvent{LeaseId: lease, RepositoryId: r.ID, AttemptId: attempt, Epoch: 1, Kind: daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED, At: timestamppb.New(w.p.Clock.Now()), ProcessEnded: true}
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return restarted.ApplyLeaseEventTx(ctx, tx, w.node, 1, 1, e) }); err != nil {
		t.Fatal(err)
	}
	if err := restarted.RotateCredential(ctx, w.subj, r.ID); err != nil {
		t.Fatal(err)
	}
}

// AC: SPEC-0006 AC-19
func TestSharedAndExclusiveAdmissionRace(t *testing.T) {
	w := setup(t)
	r := w.repository(t)
	ctx := t.Context()
	start := make(chan struct{})
	out := make(chan error, 2)
	for _, kind := range []string{"backup", "exclusive"} {
		go func() {
			<-start
			out <- db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
				_, err := w.s.AcquireLeaseTx(ctx, tx, backups.Lease{RepositoryID: r.ID, NodeID: r.NodeID, Epoch: 1, AttemptID: ids.New(ids.Command), Kind: kind, Duration: time.Hour, CommandExpiresAt: w.p.Clock.Now()})
				return err
			})
		}()
	}
	close(start)
	success := 0
	for range 2 {
		if <-out == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("admitted %d operations", success)
	}
}

type cryptoFixture struct{}

func (cryptoFixture) Wrap(public []byte, repo string, _ secret.Secret, origin string, created time.Time) ([]byte, error) {
	h := sha256.Sum256(public)
	f := backupfile.RecoveryFile{Format: "halvo.recovery/v1", RepositoryId: repo, OriginServerId: origin, CreatedAt: created.Format(time.RFC3339), RecipientFingerprint: hex.EncodeToString(h[:16]), Enc: "fixture", Ciphertext: "opaque-fixture"}
	return json.Marshal(f)
}

type runner struct {
	mu        sync.Mutex
	keys      map[string][]backups.Key
	snapshots map[string]backups.Snapshot
	adds      int
	// T-K01 guard fixtures: a duplicate-listing index, per-subset check
	// failures, the calls observed in order and the prunes that ran.
	duplicate bool
	checkErr  map[string]error
	damaged   []string
	calls     []string
	prunes    int
}

func (r *runner) Init(_ context.Context, p backups.Repo) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys[p.Location] = []backups.Key{{ID: strings.Repeat("a", 64), Current: true}}
	return os.MkdirAll(p.Location, 0o700)
}
func (r *runner) KeyList(_ context.Context, p backups.Repo) ([]backups.Key, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k, ok := r.keys[p.Location]
	if !ok {
		return nil, errors.New("not initialized")
	}
	return append([]backups.Key{}, k...), nil
}
func (r *runner) KeyAdd(_ context.Context, p backups.Repo, _ secret.Secret, marker string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.adds++
	id := strings.Repeat("b", 63) + string("0123456789abcdef"[r.adds%16])
	r.keys[p.Location] = append(r.keys[p.Location], backups.Key{ID: id, Host: marker, User: "halvo-recovery"})
	return id, nil
}
func (r *runner) KeyRemove(_ context.Context, p backups.Repo, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	keys := r.keys[p.Location]
	for i, k := range keys {
		if k.ID == id {
			r.keys[p.Location] = append(keys[:i], keys[i+1:]...)
			break
		}
	}
	return nil
}
func (*runner) Forget(context.Context, backups.Repo, []string) error { return nil }
func (r *runner) Prune(context.Context, backups.Repo) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunes++
	r.calls = append(r.calls, "prune")
	return nil
}
func (*runner) Unlock(context.Context, backups.Repo) error { return nil }
func (r *runner) Check(_ context.Context, _ backups.Repo, subset string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "check:"+subset)
	return r.checkErr[subset]
}
func (r *runner) DuplicateBlobs(context.Context, backups.Repo) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "list-blobs")
	return r.duplicate, nil
}
func (r *runner) ListSnapshotIDs(_ context.Context, _ backups.Repo, fn func(string) error) error {
	for id := range r.snapshots {
		if err := fn(id); err != nil {
			return err
		}
	}
	return nil
}
func (r *runner) CatSnapshot(_ context.Context, _ backups.Repo, id string) (backups.Snapshot, error) {
	return r.snapshots[id], nil
}
func (r *runner) DamagedSnapshots(context.Context, backups.Repo) ([]string, error) {
	return r.damaged, nil
}
func (*runner) VerifySample(context.Context, backups.Repo, string) error { return nil }

// AC: SPEC-0006 AC-54
func TestRecoveryCrashAfterKeyAddReusesMarker(t *testing.T) {
	w := setup(t)
	r := w.repository(t)
	ctx := t.Context()
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ConfigureRecovery(ctx, []byte(strings.Repeat("x", 32)), false); err != nil {
		t.Fatal(err)
	}
	once := true
	w.s.AfterEffect = func(stage string) error {
		if stage == "key_added" && once {
			once = false
			return errors.New("simulated crash")
		}
		return nil
	}
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "recovery", RepositoryID: r.ID}); err == nil {
		t.Fatal("fault not reached")
	}
	w.s.AfterEffect = nil
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "recovery", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	if w.runner.adds != 1 {
		t.Fatalf("duplicate key add: %d", w.runner.adds)
	}
	var pending []byte
	var state string
	if err := w.p.Pool.QueryRow(ctx, `SELECT state,new_password FROM backups.recovery_rotations WHERE repository_id=$1`, r.ID).Scan(&state, &pending); err != nil {
		t.Fatal(err)
	}
	if state != "done" || pending != nil {
		t.Fatalf("rotation %s pending=%t", state, pending != nil)
	}
	status, err := w.s.RecoveryStatus(ctx, w.subj, openapi.GetRecoveryStatusParams{})
	if err != nil || !status.Configured || status.RepositoriesWithoutRecovery != 0 {
		t.Fatalf("status %+v %v", status, err)
	}
	if err := w.s.ConfigureRecovery(ctx, []byte(strings.Repeat("y", 32)), true); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ConfigureRecovery(ctx, []byte(strings.Repeat("z", 32)), true); err == nil {
		t.Fatal("second rotation accepted")
	}
	status, err = w.s.RecoveryStatus(ctx, w.subj, openapi.GetRecoveryStatusParams{})
	if err != nil || status.Rotation == nil || status.Rotation.OldFingerprint == status.Rotation.NewFingerprint {
		t.Fatal("missing fingerprints")
	}
}

// AC: SPEC-0006 AC-19
func TestUnknownSnapshotAndPathSurviveMaintenance(t *testing.T) {
	w := setup(t)
	r := w.repository(t)
	ctx := t.Context()
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	unknown := strings.Repeat("e", 64)
	w.runner.snapshots[unknown] = backups.Snapshot{ID: unknown, Time: w.p.Clock.Now().Add(-365 * 24 * time.Hour), Tags: []string{"halvo:attempt=unreceipted"}}
	if err := os.WriteFile(filepath.Join(w.root, r.ID, "planted-unknown"), []byte("evidence"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "prune", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	list, err := w.s.ListSuspicious(ctx, w.subj, openapi.ListSuspiciousBackupsParams{})
	if err != nil || len(list.Data) != 2 {
		t.Fatalf("evidence: %+v %v", list, err)
	}
	if _, err := os.Stat(filepath.Join(w.root, r.ID, "planted-unknown")); err != nil {
		t.Fatal("measurement deleted evidence")
	}
	for _, x := range list.Data {
		if x.Kind == "path" {
			if err := w.s.ReviewSuspicious(ctx, w.subj, x.Id, "delete"); err != nil {
				t.Fatal(err)
			}
			if err := w.s.Work(ctx, backups.JobArgs{Operation: "suspicious_delete", RepositoryID: r.ID, SuspiciousID: x.Id}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(w.root, r.ID, "planted-unknown")); !os.IsNotExist(err) {
		t.Fatal("explicit admin deletion did not delete")
	}
}

func TestMeasurementExpiresVanishedTemporaryPathOnly(t *testing.T) {
	w := setup(t)
	r := w.repository(t)
	ctx := t.Context()
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(w.root, r.ID)
	if err := os.MkdirAll(filepath.Join(root, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tmp-upload", "permanent-unknown", "reviewed-evidence"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.s.Measure(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.suspicious_paths SET decision='reviewed',reviewed_at=$2 WHERE repository_id=$1 AND path='reviewed-evidence'`, r.ID, w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "tmp-upload"), filepath.Join(root, "config")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "reviewed-evidence"), filepath.Join(root, "keys", strings.Repeat("a", 64))); err != nil {
		t.Fatal(err)
	}
	if err := w.s.Measure(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	var paths []string
	rows, err := w.p.Pool.Query(ctx, `SELECT path FROM backups.suspicious_paths WHERE repository_id=$1 ORDER BY path`, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "permanent-unknown,reviewed-evidence" {
		t.Fatalf("transient evidence did not expire or persistent evidence lost: %v", paths)
	}
	if _, err := os.Stat(filepath.Join(root, "permanent-unknown")); err != nil {
		t.Fatal("measurement touched backend evidence")
	}
}

func TestCanonicalLocationsMatchFrozenVectors(t *testing.T) {
	var file backupfile.RepositoryPathsFile
	if err := json.Unmarshal([]byte(backupfile.RepositoryPathVectors), &file); err != nil {
		t.Fatal(err)
	}
	for _, v := range file.Vectors {
		root, rest, recovery := backups.Locations(v.Kind, v.Root, v.Prefix, v.GatewayURL, v.RepositoryID, v.Fingerprint)
		if root != v.RepositoryRoot || rest != v.RestURL || recovery != v.RecoveryFile {
			t.Fatalf("%s: %s %s %s", v.Kind, root, rest, recovery)
		}
	}
}

func TestEmptyUnknownDirectoryIsPreservedAsEvidence(t *testing.T) {
	w := setup(t)
	r := w.repository(t)
	ctx := t.Context()
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.root, r.ID, "unknown-empty-directory")
	if os.Mkdir(path, 0o700) != nil {
		t.Fatal("empty directory")
	}
	if err := w.s.Measure(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	evidence, err := w.s.ListSuspicious(ctx, w.subj, openapi.ListSuspiciousBackupsParams{})
	if err != nil || len(evidence.Data) != 1 || evidence.Data[0].Path == nil || *evidence.Data[0].Path != "unknown-empty-directory" {
		t.Fatal("empty directory was not recorded")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("empty evidence directory removed")
	}
}
