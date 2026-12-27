package http_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/secret"
)

// passwordFixture is a user whose every field one PATCH can change.
type passwordFixture struct {
	p          *paneltest.Panel
	root, user paneltest.User
	role       string
}

func newPasswordFixture(t *testing.T, o paneltest.Options) passwordFixture {
	t.Helper()
	f := passwordFixture{p: paneltest.New(t, o)}
	f.root, f.user = f.p.CreateUser("root", true), f.p.CreateUser("alice", false)
	f.role = createRole(t, f.p, f.p.Login(f.root), "Readers", []string{"admin.users.read"}, nil)
	return f
}

func (f passwordFixture) patch(cookie string, body map[string]any) paneltest.Response {
	return f.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/users/" + f.user.ID, Cookie: cookie, Body: body})
}

func (f passwordFixture) login(password string) int {
	return f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login",
		Body: map[string]string{"identifier": f.user.Username, "password": password}}).Status
}

// everyField is a body that changes every field besides password.
func (f passwordFixture) everyField() map[string]any {
	return map[string]any{
		"username": "alice2", "email": "alice2@example.test", "email_verified": true, "role_ids": []string{f.role}, "suspended": true,
		"external_id": "crm-1", "is_managed_externally": true, "first_name": "Alice", "last_name": "Example",
	}
}

// stored is the user's row with its roles, sessions and revocations.
func (f passwordFixture) stored(t *testing.T) string {
	t.Helper()
	var s string
	if err := f.p.Pool.QueryRow(context.Background(), `SELECT to_jsonb(u)::text
		|| (SELECT count(*) FROM authz.user_roles WHERE user_id = u.id)
		|| ' ' || (SELECT count(*) FROM auth.sessions WHERE user_id = u.id)
		|| ' ' || (SELECT head FROM authz.revocation_log_head)
		|| ' ' || (SELECT count(*) FROM mail.outbox)
		FROM auth.users u WHERE id = $1`, f.user.ID).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

const setPassword = "the admin chose this password"

// SPEC-0016 D34 (S-01): a session without sudo mode sets no password, and
// none of the other fields of the same request changes, whichever they are.
//
// Task: TASK-0616 AC-02
func TestAttackAdminPasswordWithoutSudoChangesNoField(t *testing.T) {
	f := newPasswordFixture(t, paneltest.Options{})
	rootCookie := f.p.Login(f.root)
	f.p.Login(f.user)
	before, last := f.stored(t), activitytest.LastID(t, f.p.Pool)
	bodies := []map[string]any{{}, f.everyField()}
	for name, value := range f.everyField() {
		bodies = append(bodies, map[string]any{name: value})
	}
	for _, body := range bodies {
		body["password"] = setPassword
		if res := f.patch(rootCookie, body); res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
			t.Errorf("%v: %d %s", body, res.Status, res.Body)
		}
		if after := f.stored(t); after != before {
			t.Fatalf("%v changed the user:\n%s\n%s", body, before, after)
		}
	}
	if now := activitytest.LastID(t, f.p.Pool); now != last {
		t.Errorf("a refused request recorded an event (%d → %d)", last, now)
	}
	if st := f.login(f.user.Password); st != http.StatusOK {
		t.Errorf("old password after the refusals: %d", st)
	}
}

// lateHasher ends every sudo ticket while the panel hashes one password.
type lateHasher struct {
	paneltest.FastHasher
	clock *clock.Manual
}

func (h lateHasher) Hash(password secret.Secret) (string, error) {
	if password.Reveal() == setPassword {
		h.clock.Advance(auth.SudoLifetime + time.Second)
	}
	hash, err := h.FastHasher.Hash(password)
	if err != nil {
		return "", fmt.Errorf("late hasher: %w", err)
	}
	return hash, nil
}

// SPEC-0016 D34 (S-01): a ticket that ends after the first check, while the
// password is hashed, refuses the password before another field is written.
//
// Task: TASK-0616 AC-02
func TestAttackAdminPasswordSudoEndsDuringRequest(t *testing.T) {
	c := clock.NewManual(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC))
	f := newPasswordFixture(t, paneltest.Options{Clock: c, Hasher: lateHasher{clock: c}})
	sudo := f.p.SudoLogin(f.root)
	before, last := f.stored(t), activitytest.LastID(t, f.p.Pool)
	body := f.everyField()
	body["password"] = setPassword
	if res := f.patch(sudo, body); res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
		t.Fatalf("ended ticket: %d %s", res.Status, res.Body)
	}
	if after := f.stored(t); after != before {
		t.Fatalf("the refused request changed the user:\n%s\n%s", before, after)
	}
	if now := activitytest.LastID(t, f.p.Pool); now != last {
		t.Errorf("a refused request recorded an event (%d → %d)", last, now)
	}
}

