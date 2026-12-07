package activity_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

type visWorld struct {
	t                                     *testing.T
	p                                     *paneltest.Panel
	root, owner, member, reader, stranger paneltest.User
	rootCk, ownerCk, memberCk, readerCk   string
	strangerCk                            string
	srv, memberSub, readerSub, nodeID     string
}

func newVisWorld(t *testing.T) *visWorld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	w := &visWorld{t: t, p: p}
	w.root, w.owner = p.CreateUser("root", true), p.CreateUser("owner", false)
	w.member, w.reader, w.stranger = p.CreateUser("member", false), p.CreateUser("reader", false), p.CreateUser("stranger", false)
	w.rootCk, w.ownerCk, w.memberCk, w.readerCk, w.strangerCk = p.Login(w.root), p.Login(w.owner), p.Login(w.member), p.Login(w.reader), p.Login(w.stranger)
	d := p.EnrollNode("n")
	d.MustHello(t)
	w.nodeID = d.NodeID
	w.srv, _ = p.CreateServer(w.rootCk, d.NodeID, w.owner.ID)
	w.memberSub, w.readerSub = ids.New(ids.Subuser), ids.New(ids.Subuser)
	for _, m := range []struct{ id, user, perms string }{
		{w.memberSub, w.member.ID, "{server.details.read}"},
		{w.readerSub, w.reader.ID, "{server.details.read,server.activity.read}"},
	} {
		if _, err := p.Pool.Exec(context.Background(), `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
			VALUES ($1, $2, $3, $4, now(), now())`, m.id, w.srv, m.user, m.perms); err != nil {
			t.Fatal(err)
		}
	}
	w.seed()
	return w
}

func (w *visWorld) record(evs ...genactivity.Event) {
	w.t.Helper()
	ctx := context.Background()
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		for _, ev := range evs {
			w.p.Clock.Advance(time.Second)
			if err := w.p.App.Recorder.Record(ctx, tx, ev); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		w.t.Fatal(err)
	}
}

