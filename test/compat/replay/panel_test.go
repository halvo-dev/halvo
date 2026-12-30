package replay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/test/compat/record"
)

// The recorded eggs have a start command for a shell, which needs a node with
// NodeLink v1.13. A panel that does not accept that version yet does so in
// these tests.
func TestMain(m *testing.M) {
	if !slices.Contains(infra.SupportedContractVersions, infra.DeleteFilesContractVersion) {
		infra.SupportedContractVersions = append([]string{infra.DeleteFilesContractVersion}, infra.SupportedContractVersions...)
		nodelink.SupportedContractVersions = infra.SupportedContractVersions
	}
	os.Exit(m.Run())
}

// world is a panel that answers the recorder. It is the transport of the HTTP
// client of the recorder: a request to the panel goes there, one to the hook
// of the recorded panel is done natively.
type world struct {
	*paneltest.Panel
	t       testing.TB
	dialect record.Dialect
	runner  *record.Runner
	ids     *identity.Service
	direct  http.RoundTripper

	admin paneltest.User
	users map[string]paneltest.User // by name
	nodes []*node                   // in the order of their creation

	// second is the user whose second factor comes after their keys: natively
	// a key needs a session, and that one the factor.
	second string
	// eggs are the native IDs in the order of their creation.
	eggs []string
	// away is set while the table of the nodes has another name.
	away bool
	// last and repeats find a request that waits for something that never
	// happens.
	last    string
	repeats int
	// turn is for the recorder that sends several requests at once.
	turn  sync.Mutex
	files *files
	// filesURL is where the File API of the first node is, empty if this
	// machine cannot have one, and filesPin its key.
	filesURL string
	filesPin []byte
}

// recorderAddress is where the requests of the recordings came from.
var recorderAddress = map[record.Dialect]string{record.Pterodactyl: "192.0.2.30", record.Pelican: "192.0.2.31"}

const hookHost = "hook.invalid"

