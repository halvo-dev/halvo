package http_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/clientip"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

// accessCase is one column of the table test: a credential of the matrix,
// split where the matrix distinguishes sudo and a human root admin.
type accessCase struct {
	name  string
	state string // "" = no session
	sudo  bool
	root  bool
}

var accessCases = []accessCase{
	{name: "no session"},
	{name: "mfa_pending", state: auth.StateMfaPending},
	{name: "mfa_setup_required", state: auth.StateMfaSetupRequired},
	{name: "authenticated", state: auth.StateAuthenticated},
	{name: "authenticated+sudo", state: auth.StateAuthenticated, sudo: true},
	{name: "root", state: auth.StateAuthenticated, root: true},
	{name: "root+sudo", state: auth.StateAuthenticated, sudo: true, root: true},
}

// refusal is the code a session of c gets on a route of class, "" when the
// matrix lets it through (contracts/access.yaml through gen/permissions).
func refusal(t *testing.T, class permissions.RouteClass, c accessCase) string {
	t.Helper()
	access, ok := permissions.ClassAccess(class, auth.Credential(c.state))
	if !ok {
		t.Fatalf("no cell for %s × %s", class, c.name)
	}
	switch access {
	case permissions.AccessAllow:
		return ""
	case permissions.AccessSudo:
		if !c.sudo {
			return "sudo_required"
		}
		return ""
	case permissions.AccessRootSudo:
		switch {
		case !c.root:
			return "root_session_required"
		case !c.sudo:
			return "sudo_required"
		}
		return ""
	case permissions.AccessDeny:
		return "mfa_required"
	default:
		t.Fatalf("cell %s for %s × %s", access, class, c.name)
		return ""
	}
}

var pathParam = regexp.MustCompile(`\{[a-z_]+\}`)