func props[T interface {
	Build() (map[string]any, error)
}](t *testing.T, p T) map[string]any {
	t.Helper()
	m, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// seed records, oldest first: the owner renames (IP), the owner adds the
// member as subuser (user subject), an admin reinstalls (acting admin), an
// admin audit event, the owner's login and a failed login of the owner.
func (w *visWorld) seed() {
	t := w.t
	user := func(u paneltest.User, admin bool) genactivity.Actor {
		return genactivity.Actor{Kind: genactivity.UserActor, ID: u.ID, IsAdmin: admin}
	}
	w.record(
		genactivity.Event{Name: genactivity.ServerSettingsRename, Actor: user(w.owner, false), ServerID: w.srv, IP: netip.MustParseAddr("192.0.2.10"),
			Properties: props(t, genactivity.ServerSettingsRenameProperties{OldName: "a", NewName: "b"})},
		genactivity.Event{Name: genactivity.ServerSubuserCreate, Actor: user(w.owner, false), ServerID: w.srv, IP: netip.MustParseAddr("2001:db8::1"),
			Subjects:   []genactivity.Subject{{Type: "user", ID: w.member.ID}, {Type: "subuser", ID: w.memberSub}},
			Properties: props(t, genactivity.ServerSubuserCreateProperties{PermissionCount: 1})},
		genactivity.Event{Name: genactivity.ServerReinstall, Actor: user(w.root, true), ServerID: w.srv, IP: netip.MustParseAddr("198.51.100.7"), Properties: map[string]any{"command_id": ids.New(ids.Command)}},
		genactivity.Event{Name: genactivity.AdminServerSuspend, Actor: user(w.root, false), IP: netip.MustParseAddr("198.51.100.7"),
			Subjects: []genactivity.Subject{{Type: "server", ID: w.srv}}, Properties: map[string]any{}},
		genactivity.Event{Name: genactivity.AuthLogin, Actor: user(w.owner, false), IP: netip.MustParseAddr("192.0.2.10"),
			Subjects: []genactivity.Subject{{Type: "user", ID: w.owner.ID}}, Properties: props(t, genactivity.AuthLoginProperties{Method: "password"})},
		genactivity.Event{Name: genactivity.AuthLoginFailed, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, IP: netip.MustParseAddr("203.0.113.9"),
			Subjects: []genactivity.Subject{{Type: "user", ID: w.owner.ID}}, Properties: props(t, genactivity.AuthLoginFailedProperties{Reason: "bad_password"})},
	)
}

type listed struct {
	Data []struct {
		ID    int64  `json:"id"`
		Event string `json:"event"`
		Actor struct {
			Kind string  `json:"kind"`
			ID   *string `json:"id"`
			Name *string `json:"name"`
		} `json:"actor"`
		Subjects []struct {
			Type string  `json:"type"`
			ID   *string `json:"id"`
			Name *string `json:"name"`
		} `json:"subjects"`
		IP         *string        `json:"ip"`
		Properties map[string]any `json:"properties"`
	} `json:"data"`
	NextCursor *string `json:"next_cursor"`
}

func (w *visWorld) get(cookie, path string, want int) (listed, string) {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
	if res.Status != want {
		w.t.Fatalf("GET %s: %d %s", path, res.Status, res.Body)
	}
	var l listed
	if want == http.StatusOK {
		res.JSON(w.t, &l)
	}
	return l, string(res.Body)
}

func events(l listed) string {
	names := make([]string, len(l.Data))
	for i, e := range l.Data {
		names[i] = e.Event
	}
	return strings.Join(names, ",")
}

// AC-04 (D4, SPEC-0005 D52): server activity hides IPs and acting admins'
// events (setting on/off), shows subusers as membership IDs and the owner
// as the owner marker, never a usr_ ID; it needs server.activity.read.
// AC: SPEC-0008 AC-04
func TestServerActivityVisibility(t *testing.T) {
	w := newVisWorld(t)
	path := "/api/client/servers/" + w.srv + "/activity"
	for _, ck := range []string{w.ownerCk, w.readerCk} {
		l, body := w.get(ck, path, http.StatusOK)
		if got := events(l); got != "server:subuser.create,server:settings.rename" {
			t.Fatalf("events %s", got)
		}
		if strings.Contains(body, "usr_") || strings.Contains(body, "192.0.2.10") || strings.Contains(body, "2001:db8") {
			t.Fatalf("server activity leaks a global ID or an IP: %s", body)
		}
		create := l.Data[0]
		if *create.Actor.ID != "owner" || *create.Actor.Name != "owner" || create.IP != nil {
			t.Fatalf("actor %+v", create.Actor)
		}
		if len(create.Subjects) != 3 || create.Subjects[0].Type != "server" || *create.Subjects[0].Name != "srv" ||
			create.Subjects[1].Type != "user" || *create.Subjects[1].ID != w.memberSub || *create.Subjects[1].Name != "member" ||
			create.Subjects[2].Type != "subuser" || *create.Subjects[2].ID != w.memberSub {
			t.Fatalf("subjects %+v", create.Subjects)
		}
	}
	w.get(w.memberCk, path, http.StatusForbidden)
	w.get(w.strangerCk, path, http.StatusNotFound)
	w.get(w.ownerCk, "/api/client/servers/"+ids.New(ids.Server)+"/activity", http.StatusNotFound)
	// Root sees IPs (admin.activity.ips) but acting admins' events only with
	// activity.show_admin_on_servers.
	l, _ := w.get(w.rootCk, path, http.StatusOK)
	if events(l) != "server:subuser.create,server:settings.rename" || l.Data[1].IP == nil || *l.Data[1].IP != "192.0.2.10" {
		t.Fatalf("root view %s %+v", events(l), l.Data[1].IP)
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: w.rootCk,
		Body: map[string]any{"values": map[string]any{"activity.show_admin_on_servers": true}}}); res.Status != http.StatusOK {
		t.Fatalf("enable: %d %s", res.Status, res.Body)
	}
	l, body := w.get(w.ownerCk, path, http.StatusOK)
	if events(l) != "server:reinstall,server:subuser.create,server:settings.rename" || l.Data[0].Actor.ID != nil || *l.Data[0].Actor.Name != "root" {
		t.Fatalf("with the setting: %s %+v", events(l), l.Data[0].Actor)
	}
	if strings.Contains(body, "usr_") || strings.Contains(body, "198.51.100.7") {
		t.Fatalf("admin event leaks: %s", body)
	}
	// Event filter, paging.
	l, _ = w.get(w.ownerCk, path+"?event=server:settings.rename", http.StatusOK)
	if events(l) != "server:settings.rename" {
		t.Fatalf("filter %s", events(l))
	}
	l, _ = w.get(w.ownerCk, path+"?limit=2", http.StatusOK)
	if len(l.Data) != 2 || l.NextCursor == nil {
		t.Fatalf("page 1 %s %v", events(l), l.NextCursor)
	}
	l2, _ := w.get(w.ownerCk, path+"?limit=2&cursor="+url.QueryEscape(*l.NextCursor), http.StatusOK)
	if events(l2) != "server:settings.rename" || l2.NextCursor != nil {
		t.Fatalf("page 2 %s", events(l2))
	}
	for _, q := range []string{"?cursor=x", "?limit=0", "?limit=101", "?event=server:nope", "?event=halvo:webhook.test"} {
		_, body := w.get(w.ownerCk, path+q, http.StatusUnprocessableEntity)
		if !strings.Contains(body, "validation_failed") {
			t.Fatalf("%s: %s", q, body)
		}
	}
	// Suspended: only root reads.
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, w.srv); err != nil {
		t.Fatal(err)
	}
	_, body = w.get(w.ownerCk, path, http.StatusConflict)
	if !strings.Contains(body, "server_suspended") {
		t.Fatal(body)
	}
	w.get(w.rootCk, path, http.StatusOK)
}