// SPEC-0016 D34 (S-03, S-13): with sudo mode the new password logs in and the
// old one does not, every session of the user ends, each node gets the
// revocation, one admin:user.password-set without properties is recorded and
// one password_changed mail goes to the address the user had before. The
// password is in no log line, event, mail or job.
//
// Task: TASK-0616 AC-02, AC-03, AC-04
func TestAdminPasswordSet(t *testing.T) {
	f := newPasswordFixture(t, paneltest.Options{})
	ctx := context.Background()
	if _, err := f.p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
		"mail.host": {Value: "smtp.example.test"}, "mail.from_address": {Value: "panel@example.test"},
	}); err != nil {
		t.Fatal(err)
	}
	f.p.EnrollNode("node-a")
	sudo, session := f.p.SudoLogin(f.root), f.p.Login(f.user)
	count := func(query string, args ...any) (n int) {
		t.Helper()
		if err := f.p.Pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	commands := count("SELECT count(*) FROM authz.revocation_commands")
	last := activitytest.LastID(t, f.p.Pool)
	if res := f.patch(sudo, map[string]any{"password": setPassword}); res.Status != http.StatusOK || strings.Contains(string(res.Body), setPassword) {
		t.Fatalf("set password: %d %s", res.Status, res.Body)
	}
	if st := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: session}).Status; st != http.StatusUnauthorized {
		t.Errorf("a session of the user is still valid: %d", st)
	}
	if n := count("SELECT count(*) FROM authz.revocation_commands"); n != commands+1 {
		t.Errorf("%d new revocation commands, want 1 for the node", n-commands)
	}
	if st := f.login(f.user.Password); st != http.StatusUnauthorized {
		t.Errorf("old password: %d", st)
	}
	if st := f.login(setPassword); st != http.StatusOK {
		t.Errorf("new password: %d", st)
	}
	activitytest.AssertOne(t, f.p.Pool, genactivity.AdminUserPasswordSet, activitytest.After(last), activitytest.HasSubject("user", f.user.ID),
		activitytest.Actor(genactivity.UserActor, f.root.ID), activitytest.Admin(true), activitytest.Props(map[string]any{}))
	activitytest.AssertNotRecorded(t, f.p.Pool, genactivity.AdminUserUpdate, activitytest.After(last))
	mails := func(address string) int {
		return count("SELECT count(*) FROM mail.outbox WHERE template = 'password_changed' AND recipient_user_id = $1 AND recipient_address = $2", f.user.ID, address)
	}
	if n := mails(f.user.Email); n != 1 {
		t.Errorf("%d password_changed mails, want 1", n)
	}

	// Whoever takes over an account changes the address with the password:
	// the notice still goes to the address from before.
	if res := f.patch(sudo, map[string]any{"password": setPassword + " 2", "email": "new@example.test"}); res.Status != http.StatusOK {
		t.Fatalf("password and address: %d %s", res.Status, res.Body)
	}
	if before, after := mails(f.user.Email), mails("new@example.test"); before != 2 || after != 0 {
		t.Errorf("password_changed: %d mails to the address from before, %d to the new one", before, after)
	}

	if strings.Contains(f.p.Logs.String(), setPassword) {
		t.Error("the password reached the log (S-13)")
	}
	for name, query := range map[string]string{
		"activity": "SELECT count(*) FROM activity.events e WHERE to_jsonb(e)::text LIKE '%' || $1 || '%'",
		"mail":     "SELECT count(*) FROM mail.outbox o WHERE to_jsonb(o)::text LIKE '%' || $1 || '%'",
		"jobs":     "SELECT count(*) FROM river_job j WHERE to_jsonb(j)::text LIKE '%' || $1 || '%'",
	} {
		if n := count(query, setPassword); n != 0 {
			t.Errorf("the password is in %d rows of %s (S-13)", n, name)
		}
	}
}

// SPEC-0016 D34, D49: an application key with admin.users.manage sets the
// password of a user without a sudo ticket, which it never has, and the event
// names the key. It never sets one of a root admin, and a password that breaks
// the rules is 422 at its field.
//
// Task: TASK-0616 AC-04
func TestAttackAdminPasswordByKey(t *testing.T) {
	f := newPasswordFixture(t, paneltest.Options{})
	root2 := f.p.CreateUser("root2", true)
	sudo := f.p.SudoLogin(f.root)
	bearer := func(scope string) (id, header string) {
		t.Helper()
		var key struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		}
		res := f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: sudo,
			Body: map[string]any{"description": scope, "scopes": []string{scope}}})
		res.JSON(t, &key)
		if res.Status != http.StatusCreated {
			t.Fatalf("create key: %d %s", res.Status, res.Body)
		}
		return key.ID, "Bearer " + key.Key
	}
	_, reader := bearer("admin.users.read")
	id, manager := bearer("admin.users.manage")
	before, last := f.stored(t), activitytest.LastID(t, f.p.Pool)
	for _, c := range []struct {
		name, key, target, password string
		status                      int
		code                        string
	}{
		{"without admin.users.manage", reader, f.user.ID, setPassword, http.StatusForbidden, "forbidden"},
		{"on a root admin", manager, root2.ID, setPassword, http.StatusForbidden, "target_not_dominated"},
		{"on its creator", manager, f.root.ID, setPassword, http.StatusForbidden, "forbidden"},
		{"weak password", manager, f.user.ID, "short", http.StatusUnprocessableEntity, "validation_failed"},
		{"allowed", manager, f.user.ID, setPassword, http.StatusOK, ""},
	} {
		res := f.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/users/" + c.target,
			Headers: map[string]string{"Authorization": c.key}, Body: map[string]any{"password": c.password}})
		if res.Status != c.status || c.code != "" && res.Code() != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.name, res.Status, res.Body, c.status, c.code)
		}
		if c.code == "validation_failed" && !strings.Contains(string(res.Body), `"/password"`) {
			t.Errorf("%s: no field in %s", c.name, res.Body)
		}
		if changed := f.stored(t) != before; changed != (c.status == http.StatusOK) {
			t.Errorf("%s: user changed %v", c.name, changed)
		}
	}
	activitytest.AssertOne(t, f.p.Pool, genactivity.AdminUserPasswordSet, activitytest.After(last), activitytest.HasSubject("user", f.user.ID),
		activitytest.Actor(genactivity.APIKeyActor, id))
	if st := f.login(setPassword); st != http.StatusOK {
		t.Errorf("the password a key set: %d", st)
	}
}
