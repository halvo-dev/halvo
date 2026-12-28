package mail_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime"
	netmail "net/mail"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	genactivity "github.com/halvo/halvo/gen/activity"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/mail/smtpfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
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

// Names are text of the server's users. Whatever they spell, the event is
// recorded and its mail queued.
//
// Task: TASK-0661
func TestNotifierQueuesNamesWithAnEscapeSequence(t *testing.T) {
	w := newNotifyWorld(t)
	s := smtpfake.Start(t, smtpfake.Options{})
	configure(t, w.p, s.Host(), s.Port(), mail.EncryptionNone)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET name = $2 WHERE id = $1`, w.srv, escapeText); err != nil {
		t.Fatal(err)
	}
	system := genactivity.Actor{Kind: genactivity.SystemActor}
	w.record(t, genactivity.Event{Name: genactivity.ServerInstallFinish, Actor: system, ServerID: w.srv,
		Properties: props(t, genactivity.ServerInstallFinishProperties{Succeeded: true})})
	w.record(t, genactivity.Event{Name: genactivity.ServerReinstallFinish, Actor: system, ServerID: w.srv,
		Properties: props(t, genactivity.ServerReinstallFinishProperties{Succeeded: false, ExitCode: 1})})
	rows := w.rows(t)
	if len(rows) != 2 || rows[0].Template != "install_finished" || rows[1].Template != "reinstall_finished" {
		t.Fatalf("queued %+v, want both mails", rows)
	}
	for _, r := range rows {
		if got := jsonData(t, r.Data)["server_name"]; got != escapeText {
			t.Errorf("%s: server name %q, want %q", r.Template, got, escapeText)
		}
	}
	if n, err := w.p.App.MailDelivery.Deliver(t.Context()); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	for _, m := range s.Messages() {
		msg, err := netmail.ReadMessage(strings.NewReader(m.Data))
		if err != nil {
			t.Fatal(err)
		}
		if subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject")); !strings.HasSuffix(subject, escapeText) {
			t.Errorf("subject %q does not name the server", subject)
		}
	}
}

// A mail that cannot be queued costs only itself: the event and the change
// around it stay, and the sweep logs one line without a value of the mail or
// of the settings.
//
// Task: TASK-0661
func TestNotifierDropsARefusedMailAlone(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		// secret must not be in the log.
		secret  string
		prepare func(t *testing.T, w *notifyWorld)
	}{
		{"no recipient address", "message", "no-address", func(t *testing.T, w *notifyWorld) {
			if _, err := w.p.Pool.Exec(t.Context(), `UPDATE auth.users SET email = 'no-address' WHERE id = $1`, w.owner.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"changed master key", "mail_configuration", "mail-password", func(t *testing.T, w *notifyWorld) {
			before, err := keys.Seal(secret.FromBytes(bytes.Repeat([]byte{7}, 32)), "setting/mail.password", secret.New("mail-password"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.App.Settings.Update(t.Context(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
				map[string]settings.Change{"mail.password": {Value: "mail-password"}}); err != nil {
				t.Fatal(err)
			}
			if tag, err := w.p.Pool.Exec(t.Context(), `UPDATE platform.settings SET ciphertext = $1 WHERE key = 'mail.password'`, before); err != nil || tag.RowsAffected() != 1 {
				t.Fatal(tag, err)
			}
			if _, err := w.p.App.MailDelivery.Config(t.Context()); err == nil {
				t.Fatal("the password of another master key was read")
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newNotifyWorld(t)
			configure(t, w.p, "127.0.0.1", 2525, mail.EncryptionNone)
			c.prepare(t, w)
			summaries := func() (found []string) {
				t.Helper()
				if err := w.p.App.MailDelivery.Sweep(t.Context()); err != nil {
					t.Fatal(err)
				}
				logs := w.p.Logs.String()
				if strings.Contains(logs, c.secret) {
					t.Errorf("a value is in the log:\n%s", logs)
				}
				for line := range strings.SplitSeq(logs, "\n") {
					if strings.Contains(line, "Notification mails refused as invalid and dropped (summary)") {
						found = append(found, line)
					}
				}
				return found
			}
			if got := summaries(); len(got) != 0 {
				t.Fatalf("logged without a refused mail: %v", got)
			}
			system := genactivity.Actor{Kind: genactivity.SystemActor}
			for range 3 {
				w.record(t, genactivity.Event{Name: genactivity.ServerInstallFinish, Actor: system, ServerID: w.srv,
					Properties: props(t, genactivity.ServerInstallFinishProperties{Succeeded: false, ExitCode: 3})})
			}
			var events, notifications int
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM activity.events WHERE event = 'server:install.finish'),
				(SELECT count(*) FROM notifications.notifications WHERE kind = 'server_install_failed' AND user_id = $1)`, w.owner.ID).Scan(&events, &notifications); err != nil {
				t.Fatal(err)
			}
			if rows := w.rows(t); events != 3 || notifications != 3 || len(rows) != 0 {
				t.Fatalf("%d events, %d notifications in the panel, mails %+v; want 3, 3 and none", events, notifications, rows)
			}
			got := summaries()
			if len(got) != 1 {
				t.Fatalf("%d summaries, want one: %v", len(got), got)
			}
			line := jsonData(t, got[0])
			if line["count"] != float64(3) || !reflect.DeepEqual(line["reasons"], []any{c.reason}) ||
				!reflect.DeepEqual(line["templates"], []any{"install_finished"}) || !reflect.DeepEqual(line["sample_server_ids"], []any{w.srv}) {
				t.Errorf("summary %v", line)
			}
			if again := summaries(); len(again) != 1 {
				t.Errorf("the next sweep logged the same mails again: %v", again)
			}
		})
	}
}