// AC-04 (D4, D5): account activity shows the caller's own events with
// their IPs and the account events about them, never auth:login.failed.
// The fixtures' real logins (auth records through the panel's Recorder,
// TASK-0069) are the oldest own events; admin:user.create of the fixture
// accounts has a system actor and admin scope, so it is not in any
// account view.
// AC: SPEC-0008 AC-04
func TestAccountActivity(t *testing.T) {
	w := newVisWorld(t)
	l, body := w.get(w.ownerCk, "/api/client/account/activity", http.StatusOK)
	if got := events(l); got != "auth:login,server:subuser.create,server:settings.rename,auth:login" {
		t.Fatalf("events %s", got)
	}
	if strings.Contains(body, "203.0.113.9") || strings.Contains(body, "login.failed") {
		t.Fatalf("failed login leaks to its subject: %s", body)
	}
	for _, e := range l.Data {
		if e.IP == nil || *e.Actor.ID != w.owner.ID || *e.Actor.Name != "owner" {
			t.Fatalf("own event %+v", e)
		}
	}
	// Global IDs in the account projection.
	if *l.Data[1].Subjects[1].ID != w.member.ID {
		t.Fatalf("subjects %+v", l.Data[1].Subjects)
	}
	l, _ = w.get(w.memberCk, "/api/client/account/activity", http.StatusOK)
	if got := events(l); got != "auth:login" {
		t.Fatalf("member sees %s, want only its own login", got)
	}
	// F7: audit events the caller performed need admin.audit.read; F11: a
	// failed login is hidden in the actor branch too.
	user := genactivity.Actor{Kind: genactivity.UserActor, ID: w.member.ID}
	w.record(
		genactivity.Event{Name: genactivity.AdminServerSuspend, Actor: user, Subjects: []genactivity.Subject{{Type: "server", ID: w.srv}}, Properties: map[string]any{}},
		genactivity.Event{Name: genactivity.AuthLoginFailed, Actor: user, Subjects: []genactivity.Subject{{Type: "user", ID: w.member.ID}},
			Properties: props(t, genactivity.AuthLoginFailedProperties{Reason: "bad_password"})},
	)
	if l, _ = w.get(w.memberCk, "/api/client/account/activity", http.StatusOK); events(l) != "auth:login" {
		t.Fatalf("member sees %s, want only its own login", events(l))
	}
	l, _ = w.get(w.rootCk, "/api/client/account/activity", http.StatusOK)
	if got := events(l); got != "admin:server.suspend,server:reinstall,admin:server.create,auth:login" {
		t.Fatalf("root's own audit events: %s", got)
	}
	w.get("", "/api/client/account/activity", http.StatusUnauthorized)
}

// AC-04 (D4): the audit log needs admin.audit.read and filters by event,
// scope, actor, subject, server and time. Before the six seeded events,
// the fixtures recorded real events: admin:user.create for each of the
// five accounts (oldest first: root, owner, member, reader, stranger),
// their five logins in the same order (TASK-0069), then the node's
// creation and enrollment and the server's creation (TASK-0072).
// AC: SPEC-0008 AC-04
func TestAdminActivityFilters(t *testing.T) {
	w := newVisWorld(t)
	base := "/api/application/activity"
	w.get(w.ownerCk, base, http.StatusForbidden)
	l, _ := w.get(w.rootCk, base, http.StatusOK)
	infra := ",admin:server.create,admin:node.enroll,admin:node.create"
	fixtures := infra + strings.Repeat(",auth:login", 5) + strings.Repeat(",admin:user.create", 5)
	if got := events(l); got != "auth:login.failed,auth:login,admin:server.suspend,server:reinstall,server:subuser.create,server:settings.rename"+fixtures || l.Data[0].IP == nil {
		t.Fatalf("all %s", got)
	}
	since := url.QueryEscape(w.p.Clock.Now().Add(-time.Second).Format(time.RFC3339Nano))
	for q, want := range map[string]string{
		"?scope=admin":           "admin:server.suspend" + infra + strings.Repeat(",admin:user.create", 5),
		"?event=auth:login":      "auth:login" + strings.Repeat(",auth:login", 5),
		"?actor_id=" + w.root.ID: "admin:server.suspend,server:reinstall,admin:server.create,auth:login",
		"?subject_type=user&subject_id=" + w.member.ID: "server:subuser.create,auth:login,admin:user.create",
		"?subject_id=" + w.owner.ID:                    "auth:login.failed,auth:login,auth:login,admin:user.create",
		"?server_id=" + w.srv:                          "server:reinstall,server:subuser.create,server:settings.rename,admin:server.create",
		"?since=" + since:                              "auth:login.failed,auth:login",
		"?until=" + since + "&scope=server":            "server:reinstall,server:subuser.create,server:settings.rename",
		"?scope=account":                               "auth:login.failed,auth:login" + strings.Repeat(",auth:login", 5),
		"?subject_type=backup":                         "",
	} {
		l, _ := w.get(w.rootCk, base+q, http.StatusOK)
		if got := events(l); got != want {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
	for _, q := range []string{"?scope=nope", "?subject_type=nope", "?actor_id=usr_x", "?server_id=" + w.root.ID, "?since=" + since + "&until=" + since} {
		w.get(w.rootCk, base+q, http.StatusUnprocessableEntity)
	}
	raw, _ := json.Marshal(l)
	if len(raw) == 0 {
		t.Fatal("empty")
	}
}
