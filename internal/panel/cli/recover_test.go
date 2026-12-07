package cli_test

import (
	"bytes"
	"context"
	"encoding/base32"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/auth/totp"
	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/settings"
)

// halvoOn runs the CLI against the test panel's database and clock.
func halvoOn(p *paneltest.Panel, stdin io.Reader, args ...string) run {
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvPublicURL: p.URL}
	var out, errOut bytes.Buffer
	code := cli.Main(context.Background(), args, cli.IO{
		Stdin: stdin, Stdout: &out, Stderr: &errOut, Clock: p.Clock,
		Env: func(k string) string { return env[k] },
	})
	return run{code: code, stdout: out.String(), stderr: errOut.String()}
}

func sessionOf(res paneltest.Response) string {
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			return c.Value
		}
	}
	return ""
}

// enrollTotp gives u a TOTP factor through the account API and returns
// the session cookie it used.
func enrollTotp(t *testing.T, p *paneltest.Panel, u paneltest.User) string {
	t.Helper()
	cookie := p.Login(u)
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: cookie,
		Body: map[string]string{"method": "password", "password": u.Password}})
	if res.Status != http.StatusOK {
		t.Fatalf("sudo: %d %s", res.Status, res.Body)
	}
	cookie = sessionOf(res)
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/setup", Cookie: cookie})
	if res.Status != http.StatusOK {
		t.Fatalf("totp setup: %d %s", res.Status, res.Body)
	}
	var setup struct {
		Secret string `json:"secret"`
	}
	res.JSON(t, &setup)
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(setup.Secret, "="))
	if err != nil {
		t.Fatal(err)
	}
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/confirm", Cookie: cookie,
		Body: map[string]string{"code": totp.Code(raw, totp.Step(p.Clock.Now()))}})
	if res.Status != http.StatusOK {
		t.Fatalf("totp confirm: %d %s", res.Status, res.Body)
	}
	if c := sessionOf(res); c != "" {
		cookie = c
	}
	return cookie
}

func factorCount(t *testing.T, p *paneltest.Panel, userID string) int {
	t.Helper()
	kinds, err := p.App.Auth.UserFactors(context.Background(), nil, userID)
	if err != nil {
		t.Fatal(err)
	}
	return len(kinds)
}

func events(t *testing.T, p *paneltest.Panel, name, userID string) (n int, actorKind string, props string) {
	t.Helper()
	err := p.Pool.QueryRow(context.Background(), `SELECT count(*), coalesce(max(e.actor_kind), ''), coalesce(max(e.properties::text), '')
		FROM activity.events e JOIN activity.event_subjects s ON s.event_id = e.id AND s.occurred_at = e.occurred_at
		WHERE e.event = $1 AND s.subject_type = 'user' AND s.subject_id = $2`, name, userID).Scan(&n, &actorKind, &props)
	if err != nil {
		t.Fatal(err)
	}
	return n, actorKind, props
}

func authState(t *testing.T, p *paneltest.Panel, cookie string) (int, string) {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/state", Cookie: cookie})
	var out struct {
		State string `json:"state"`
	}
	if res.Status == http.StatusOK {
		res.JSON(t, &out)
	}
	return res.Status, out.State
}

// SPEC-0009 AC-19 (D27, D45, D80, P-BASE-10): `halvo user disable-mfa`
// removes every factor of the user, signs out every session and records
// admin:user.mfa-disabled with actor system; an unknown address fails and
// changes nothing.
// AC: SPEC-0009 AC-19
func TestDisableMfaCLI(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("factor-user", false)
	cookie := enrollTotp(t, p, u)
	if factorCount(t, p, u.ID) != 1 {
		t.Fatal("no factor enrolled")
	}
	if r := halvoOn(p, strings.NewReader(""), "user", "disable-mfa", "--dev", "nobody@example.test"); r.code == 0 {
		t.Fatal("an unknown address was accepted")
	}
	if r := halvoOn(p, strings.NewReader(""), "user", "disable-mfa", "--dev"); r.code == 0 {
		t.Fatal("a missing address was accepted")
	}
	if factorCount(t, p, u.ID) != 1 {
		t.Fatal("a refused call removed the factor")
	}
	r := halvoOn(p, strings.NewReader(""), "user", "disable-mfa", "--dev", strings.ToUpper(u.Email))
	if r.code != 0 {
		t.Fatalf("disable-mfa: %d %s", r.code, r.stderr)
	}
	if factorCount(t, p, u.ID) != 0 {
		t.Fatal("the factor survived disable-mfa")
	}
	if st, _ := authState(t, p, cookie); st != http.StatusUnauthorized {
		t.Fatalf("the old session survived: %d", st)
	}
	if n, kind, _ := events(t, p, string(genactivity.AdminUserMfaDisabled), u.ID); n != 1 || kind != "system" {
		t.Fatalf("admin:user.mfa-disabled: %d %q", n, kind)
	}
	// SPEC-0009 D97: the OS user is recorded in the command's log line.
	if !strings.Contains(r.stderr, `"os_user":"`) || !strings.Contains(r.stderr, "disable-mfa") {
		t.Fatalf("disable-mfa log without the OS user: %s", r.stderr)
	}
	// The user signs in with the password alone afterwards.
	if st, state := authState(t, p, p.Login(u)); st != http.StatusOK || state != "authenticated" {
		t.Fatalf("login after disable-mfa: %d %s", st, state)
	}
}