// readFault makes the settings fail on one key.
type readFault struct {
	mail.Settings
	secret func(ctx context.Context, dbtx db.DBTX) error
	port   int64
}

func (f readFault) Secret(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (secret.Secret, error) {
	if f.secret != nil {
		return secret.Secret{}, f.secret(ctx, dbtx)
	}
	return f.Settings.Secret(ctx, dbtx, k)
}

func (f readFault) Int(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (int64, error) {
	if f.port != 0 && k == gensettings.MailPort {
		return f.port, nil
	}
	return f.Settings.Int(ctx, dbtx, k)
}

// Settings that are read but make no sense cost the mail. An error of the
// database while they are read still fails the change.
//
// Task: TASK-0661
func TestNotifierTellsSettingsFromTheDatabase(t *testing.T) {
	w := newNotifyWorld(t)
	configure(t, w.p, "127.0.0.1", 2525, mail.EncryptionNone)
	for _, c := range []struct {
		name  string
		fault readFault
		code  string // of the database error, if the change fails
	}{
		{"port out of range", readFault{port: 70000}, ""},
		{"failed statement", readFault{secret: func(ctx context.Context, dbtx db.DBTX) error {
			_, err := dbtx.Exec(ctx, "SELECT 1/0")
			return err
		}}, "22012"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.fault.Settings = w.p.App.Settings
			recorder := activity.NewRecorder(w.p.Clock)
			if err := recorder.RegisterOutbox(activity.OutboxMail, &mail.Notifier{Outbox: w.p.App.Mail, Settings: c.fault}); err != nil {
				t.Fatal(err)
			}
			err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
				return recorder.Record(t.Context(), tx, genactivity.Event{Name: genactivity.ServerInstallFinish, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, ServerID: w.srv,
					Properties: props(t, genactivity.ServerInstallFinishProperties{Succeeded: true})})
			})
			var pgErr *pgconn.PgError
			if c.code == "" && err != nil || c.code != "" && (!errors.As(err, &pgErr) || pgErr.Code != c.code) {
				t.Errorf("record: %v, want the database error %q", err, c.code)
			}
			if rows := w.rows(t); len(rows) != 0 {
				t.Errorf("queued %+v", rows)
			}
		})
	}
}