// SPEC-0009 AC-18 (D38, D49, D63, § Access matrix; S-01, S-10, T-A02):
// every route of the generated operation table × no session and the three
// session states (with and without sudo, with and without a human root
// admin) answers exactly the matrix's access decision: a refused state 403
// mfa_required, a missing sudo ticket 403 sudo_required, a non-root 403
// root_session_required, no session 401 on authenticated routes; an allowed
// one is never refused for access (stubs answer 501 after the decision).
// The public and unauthenticated routes (login, reset, setup, recovery
// redeem, state, providers, email confirm, health, branding) are allowed
// for every state. So a known password without the second factor
// (mfa_pending) reaches only the challenge routes and logout, and
// mfa_pending cannot enroll. Both API key kinds are TASK-0084's (D82).
// AC: SPEC-0009 AC-18
func TestAttackAccessMatrix(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	var mu sync.Mutex
	factors := map[string][]auth.FactorKind{}
	p.App.Auth.SetFactors(func(_ context.Context, _ db.DBTX, userID string) ([]auth.FactorKind, error) {
		mu.Lock()
		defer mu.Unlock()
		return factors[userID], nil
	})
	p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredAdmins, PasswordLogin: true}, nil
	})
	normal := p.CreateUser("matrixuser", false)
	pending := p.CreateUser("matrixpending", false)
	setup := p.CreateUser("matrixsetup", true) // a root admin without a factor under "admins"
	root := p.CreateUser("matrixroot", true)
	// The pending user owns TOTP and email MFA, so the challenge routes of
	// both kinds are open to it (the factor-kind refusal of a challenge the
	// user lacks is in TestTotpEnrollmentAndChallenge and TestEmailMfa,
	// TASK-0150).
	factors[pending.ID] = []auth.FactorKind{auth.FactorTOTP, auth.FactorEmail}
	factors[root.ID] = []auth.FactorKind{auth.FactorTOTP}

	cookieFor := func(c accessCase) string {
		switch c.state {
		case "":
			return ""
		case auth.StateMfaPending:
			return p.Login(pending)
		case auth.StateMfaSetupRequired:
			return p.Login(setup)
		}
		u, cookie := normal, p.Login(normal)
		if c.root {
			u = root
			sess, _, err := p.App.Auth.Authenticate(ctx, secret.New(p.Login(root)))
			if err != nil {
				t.Fatal(err)
			}
			var res *auth.LoginResult
			if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
				res, err = p.App.Auth.CompleteFactor(ctx, tx, sess, auth.SatisfiedTOTP)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			cookie = res.Token.Reveal()
		}
		if c.sudo {
			cookie = sudo(t, p, cookie, u.Password)
		}
		return cookie
	}
	// The sessions are what the cases say.
	for _, c := range accessCases[1:] {
		sess, _, err := p.App.Auth.Authenticate(ctx, secret.New(cookieFor(c)))
		if err != nil || sess.State != c.state || (c.state == auth.StateAuthenticated && sess.User.RootAdmin != c.root) || sess.Sudo(p.Clock.Now()) != c.sudo {
			t.Fatalf("%s: %+v %v", c.name, sess, err)
		}
	}

	seen := map[string]bool{}
	rows := 0
	for _, rule := range permissions.Rules() {
		key := rule.Method + " " + rule.Path
		if seen[key] {
			continue
		}
		seen[key] = true
		class, ok := permissions.OperationClass(rule.OperationID)
		if !ok {
			t.Fatalf("%s has no x-halvo-access class", rule.OperationID)
		}
		rows++
		path := pathParam.ReplaceAllString(rule.Path, "x")
		for _, c := range accessCases {
			req := paneltest.Request{Method: rule.Method, Path: path, Cookie: cookieFor(c)}
			if rule.Method != http.MethodGet {
				req.Body = map[string]any{}
			}
			res := p.Do(req)
			code := res.Code()
			var want string
			switch {
			case !rule.Authenticated:
				// Unauthenticated routes: every session state is allowed by
				// the matrix (the session model does not apply or a primary
				// login replaces the session).
				if c.state != "" && refusal(t, class, accessCase{state: c.state, sudo: true, root: true}) != "" {
					t.Errorf("%s (%s): the matrix refuses %s but the route is unauthenticated", rule.OperationID, class, c.name)
				}
			case c.state == "":
				want = "unauthorized"
			default:
				want = refusal(t, class, c)
			}
			switch {
			case want != "":
				if code != want || (want == "unauthorized") != (res.Status == http.StatusUnauthorized) || (want != "unauthorized" && res.Status != http.StatusForbidden) {
					t.Errorf("%s %s as %s: %d %s, want %s", rule.Method, rule.Path, c.name, res.Status, res.Body, want)
				}
			case rule.OperationID == "getAuthState" && c.state == "":
				if res.Status != http.StatusUnauthorized || string(res.Body) != `{"state":"none"}`+"\n" && string(res.Body) != `{"state":"none"}` {
					t.Errorf("getAuthState without a session: %d %s", res.Status, res.Body)
				}
			default:
				switch code {
				case "unauthorized", "mfa_required", "sudo_required", "root_session_required":
					t.Errorf("%s %s (%s) as %s refused: %d %s", rule.Method, rule.Path, class, c.name, res.Status, res.Body)
				}
			}
		}
	}
	if rows < 200 {
		t.Fatalf("only %d routes", rows)
	}

	// D91 (review L1): a route behind RequireSession that the generated
	// table does not know falls into the strictest class (auth_trust): only
	// a root admin's session in sudo mode passes.
	h := authhttp.New(p.App.Auth, nil)
	mux := http.NewServeMux()
	mux.Handle("GET /unrouted/{id}", h.RequireSession(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})))
	for _, c := range accessCases[1:] {
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/unrouted/x", nil)
		r.Header.Set("Cookie", authhttp.CookieName+"="+cookieFor(c))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		want := refusal(t, permissions.ClassAuthTrust, c)
		switch {
		case want == "" && w.Code != http.StatusTeapot:
			t.Errorf("unknown route as %s: %d %s, want through", c.name, w.Code, w.Body)
		case want != "" && (w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"`+want+`"`)):
			t.Errorf("unknown route as %s: %d %s, want %s", c.name, w.Code, w.Body, want)
		}
	}
	if got := authhttp.RouteClass(httptest.NewRequestWithContext(ctx, http.MethodGet, "/x", nil)); got != permissions.ClassAuthTrust {
		t.Errorf("RouteClass of an unknown pattern: %s", got)
	}

	// D38: first-factor enrollment is refused once a factor exists, even
	// for a session that is still mfa_setup_required.
	cookie := p.Login(setup)
	mu.Lock()
	factors[setup.ID] = []auth.FactorKind{auth.FactorEmail}
	mu.Unlock()
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/setup/totp", Cookie: cookie, Body: map[string]any{}}); res.Code() != "mfa_required" {
		t.Fatalf("setup with a factor: %d %s", res.Status, res.Body)
	}
}

// SPEC-0009 D66, D84: authhttp.ClientIP is the resolver's client when the
// middleware ran, otherwise the socket peer (no proxy trusted).
func TestClientIPConversion(t *testing.T) {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.5:443"
	r.Header.Set(clientip.HeaderForwardedFor, "198.51.100.7")
	if got := authhttp.ClientIP(r); got != netip.MustParseAddr("10.0.0.5") {
		t.Fatalf("without the middleware: %s", got)
	}
	r = r.WithContext(clientip.WithClientIP(r.Context(), clientip.ClientIP{Client: netip.MustParseAddr("198.51.100.7"), Peer: netip.MustParseAddr("10.0.0.5")}))
	if got := authhttp.ClientIP(r); got != netip.MustParseAddr("198.51.100.7") {
		t.Fatalf("with the middleware: %s", got)
	}
}
