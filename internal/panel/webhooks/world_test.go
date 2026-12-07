package webhooks_test

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// received is one request the receiver got.
type received struct {
	Header http.Header
	Body   []byte
	Path   string
}

// receiver is a loopback webhook endpoint; respond decides the answer of
// the n-th request (0-based).
type receiver struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	got     []received
	respond func(n int, w http.ResponseWriter)
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{t: t}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		n := len(r.got)
		r.got = append(r.got, received{Header: req.Header.Clone(), Body: body, Path: req.URL.RequestURI()})
		respond := r.respond
		r.mu.Unlock()
		if respond != nil {
			respond(n, w)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) requests() []received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]received(nil), r.got...)
}

func (r *receiver) url(path string) string { return r.srv.URL + path }

// world is a panel with a root admin, a server owned by owner and a
// loopback receiver for global webhooks (webhooks.allow_private_network).
type world struct {
	t                  *testing.T
	p                  *paneltest.Panel
	root, owner        paneltest.User
	rootC, ownerC, srv string
	recv               *receiver
}

func newWorld(t *testing.T) *world {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	w := &world{t: t, p: p, root: p.CreateUser("root", true), owner: p.CreateUser("owner", false), recv: newReceiver(t)}
	w.rootC, w.ownerC = p.Login(w.root), p.Login(w.owner)
	d := p.EnrollNode("n")
	d.MustHello(t)
	w.srv, _ = p.CreateServer(w.rootC, d.NodeID, w.owner.ID)
	return w
}

func (w *world) setting(key string, value any) {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: w.rootC, Body: map[string]any{"values": map[string]any{key: value}}})
	if res.Status != http.StatusOK {
		w.t.Fatalf("setting %s: %d %s", key, res.Status, res.Body)
	}
}

type created struct {
	ID              string  `json:"id"`
	Scope           string  `json:"scope"`
	ServerID        *string `json:"server_id"`
	Secret          string  `json:"secret"`
	SecretVersion   int64   `json:"secret_version"`
	Active          bool    `json:"active"`
	EndpointDisplay string  `json:"endpoint_display"`
	Deactivated     *string `json:"deactivated_reason"`
	Headers         []struct {
		Name     string `json:"name"`
		HasValue bool   `json:"has_value"`
	} `json:"headers"`
	PayloadTemplate *string `json:"payload_template"`
}

func (c created) key(t *testing.T) secret.Secret {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(c.Secret)
	if err != nil || len(raw) != 32 {
		t.Fatalf("secret %q", c.Secret)
	}
	return secret.FromBytes(raw)
}

func adminPath(id string) string { return "/api/application/webhooks/" + id }
func (w *world) serverPath(id string) string {
	p := "/api/client/servers/" + w.srv + "/webhooks"
	if id != "" {
		p += "/" + id
	}
	return p
}

// create posts body to path and expects status.
func (w *world) create(cookie, path string, body map[string]any, status int) (created, paneltest.Response) {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: cookie, Body: body})
	if res.Status != status {
		w.t.Fatalf("create %s: %d %s, want %d", path, res.Status, res.Body, status)
	}
	var c created
	if status == http.StatusCreated {
		res.JSON(w.t, &c)
	}
	return c, res
}

func hook(endpoint string, events ...string) map[string]any {
	return map[string]any{"name": "hook", "type": "regular", "endpoint": endpoint, "events": events}
}

// globalHook creates a global webhook to the receiver (private network on).
func (w *world) globalHook(events ...string) created {
	w.t.Helper()
	w.setting("webhooks.allow_private_network", true)
	c, _ := w.create(w.rootC, "/api/application/webhooks", hook(w.recv.url("/hook?token=s3cr3t"), events...), http.StatusCreated)
	return c
}

// record records ev through the panel's Recorder in its own transaction.
func (w *world) record(ev genactivity.Event) {
	w.t.Helper()
	ctx := context.Background()
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.p.App.Recorder.Record(ctx, tx, ev) }); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) backupComplete() genactivity.Event {
	props, err := genactivity.ServerBackupCompleteProperties{Bytes: 4096, Incomplete: false}.Build()
	if err != nil {
		w.t.Fatal(err)
	}
	return genactivity.Event{Name: genactivity.ServerBackupComplete, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, ServerID: w.srv,
		Subjects: []genactivity.Subject{{Type: "backup", ID: ids.New(ids.Backup)}}, Properties: props}
}

func (w *world) runDue() int {
	w.t.Helper()
	n, err := w.p.App.WebhookDeliverer.RunDue(context.Background(), 50)
	if err != nil {
		w.t.Fatal(err)
	}
	return n
}

// drain runs rounds until nothing is due (each round admits at most
// PerWebhookInFlight attempts per webhook).
func (w *world) drain() {
	w.t.Helper()
	for range 200 {
		if w.runDue() == 0 {
			return
		}
	}
	w.t.Fatal("deliveries still due after 200 rounds")
}

type deliveryRow struct {
	ID, State     string
	Status        *int
	Attempts      int
	Version       *int
	ErrorType     *string
	Payload       []byte
	WebhookID     *string
	EndpointShown *string
}

func (w *world) deliveries(webhookID string) []deliveryRow {
	w.t.Helper()
	rows, err := w.p.Pool.Query(context.Background(), `SELECT id, state, status_code, attempts, secret_version, error_type, payload, webhook_id, endpoint_display
		FROM webhooks.deliveries WHERE webhook_id = $1 OR ($1 = '' AND webhook_id IS NULL) ORDER BY created_at, id`, webhookID)
	if err != nil {
		w.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (deliveryRow, error) {
		var d deliveryRow
		err := r.Scan(&d.ID, &d.State, &d.Status, &d.Attempts, &d.Version, &d.ErrorType, &d.Payload, &d.WebhookID, &d.EndpointShown)
		return d, err
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *world) count(q string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *world) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), q, args...); err != nil {
		w.t.Fatal(err)
	}
}

func contains(haystack []byte, needles ...string) string {
	for _, n := range needles {
		if strings.Contains(string(haystack), n) {
			return n
		}
	}
	return ""
}