func newWorld(t testing.TB, d record.Dialect, out string) *world {
	t.Helper()
	w := &world{Panel: paneltest.New(t, paneltest.Options{Wait: pause}), t: t, dialect: d, users: map[string]paneltest.User{}}
	numbers, err := identity.New(w.Pool, w.Clock, func(context.Context) (bool, error) { return true, nil })
	w.must(err)
	w.ids, w.direct = numbers, w.HTTP.Transport
	if w.direct == nil {
		transport := &http.Transport{}
		t.Cleanup(transport.CloseIdleConnections)
		w.direct = transport
	}
	w.files = newFiles(t, d, w.Clock.Now)
	w.filesURL, w.filesPin = serveFiles(t, w.files)
	w.App.Databases.Client = &databases.Client{Protection: func(context.Context) (databases.Protection, error) { return databases.Protection{}, nil }}
	w.App.Databases.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	w.runner = &record.Runner{
		Dialect: d, Out: out, Panel: w.URL, Hook: "http://" + hookHost + "/", Log: &log{t: t},
		Vars: map[string]any{
			"user_password": "correct horse battery", "db_host_password": "FixturePassword", "totp_secret": "unused",
			"key_unknown": record.KeyPrefix(d, "app") + strings.Repeat("0", 43), "key_malformed": "not-a-key",
			"new_key": "0000000000000000", // no key can make another one, so there is none to delete
		},
		Client: &http.Client{Transport: w, Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	for _, k := range record.KeyNames() {
		// The seed resolves them before the native keys are there.
		w.runner.Vars["keyid_"+k], w.runner.Vars["keytoken_"+k] = k, k
	}
	return w
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(explain(err))
	}
}

// explain adds the fields of a refusal to its text.
func explain(err error) error {
	var refused *problem.Error
	if errors.As(err, &refused) {
		return fmt.Errorf("%w: %s %+v", err, refused.Detail, refused.Fields)
	}
	return err
}

func (w *world) exec(query string, args ...any) error {
	if _, err := w.Pool.Exec(context.Background(), query, args...); err != nil {
		return fmt.Errorf("%s: %w", query, err)
	}
	return nil
}

func (w *world) column(query string, args ...any) ([]string, error) {
	rows, err := w.Pool.Query(context.Background(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", query, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// number gives an entity its number, which is the next one of its kind.
func (w *world) number(kind identity.Kind, id string) (int64, error) {
	assigned, err := w.ids.Assign(context.Background(), kind, id)
	return assigned[id].Number, err
}

// native is the ID of the entity with a number in the parameters of a hook.
func (w *world) native(kind identity.Kind, number any) (string, error) {
	n, err := json.Number(fmt.Sprint(number)).Int64()
	if err != nil {
		return "", fmt.Errorf("%v is no number of a %s", number, kind)
	}
	// Not with NativeID, which leaves out a nest that has no egg yet.
	found, err := w.column(`SELECT native_id FROM compat.legacy_ids WHERE kind = $1 AND legacy_id = $2`, string(kind), n)
	if err != nil {
		return "", err
	}
	if len(found) != 1 {
		return "", fmt.Errorf("there is no %s %d", kind, n)
	}
	return found[0], nil
}

// RoundTrip answers one request of the recorder.
func (w *world) RoundTrip(r *http.Request) (*http.Response, error) {
	w.turn.Lock()
	defer w.turn.Unlock()
	if r.URL.Host == hookHost {
		return w.hook(r)
	}
	// The case of the limit sends its requests within one minute.
	burst := r.Header.Get("Authorization") == fmt.Sprint("Bearer ", w.runner.Vars["key_client_burst"])
	if !burst {
		w.Clock.Advance(time.Second)
	}
	if err := w.before(); err != nil {
		return nil, fmt.Errorf("before %s %s: %w", r.Method, r.URL.Path, explain(err))
	}
	if onNode(r) && !w.away {
		back, err := w.reachFiles()
		if err != nil {
			return nil, err
		}
		defer func() {
			if err := back(); err != nil {
				w.t.Error(err)
			}
		}()
	}
	if err := w.adapt(r); err != nil {
		return nil, fmt.Errorf("%s %s: %w", r.Method, r.URL.Path, err)
	}
	stop := w.meanwhile()
	res, err := w.direct.RoundTrip(r)
	if err != nil {
		return nil, errors.Join(err, stop())
	}
	body, err := io.ReadAll(res.Body)
	if err = errors.Join(err, res.Body.Close(), stop()); err != nil {
		return nil, err
	}
	if err := w.after(r, res); err != nil {
		return nil, fmt.Errorf("after %s %s: %w", r.Method, r.URL.Path, explain(err))
	}
	// A real panel has its address from a setting, this one the port that was
	// free, and the recorder was on another machine.
	body = bytes.ReplaceAll(body, []byte(w.URL), []byte("http://"+w.dialect.String()+".example.com"))
	body = bytes.ReplaceAll(body, []byte("127.0.0.1"), []byte(recorderAddress[w.dialect]))
	text := r.Method + r.URL.String() + string(body)
	if w.repeats++; text != w.last || r.Method != http.MethodGet {
		w.last, w.repeats = text, 0
	}
	if w.repeats > 3 && !burst {
		return nil, fmt.Errorf("the answer to %s stays %d %.300s", r.URL.Path, res.StatusCode, body)
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	return res, nil
}

// before is what a request finds: a second has gone by, and the nodes that
// have a daemon have just been heard of.
func (w *world) before() error {
	if !w.away {
		for _, n := range w.nodes {
			if err := n.beat(); err != nil {
				return err
			}
		}
	}
	return nil
}

// adapt sends a request that Halvo refuses on purpose, sees that it is
// refused and changes it to the nearest one that Halvo takes (adapted in
// differences_test.go). Without that no answer could be compared, and every
// case that builds on it would be lost.
func (w *world) adapt(r *http.Request) error {
	if r.ContentLength <= 0 {
		return nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	set := func(r *http.Request, body []byte) {
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	}
	set(r, body)
	for _, a := range adapted {
		if !strings.HasPrefix(r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/application/"), a.request) || !bytes.Contains(body, []byte(a.from)) {
			continue
		}
		first := r.Clone(r.Context())
		set(first, body)
		res, err := w.direct.RoundTrip(first)
		if err != nil {
			return err
		}
		answer, err := io.ReadAll(res.Body)
		if err := errors.Join(err, res.Body.Close()); err != nil {
			return err
		}
		if res.StatusCode != http.StatusUnprocessableEntity {
			return fmt.Errorf("the request is not refused any more, so it needs no other body: %d %.300s", res.StatusCode, answer)
		}
		set(r, bytes.Replace(body, []byte(a.from), []byte(a.to), 1))
		return nil
	}
	return nil
}

// after is what happens until the next request: the nodes and the jobs finish
// what the panel has asked of them, and what is new gets its number.
func (w *world) after(r *http.Request, res *http.Response) error {
	if w.away {
		return nil
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/application/nodes") && res.StatusCode == http.StatusCreated {
		if err := w.enroll(); err != nil {
			return err
		}
	}
	if err := w.settle(true); err != nil {
		return err
	}
	return w.ids.Sync(context.Background())
}

// pause is a wait of the panel. It is short, but not nothing: a request that
// waits looks only so many times, and the node works meanwhile.
func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(min(d, 50*time.Millisecond)):
		return nil
	}
}

// meanwhile lets the nodes and the jobs work while the panel answers, because
// some answers wait for them.
func (w *world) meanwhile() (stop func() error) {
	if w.away {
		return func() error { return nil }
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				done <- nil
				return
			case <-tick.C:
				if err := w.settle(false); err != nil {
					done <- explain(err)
					return
				}
			}
		}
	}()
	return func() error {
		cancel()
		return <-done
	}
}

// log is the output of the recorder. A step that prepares others has to do
// what it did on the original panel; what the case of a fixture answers, the
// comparison tells.
type log struct {
	t    testing.TB
	step string
}

func (l *log) Write(line []byte) (int, error) {
	text := strings.TrimSpace(string(line))
	switch {
	case strings.HasPrefix(text, "FAIL"):
		l.step = text
	case strings.HasPrefix(text, "(a preparing step"):
		l.t.Errorf("a step without a fixture: %s", l.step)
	default:
		l.t.Log(text)
	}
	if strings.HasPrefix(text, "FAIL") {
		l.t.Log(text)
	}
	return len(line), nil
}