var recoverLink = regexp.MustCompile(`^(http://127\.0\.0\.1:[0-9]+)/recover#token=([A-Za-z0-9_-]{20,128})\n$`)

// SPEC-0009 AC-19 (D45, D80, D12): a sole root admin with lost factors and
// auth.password_login = disabled under auth.mfa_required = all recovers
// without database hand edits: `halvo auth recover` refuses without a
// terminal unless --yes and honors a "no" on the terminal, then removes the
// factors, signs out every session, records admin:user.recovered (actor
// system, the OS user) and prints <public URL>/recover#token=<ticket> once;
// redeeming it sets a new password and leads to mfa_setup_required under
// enforcement; the ticket works once.
// AC: SPEC-0009 AC-19
func TestAuthRecoverCLI(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("sole-root", true)
	cookie := enrollTotp(t, p, root)
	if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
		"auth.password_login": {Value: "disabled"}, "auth.mfa_required": {Value: "all"},
	}); err != nil {
		t.Fatal(err)
	}

	if r := halvoOn(p, strings.NewReader("y\n"), "auth", "recover", "--dev", "sole-root"); r.code == 0 || !strings.Contains(r.stderr, "--yes") {
		t.Fatalf("recover without a terminal: %d %s", r.code, r.stderr)
	}
	if r := halvoOn(p, fakeTTY{strings.NewReader("n\n")}, "auth", "recover", "--dev", "sole-root"); r.code == 0 || r.stdout != "" {
		t.Fatalf("recover answered no: %d %q", r.code, r.stdout)
	}
	if r := halvoOn(p, strings.NewReader(""), "auth", "recover", "--dev", "--yes", "nobody"); r.code == 0 || r.stdout != "" {
		t.Fatalf("recover of an unknown user: %d %q", r.code, r.stdout)
	}
	if factorCount(t, p, root.ID) != 1 {
		t.Fatal("a refused recover removed the factor")
	}

	r := halvoOn(p, fakeTTY{strings.NewReader("y\n")}, "auth", "recover", "--dev", "Sole-Root")
	if r.code != 0 {
		t.Fatalf("recover: %d %s", r.code, r.stderr)
	}
	m := recoverLink.FindStringSubmatch(r.stdout)
	if m == nil || m[1] != p.URL {
		t.Fatalf("printed link %q", r.stdout)
	}
	ticket := m[2]
	if strings.Contains(r.stderr, ticket) || strings.Contains(p.Logs.String(), ticket) {
		t.Fatal("the ticket reached stderr or a log")
	}
	if factorCount(t, p, root.ID) != 0 {
		t.Fatal("the factor survived the recovery")
	}
	if st, _ := authState(t, p, cookie); st != http.StatusUnauthorized {
		t.Fatalf("the old session survived: %d", st)
	}
	n, kind, props := events(t, p, string(genactivity.AdminUserRecovered), root.ID)
	if n != 1 || kind != "system" || !strings.Contains(props, `"os_user"`) {
		t.Fatalf("admin:user.recovered: %d %q %s", n, kind, props)
	}

	const next = "a brand new recovery passphrase"
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/recover", Body: map[string]string{"ticket": ticket, "new_password": next}})
	if res.Status != http.StatusOK {
		t.Fatalf("redeem: %d %s", res.Status, res.Body)
	}
	if st, state := authState(t, p, sessionOf(res)); st != http.StatusOK || state != "mfa_setup_required" {
		t.Fatalf("after redeem under enforcement: %d %s", st, state)
	}
	again := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/recover", Body: map[string]string{"ticket": ticket, "new_password": next + " again"}})
	if again.Status != http.StatusUnprocessableEntity {
		t.Fatalf("second redeem: %d %s", again.Status, again.Body)
	}
}
