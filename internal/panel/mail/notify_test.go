package mail_test

import (
	"context"
	"encoding/json"
	"mime"
	netmail "net/mail"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/mail/smtpfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
)

type notifyWorld struct {
	p      *paneltest.Panel
	owner  paneltest.User
	member paneltest.User
	srv    string
}

func newNotifyWorld(t *testing.T) *notifyWorld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	admin := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	d := p.EnrollNode("n")
	d.MustHello(t)
	srv, _ := p.CreateServer(p.Login(admin), d.NodeID, owner.ID)
	return &notifyWorld{p: p, owner: owner, member: p.CreateUser("member", false), srv: srv}
}

func (w *notifyWorld) record(t *testing.T, ev genactivity.Event, opts ...genactivity.RecordOption) {
	t.Helper()
	if err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
		return w.p.App.Recorder.Record(context.Background(), tx, ev, opts...)
	}); err != nil {
		t.Fatal(err)
	}
}

type outboxRow struct {
	Template, Recipient, Data string
	UserID, CauseServer       *string
	CauseActor                *string
	EventID                   *int64
}

func (w *notifyWorld) rows(t *testing.T) []outboxRow {
	t.Helper()
	rows, err := w.p.Pool.Query(context.Background(), `SELECT template, recipient_address, data::text, recipient_user_id, cause_server_id, cause_actor_id, event_id FROM mail.outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []outboxRow
	for rows.Next() {
		var r outboxRow
		if err := rows.Scan(&r.Template, &r.Recipient, &r.Data, &r.UserID, &r.CauseServer, &r.CauseActor, &r.EventID); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func (w *notifyWorld) clear(t *testing.T) {
	t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), `DELETE FROM mail.outbox`); err != nil {
		t.Fatal(err)
	}
}

func props(t *testing.T, p interface {
	Build() (map[string]any, error)
}) map[string]any {
	t.Helper()
	m, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func jsonData(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// D12, D14, D57: the mail OutboxWriter queues the catalog's template for
// the right recipient in the event's transaction, with allowlisted data
// and the D41 fairness keys; nothing is queued while mail is not
// configured.
func TestNotifierQueuesCatalogMails(t *testing.T) {
	w := newNotifyWorld(t)
	actor := genactivity.Actor{Kind: genactivity.UserActor, ID: w.owner.ID}
	install := genactivity.Event{Name: genactivity.ServerInstallFinish, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, ServerID: w.srv,
		Properties: props(t, genactivity.ServerInstallFinishProperties{Succeeded: false, ExitCode: 3})}
	w.record(t, install)
	if rows := w.rows(t); len(rows) != 0 {
		t.Fatal("queued without SMTP configuration:", rows)
	}
	s := smtpfake.Start(t, smtpfake.Options{})
	configure(t, w.p, s.Host(), s.Port(), mail.EncryptionNone)
	w.record(t, install)
	subuserID := ids.New(ids.Subuser)
	member := []genactivity.Subject{{Type: "user", ID: w.member.ID}, {Type: "subuser", ID: subuserID}}
	w.record(t, genactivity.Event{Name: genactivity.ServerSubuserCreate, Actor: actor, ServerID: w.srv, Subjects: member,
		Properties: props(t, genactivity.ServerSubuserCreateProperties{PermissionCount: 7})})
	w.record(t, genactivity.Event{Name: genactivity.ServerSubuserDelete, Actor: actor, ServerID: w.srv, Subjects: member, Properties: map[string]any{}})
	w.record(t, genactivity.Event{Name: genactivity.AccountPasswordChange, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.member.ID},
		Subjects: []genactivity.Subject{{Type: "user", ID: w.member.ID}}, Properties: map[string]any{}})
	// TASK-0072 (D14): backup_finished also needs the owner's per-server
	// toggles, which are off by default.
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO mail.server_notification_settings (user_id, server_id, backup_finished_manual, backup_finished_scheduled, updated_at) VALUES ($1, $2, true, true, now())`, w.owner.ID, w.srv); err != nil {
		t.Fatal(err)
	}
	backup := []genactivity.Subject{{Type: "backup", ID: ids.New(ids.Backup)}}
	w.record(t, genactivity.Event{Name: genactivity.ServerBackupFail, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, ServerID: w.srv, Subjects: backup,
		Properties: props(t, genactivity.ServerBackupFailProperties{ErrorType: "urn:halvo:problem:internal"})})
	rows := w.rows(t)
	if len(rows) != 5 {
		t.Fatalf("%+v", rows)
	}
	want := []struct {
		template, to string
		data         map[string]any
	}{
		{"install_finished", w.owner.Email, map[string]any{"server_id": w.srv, "server_name": "srv", "succeeded": false}},
		{"subuser_added", w.member.Email, map[string]any{"server_id": w.srv, "server_name": "srv", "permission_count": float64(7)}},
		{"subuser_removed", w.member.Email, map[string]any{"server_id": w.srv, "server_name": "srv"}},
		{"password_changed", w.member.Email, map[string]any{}},
		{"backup_finished", w.owner.Email, map[string]any{"server_id": w.srv, "server_name": "srv", "succeeded": false}},
	}
	for i, r := range rows {
		got := jsonData(t, r.Data)
		if r.Template != want[i].template || r.Recipient != want[i].to || len(got) != len(want[i].data) || r.EventID == nil {
			t.Fatalf("%d: %+v", i, r)
		}
		for k, v := range want[i].data {
			if got[k] != v {
				t.Fatalf("%d: %s = %v, want %v", i, k, got[k], v)
			}
		}
	}
	if rows[0].CauseServer == nil || *rows[0].CauseServer != w.srv || rows[0].CauseActor != nil {
		t.Fatal("install fairness keys", rows[0])
	}
	if rows[1].CauseActor == nil || *rows[1].CauseActor != w.owner.ID {
		t.Fatal("subuser fairness keys", rows[1])
	}
	// The rendered mail reaches the fake with the escaped server name.
	if n, err := w.p.App.MailDelivery.Deliver(context.Background()); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	subjects := []string{}
	for _, m := range s.Messages() {
		msg, err := netmail.ReadMessage(strings.NewReader(m.Data))
		if err != nil {
			t.Fatal(err)
		}
		subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
		subjects = append(subjects, subject)
	}
	if !strings.Contains(strings.Join(subjects, "|"), "Installation failed: srv") || !strings.Contains(strings.Join(subjects, "|"), "You were added to the server srv") {
		t.Fatal(subjects)
	}
}

