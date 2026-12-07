package http_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/tokens"
)

type list struct {
	Data []struct {
		ID      string `json:"id"`
		OwnerID string `json:"owner_id"`
	} `json:"data"`
	NextCursor *string `json:"next_cursor"`
}

// AC-36: the client list returns only the caller's servers with an opaque
// cursor; limit must be 1–100 and the cursor ≤ 512 bytes.
// AC: SPEC-0001 AC-36
func TestServerListOwnOnlyAndPagination(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	alice := p.CreateUser("alice", false)
	bob := p.CreateUser("bob", false)
	aliceSession, bobSession := p.Login(alice), p.Login(bob)
	d := p.EnrollNode("list")
	var mine []string
	for i := range 5 {
		id, _ := p.CreateServer(admin, d.NodeID, alice.ID)
		mine = append(mine, id)
		if i < 2 {
			p.CreateServer(admin, d.NodeID, bob.ID)
		}
	}
	p.CreateServer(admin, d.NodeID, "") // the admin's own

	var got []string
	cursor := ""
	pages := 0
	for {
		path := "/api/client/servers?limit=2"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: aliceSession})
		if res.Status != http.StatusOK {
			t.Fatalf("list: %d %s", res.Status, res.Body)
		}
		var l list
		res.JSON(t, &l)
		pages++
		for _, s := range l.Data {
			if s.OwnerID != alice.ID {
				t.Fatalf("foreign server %s in alice's list", s.ID)
			}
			got = append(got, s.ID)
		}
		if l.NextCursor == nil {
			break
		}
		if raw, err := base64.RawURLEncoding.DecodeString(*l.NextCursor); err != nil || !strings.HasPrefix(string(raw), "srv_") {
			t.Fatalf("cursor %q", *l.NextCursor)
		}
		cursor = *l.NextCursor
	}
	if !slices.Equal(got, mine) || pages != 3 {
		t.Fatalf("pages %d, got %v, want %v", pages, got, mine)
	}
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Cookie: bobSession})
	var l list
	res.JSON(t, &l)
	if len(l.Data) != 2 {
		t.Fatalf("bob sees %d servers", len(l.Data))
	}
	// The root admin's client list shows only the admin's own server.
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers?limit=100", Cookie: admin})
	res.JSON(t, &l)
	if len(l.Data) != 1 {
		t.Fatalf("admin's client list has %d servers", len(l.Data))
	}

	for name, q := range map[string]string{
		"limit 0":         "?limit=0",
		"limit 101":       "?limit=101",
		"limit text":      "?limit=ten",
		"cursor too long": "?cursor=" + strings.Repeat("A", 513),
		"cursor garbage":  "?cursor=%25%25",
		"cursor other id": "?cursor=" + base64.RawURLEncoding.EncodeToString([]byte(d.NodeID)),
	} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers" + q, Cookie: aliceSession})
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers?limit=100", Cookie: aliceSession}); res.Status != http.StatusOK {
		t.Fatalf("limit 100: %d", res.Status)
	}
}

// AC-37: the console token has exactly the specified claims, nbf = iat,
// exp = iat + 10 min, and is signed with the current key (no rotation, D5).
// AC: SPEC-0001 AC-37
// AC: SPEC-0003 AC-10a
func TestConsoleTokenClaims(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	owner := p.CreateUser("owner", false)
	ownerSession := p.Login(owner)
	d := p.EnrollNode("console")
	srv, _ := p.CreateServer(admin, d.NodeID, owner.ID)

	// Node offline → node_offline.
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + srv + "/console-token", Cookie: ownerSession})
	if res.Status != http.StatusConflict || res.Code() != "node_offline" {
		t.Fatalf("offline: %d %s", res.Status, res.Body)
	}
	d.MustHello(t)
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + srv + "/console-token", Cookie: ownerSession})
	if res.Status != http.StatusOK {
		t.Fatalf("token: %d %s", res.Status, res.Body)
	}
	var ct struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
		SocketURL string    `json:"socket_url"`
	}
	res.JSON(t, &ct)
	node, _ := p.App.Infra.GetNode(t.Context(), nil, d.NodeID)
	wantSocket := "ws://" + strings.TrimPrefix(node.PublicURL, "http://") + "/api/servers/" + srv + "/console"
	if ct.SocketURL != wantSocket {
		t.Fatalf("socket_url %q, want %q", ct.SocketURL, wantSocket)
	}
	v, err := tokens.NewDataPathVerifier(d.NodeID, tokens.KeySet{p.Signing.KID: p.Signing.Public}, p.Clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := v.Verify(ct.Token, tokens.ScopeConsole, srv)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	now := p.Clock.Now().Truncate(time.Second)
	if c.KeyID != p.Signing.KID || c.Issuer != tokens.PanelIssuer || c.NodeID != d.NodeID || c.UserID != owner.ID ||
		c.ServerID != srv || c.Scope != tokens.ScopeConsole || !slices.Equal(c.Perms, []string{tokens.PermConsoleCommand}) ||
		!c.IssuedAt.Equal(now) || !c.NotBefore.Equal(c.IssuedAt) || !c.ExpiresAt.Equal(c.IssuedAt.Add(10*time.Minute)) ||
		!ct.ExpiresAt.Equal(c.ExpiresAt) {
		t.Fatalf("claims %+v", c)
	}
	// av is the session's auth_version (1 until TASK-0024 bumps it) and gg
	// the initial grant_generation (SPEC-0003 D45, AC-10a).
	if c.AuthVersion != 1 || c.GrantGeneration != 1 {
		t.Fatalf("av %d, gg %d, want 1 and 1", c.AuthVersion, c.GrantGeneration)
	}
	// Exactly these members, nothing else.
	parts := strings.Split(ct.Token, ".")
	header, _ := base64.RawURLEncoding.DecodeString(parts[0])
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var h, pl map[string]any
	_ = json.Unmarshal(header, &h)
	_ = json.Unmarshal(payload, &pl)
	if keys(h) != "alg kid typ" || h["alg"] != "EdDSA" || h["typ"] != "halvo-data+jwt" {
		t.Fatalf("header %v", h)
	}
	if keys(pl) != "aud av exp gg iat iss jti nbf perms scope srv sub" {
		t.Fatalf("claims %v", pl)
	}
	// Another node's verifier rejects it (aud).
	other, _ := tokens.NewDataPathVerifier("node_01m834d12we2e8b2v8d8353hcz", tokens.KeySet{p.Signing.KID: p.Signing.Public}, p.Clock.Now)
	if _, err := other.Verify(ct.Token, tokens.ScopeConsole, srv); err == nil {
		t.Fatal("token valid for another node")
	}
	// A stranger gets 404.
	stranger := p.Login(p.CreateUser("stranger", false))
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + srv + "/console-token", Cookie: stranger})
	if res.Status != http.StatusNotFound {
		t.Fatalf("stranger: %d", res.Status)
	}
}

