package http_test

import (
	"context"
	"crypto/sha256"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/secret"
)

type enrollment struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	Command   string    `json:"command"`
}

type nodeCreated struct {
	Node struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"node"`
	Enrollment enrollment `json:"enrollment"`
}

// AC-16: node create and the re-enroll endpoint return token and command
// once; GET responses never contain them; the DB holds only the hash.
// AC: SPEC-0001 AC-16
func TestNodeCreateShowsTokenOnce(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	adminUser := p.CreateUser("admin", true)
	admin := p.Login(adminUser)
	normal := p.Login(p.CreateUser("normal", false))

	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: admin,
		Body: map[string]string{"name": "node-1", "public_url": "http://127.0.0.1:8443/"}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	var created nodeCreated
	res.JSON(t, &created)
	tok := created.Enrollment.Token
	if !strings.HasPrefix(tok, "halvo_enroll_") || created.Node.Status != infra.StatusPendingEnrollment {
		t.Fatalf("created: %s", res.Body)
	}
	if want := "halvod enroll --panel " + p.URL + " --token " + tok; created.Enrollment.Command != want {
		t.Fatalf("command %q, want %q", created.Enrollment.Command, want)
	}
	if !created.Enrollment.ExpiresAt.Equal(p.Clock.Now().Add(time.Hour)) {
		t.Fatalf("expires_at %v", created.Enrollment.ExpiresAt)
	}

	get := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + created.Node.ID, Cookie: admin})
	list := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Cookie: admin})
	for _, r := range []paneltest.Response{get, list} {
		if r.Status != http.StatusOK || strings.Contains(string(r.Body), tok) || strings.Contains(string(r.Body), "halvo_enroll_") {
			t.Fatalf("GET leaks the token or failed: %d %s", r.Status, r.Body)
		}
	}
	hash := sha256.Sum256([]byte(tok))
	var n, leaked int
	ctx := context.Background()
	_ = p.Pool.QueryRow(ctx, "SELECT count(*) FROM infra.enrollment_tokens WHERE token_sha256 = $1", hash[:]).Scan(&n)
	_ = p.Pool.QueryRow(ctx, "SELECT count(*) FROM infra.enrollment_tokens t WHERE position($1 in t::text) > 0", tok).Scan(&leaked)
	if n != 1 || leaked != 0 {
		t.Fatalf("stored hash rows %d, clear rows %d", n, leaked)
	}

	// Re-enroll token: a new token, the old unused one is invalidated.
	re := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + created.Node.ID + "/enrollment-token", Cookie: admin})
	if re.Status != http.StatusCreated {
		t.Fatalf("re-enroll token: %d %s", re.Status, re.Body)
	}
	var e2 enrollment
	re.JSON(t, &e2)
	if e2.Token == tok || !strings.Contains(e2.Command, e2.Token) {
		t.Fatalf("second token %s", re.Body)
	}
	if _, _, err := p.EnrollWith(secret.New(tok)); paneltest.ErrorCode(err) != "enrollment_token_invalid" {
		t.Fatalf("invalidated token: %v", err)
	}
	if _, _, err := p.EnrollWith(secret.New(e2.Token)); err != nil {
		t.Fatalf("new token: %v", err)
	}
	// SPEC-0008 D5, D56: the create by the admin and the enrollment by the
	// node; the token issuance records nothing, the token is in no event.
	node := activitytest.HasSubject("node", created.Node.ID)
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeCreate, node, activitytest.Actor(genactivity.UserActor, adminUser.ID),
		activitytest.Props(map[string]any{"name": "node-1"}), activitytest.IP("127.0.0.1"))
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeEnroll, node, activitytest.Actor(genactivity.NodeActor, created.Node.ID))
	for _, e := range activitytest.Events(t, p.Pool, "") {
		if strings.Contains(e.String(), tok) || strings.Contains(e.String(), e2.Token) {
			t.Fatalf("an enrollment token in %s", e)
		}
	}
	// admin:node.update names the changed settings only.
	upd := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + created.Node.ID, Cookie: admin,
		Body: map[string]any{"disk_overallocation_percent": 25, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil}})
	if upd.Status != http.StatusOK {
		t.Fatalf("update: %d %s", upd.Status, upd.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeUpdate, node, activitytest.Actor(genactivity.UserActor, adminUser.ID),
		activitytest.Props(map[string]any{"changed": []string{"disk_overallocation_percent"}}))

	// Errors.
	cases := []struct {
		name   string
		req    paneltest.Request
		status int
		code   string
	}{
		{"non-admin create", paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: normal, Body: map[string]string{"name": "x", "public_url": "https://x.example"}}, 403, "forbidden"},
		{"non-admin list", paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Cookie: normal}, 403, "forbidden"},
		{"duplicate name", paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: admin, Body: map[string]string{"name": "node-1", "public_url": "https://x.example"}}, 409, "conflict"},
		{"plain http on a public host", paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: admin, Body: map[string]string{"name": "n2", "public_url": "http://x.example"}}, 422, "validation_failed"},
		{"url with path", paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: admin, Body: map[string]string{"name": "n2", "public_url": "https://x.example/a"}}, 422, "validation_failed"},
		{"url with credentials", paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: admin, Body: map[string]string{"name": "n2", "public_url": "https://u:p@x.example"}}, 422, "validation_failed"}, //nolint:gosec // fake credentials that must be rejected
		{"bad host", paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: admin, Body: map[string]string{"name": "n2", "public_url": "https://x_y.example;"}}, 422, "validation_failed"},
		{"long name", paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: admin, Body: map[string]string{"name": strings.Repeat("n", 65), "public_url": "https://x.example"}}, 422, "validation_failed"},
		{"unknown field", paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: admin, Body: map[string]string{"name": "n3", "public_url": "https://x.example", "token": "x"}}, 422, "validation_failed"},
		{"unknown node", paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/node_01m834d12we2e8b2v8d8353hcz", Cookie: admin}, 404, "not_found"},
		{"unknown node token", paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/node_01m834d12we2e8b2v8d8353hcz/enrollment-token", Cookie: admin}, 404, "not_found"},
		{"no session", paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes"}, 401, "unauthorized"},
		{"bad limit", paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes?limit=0", Cookie: admin}, 422, "validation_failed"},
	}
	for _, c := range cases {
		res := p.Do(c.req)
		if res.Status != c.status || res.Code() != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.name, res.Status, res.Body, c.status, c.code)
		}
	}
}

// AC-17: a valid token enrolls the node and returns node ID, signing key,
// panel origin and epoch 1; reused, expired, bad-checksum and unknown tokens
// fail with enrollment_token_invalid and change no node; two concurrent
// enrollments with one token succeed exactly once.
// AC: SPEC-0001 AC-17
func TestEnroll(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	nodeID, tok := p.CreateNode("enroll-me")
	d, res, err := p.EnrollWith(tok)
	if err != nil {
		t.Fatal(err)
	}
	if res.GetNodeId() != nodeID || res.GetEnrollmentEpoch() != 1 || res.GetPanelOrigin() != p.URL {
		t.Fatalf("response %v", res)
	}
	if len(res.GetSigningKeys()) != 1 || res.GetSigningKeys()[0].GetKid() != p.Signing.KID || !p.Signing.Public.Equal(ed(res.GetSigningKeys()[0].GetPublicKey())) {
		t.Fatalf("signing keys %v", res.GetSigningKeys())
	}
	var stored []byte
	if err := p.Pool.QueryRow(ctx, "SELECT public_key FROM infra.nodes WHERE id = $1", nodeID).Scan(&stored); err != nil || string(stored) != string(d.Key.Public().(edPub)) {
		t.Fatalf("node key not stored: %v", err)
	}
	node, _ := p.App.Infra.GetNode(ctx, nil, nodeID)
	if node.Status(p.Clock.Now()) != infra.StatusOffline {
		t.Fatalf("status before Hello: %s", node.Status(p.Clock.Now()))
	}
	d.MustHello(t)
	node, _ = p.App.Infra.GetNode(ctx, nil, nodeID)
	if node.Status(p.Clock.Now()) != infra.StatusOnline {
		t.Fatalf("status after Hello: %s", node.Status(p.Clock.Now()))
	}

	snapshot := func() string {
		var s string
		_ = p.Pool.QueryRow(ctx, "SELECT n::text FROM infra.nodes n WHERE id = $1", nodeID).Scan(&s)
		return s
	}
	before := snapshot()
	// Reuse.
	if _, _, err := p.EnrollWith(tok); paneltest.ErrorCode(err) != "enrollment_token_invalid" {
		t.Fatalf("reuse: %v", err)
	}
	// Expired.
	_, tok2 := p.CreateNode("expires")
	p.Clock.Advance(infra.EnrollmentTokenTTL)
	if _, _, err := p.EnrollWith(tok2); paneltest.ErrorCode(err) != "enrollment_token_invalid" {
		t.Fatalf("expired: %v", err)
	}
	// Bad checksum, unknown, malformed.
	raw := tok.Reveal()
	bad := raw[:len(raw)-1] + string("abcdefg"[(strings.IndexByte("abcdefg", raw[len(raw)-1])+1)%7])
	_, unknown := p.CreateNode("unknown")
	_, _ = p.Pool.Exec(ctx, "DELETE FROM infra.enrollment_tokens WHERE node_id = (SELECT id FROM infra.nodes WHERE name = 'unknown')")
	for name, tk := range map[string]string{"bad checksum": bad, "unknown": unknown.Reveal(), "malformed": "halvo_enroll_x", "empty": ""} {
		if _, _, err := p.EnrollWith(secret.New(tk)); paneltest.ErrorCode(err) != "enrollment_token_invalid" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if snapshot() != before {
		t.Fatal("a rejected enrollment changed the node")
	}

	// Concurrent use of one token: exactly one success.
	p.Clock.Set(paneltest.Epoch)
	_, race := p.CreateNode("race")
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, invalid := 0, 0
	for range 8 {
		wg.Go(func() {
			_, _, err := p.EnrollWith(race)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case paneltest.ErrorCode(err) == "enrollment_token_invalid":
				invalid++
			default:
				t.Errorf("unexpected: %v", err)
			}
		})
	}
	wg.Wait()
	if ok != 1 || invalid != 7 {
		t.Fatalf("concurrent enroll: %d ok, %d invalid", ok, invalid)
	}
	var epoch int64
	_ = p.Pool.QueryRow(ctx, "SELECT enrollment_epoch FROM infra.nodes WHERE name = 'race'").Scan(&epoch)
	if epoch != 1 {
		t.Fatalf("epoch after race %d", epoch)
	}
}