// D14, D17, D57: an instance toggle turned off and WithoutMail() suppress
// the mail; the event itself is still recorded.
func TestNotifierTogglesAndWithoutMail(t *testing.T) {
	w := newNotifyWorld(t)
	configure(t, w.p, "127.0.0.1", 2525, mail.EncryptionNone)
	if _, err := w.p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"mail.notify.install_finished": {Value: false}}); err != nil {
		t.Fatal(err)
	}
	w.record(t, genactivity.Event{Name: genactivity.ServerInstallFinish, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, ServerID: w.srv,
		Properties: props(t, genactivity.ServerInstallFinishProperties{Succeeded: true})})
	member := []genactivity.Subject{{Type: "user", ID: w.member.ID}, {Type: "subuser", ID: ids.New(ids.Subuser)}}
	w.record(t, genactivity.Event{Name: genactivity.ServerSubuserCreate, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.owner.ID}, ServerID: w.srv,
		Subjects: member, Properties: props(t, genactivity.ServerSubuserCreateProperties{PermissionCount: 1})}, genactivity.WithoutMail())
	if rows := w.rows(t); len(rows) != 0 {
		t.Fatalf("%+v", rows)
	}
	var events int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM activity.events WHERE event IN ('server:install.finish', 'server:subuser.create')`).Scan(&events); err != nil || events != 2 {
		t.Fatal(events, err)
	}
	// The per-user hook of TASK-0072 can refuse a recipient.
	w.clear(t)
	if _, err := w.p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"mail.notify.install_finished": {Clear: true}}); err != nil {
		t.Fatal(err)
	}
	ev := genactivity.Event{Name: genactivity.ServerInstallFinish, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, ServerID: w.srv,
		Properties: props(t, genactivity.ServerInstallFinishProperties{Succeeded: true})}
	refusing := activity.NewRecorder(w.p.Clock)
	var asked string
	if err := refusing.RegisterOutbox(activity.OutboxMail, &mail.Notifier{Outbox: w.p.App.Mail, Settings: w.p.App.Settings,
		Allow: func(_ context.Context, _ pgx.Tx, _ activity.Recorded, userID string) (bool, error) {
			asked = userID
			return false, nil
		}}); err != nil {
		t.Fatal(err)
	}
	if err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error { return refusing.Record(context.Background(), tx, ev) }); err != nil {
		t.Fatal(err)
	}
	if rows := w.rows(t); len(rows) != 0 || asked != w.owner.ID {
		t.Fatalf("%+v %s", rows, asked)
	}
	w.record(t, ev)
	if rows := w.rows(t); len(rows) != 1 || rows[0].Template != "install_finished" {
		t.Fatalf("%+v", rows)
	}
}