// SPEC-0003 AC-10a (D45) and AC-34 (D43): the console token's av is the
// auth_version of the session that authenticated the request, and it is
// signed only if that session's auth_version equals the user's under the
// user row lock; a session with another version is 401 and nothing is
// signed. gg is the server's grant_generation. The expand migration gives
// users and sessions auth_version 1.
// AC: SPEC-0003 AC-10a
// AC: SPEC-0003 AC-34
func TestConsoleTokenAuthVersionFromSession(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	owner := p.CreateUser("owner", false)
	first := p.Login(owner)
	second := p.Login(owner)
	d := p.EnrollNode("console")
	srv, _ := p.CreateServer(admin, d.NodeID, owner.ID)
	d.MustHello(t)
	var users, sessions int64
	if err := p.Pool.QueryRow(t.Context(), "SELECT auth_version FROM auth.users WHERE id = $1", owner.ID).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if err := p.Pool.QueryRow(t.Context(), "SELECT min(auth_version) * max(auth_version) FROM auth.sessions WHERE user_id = $1", owner.ID).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if users != 1 || sessions != 1 {
		t.Fatalf("defaults: users %d, sessions %d", users, sessions)
	}
	v, err := tokens.NewDataPathVerifier(d.NodeID, tokens.KeySet{p.Signing.KID: p.Signing.Public}, p.Clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(cookie string) (int, tokens.DataPathClaims) {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + srv + "/console-token", Cookie: cookie})
		if res.Status != http.StatusOK {
			return res.Status, tokens.DataPathClaims{}
		}
		var ct struct {
			Token string `json:"token"`
		}
		res.JSON(t, &ct)
		claims, err := v.Verify(ct.Token, tokens.ScopeConsole, srv)
		if err != nil {
			t.Fatal(err)
		}
		return res.Status, claims
	}
	if st, c := issue(first); st != http.StatusOK || c.AuthVersion != 1 || c.GrantGeneration != 1 {
		t.Fatalf("first: %d av %d gg %d", st, c.AuthVersion, c.GrantGeneration)
	}
	// A session row whose version differs from the user's never signs.
	if _, err := p.Pool.Exec(t.Context(), "UPDATE auth.sessions SET auth_version = 9 WHERE id = (SELECT max(id) FROM auth.sessions WHERE user_id = $1)", owner.ID); err != nil {
		t.Fatal(err)
	}
	if st, _ := issue(second); st != http.StatusUnauthorized {
		t.Fatalf("session with av 9, user 1: %d, want 401", st)
	}
	// With the user at 9 the first session is the stale one; gg follows the
	// server row.
	if _, err := p.Pool.Exec(t.Context(), "UPDATE auth.users SET auth_version = 9 WHERE id = $1", owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(t.Context(), "UPDATE servers.servers SET grant_generation = 4 WHERE id = $1", srv); err != nil {
		t.Fatal(err)
	}
	if st, _ := issue(first); st != http.StatusUnauthorized {
		t.Fatalf("stale session: %d, want 401", st)
	}
	if st, c := issue(second); st != http.StatusOK || c.AuthVersion != 9 || c.GrantGeneration != 4 {
		t.Fatalf("second: %d av %d gg %d, want av 9 gg 4", st, c.AuthVersion, c.GrantGeneration)
	}
}

func keys(m map[string]any) string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}
