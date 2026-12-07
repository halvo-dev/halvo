package mail_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/mail/smtpfake"
	"github.com/halvo/halvo/internal/panel/mail/store"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
)

// configure points the panel's mail settings at host:port (D11).
func configure(t *testing.T, p *paneltest.Panel, host string, port uint16, encryption string) {
	t.Helper()
	changes := map[string]settings.Change{
		"mail.host": {Value: host}, "mail.port": {Value: json.Number(strconv.Itoa(int(port)))},
		"mail.encryption": {Value: encryption}, "mail.from_address": {Value: "panel@example.test"},
		"mail.allow_private_network": {Value: true},
	}
	if _, err := p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, changes); err != nil {
		t.Fatal(err)
	}
}

// flood inserts n pending notification rows caused by server, each to its
// own recipient (so only the per-server limit applies).
func flood(t *testing.T, p *paneltest.Panel, server string, n int) {
	t.Helper()
	if _, err := p.Pool.Exec(context.Background(), `INSERT INTO mail.outbox (template, recipient_address, locale, data, next_attempt_at, cause_server_id, created_at)
		SELECT 'install_finished', 'flood' || g || '-' || $3::text || '@example.test', 'en', '{"server_name": "flood", "succeeded": true}', $1, $2, $1
		FROM generate_series(1, $4::int) g`, p.Clock.Now(), server, strings.ToLower(server[len(server)-6:]), n); err != nil {
		t.Fatal(err)
	}
}

func enqueue(t *testing.T, p *paneltest.Panel, m mail.Message) int64 {
	t.Helper()
	var id int64
	if err := db.InTx(context.Background(), p.Pool, func(tx pgx.Tx) error {
		var err error
		id, err = p.App.Mail.Enqueue(context.Background(), tx, m)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func resetMail(t *testing.T, p *paneltest.Panel, u paneltest.User, token string) int64 {
	t.Helper()
	return enqueueAuth(t, p, mail.Message{Template: "password_reset", RecipientUserID: u.ID, RecipientAddress: u.Email}, token)
}

func state(t *testing.T, p *paneltest.Panel, id int64) (st string, attempts int, next time.Time, errType *string) {
	t.Helper()
	if err := p.Pool.QueryRow(context.Background(), `SELECT state, attempts, next_attempt_at, last_error_type FROM mail.outbox WHERE id = $1`, id).Scan(&st, &attempts, &next, &errType); err != nil {
		t.Fatal(err)
	}
	return
}

func payloads(t *testing.T, p *paneltest.Panel, id int64) int {
	t.Helper()
	var n int
	if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM mail.auth_payloads WHERE outbox_id = $1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// AC-21 (claim query): with 1 000 pending notification rows of one server,
// a foreign reset mail queued after them is claimed first by every lane
// (auth mails lead each lane, D41), the reserved lane takes only auth
// mails, and within the head of the notification lane the claims alternate
// between fairness keys (round-robin, injected clock).
// AC: SPEC-0008 AC-21
func TestClaimOrderIsFair(t *testing.T) {
	p, victim := setup(t)
	ctx := context.Background()
	flooder := ids.New(ids.Server)
	flood(t, p, flooder, 1000)
	p.Clock.Advance(time.Second)
	reset := resetMail(t, p, victim, "reset-token-1")
	d := p.App.MailDelivery

	first, err := d.Claim(ctx, false)
	if err != nil || first == nil || first.ID != reset || first.Token.Reveal() != "reset-token-1" {
		t.Fatalf("general lane: %+v %v", first, err)
	}
	other := p.CreateUser("bob", false)
	reset2 := resetMail(t, p, other, "reset-token-2")
	lane, err := d.Claim(ctx, true)
	if err != nil || lane == nil || lane.ID != reset2 {
		t.Fatalf("reserved lane: %+v %v", lane, err)
	}
	if c, err := d.Claim(ctx, true); err != nil || c != nil {
		t.Fatalf("reserved lane took a notification: %+v %v", c, err)
	}
	// Round-robin in the head: a second server's rows queued after the
	// flood's first ones alternate with it.
	if _, err := p.Pool.Exec(ctx, `DELETE FROM mail.outbox WHERE id > (SELECT min(id) + 9 FROM mail.outbox WHERE cause_server_id = $1) AND cause_server_id = $1`, flooder); err != nil {
		t.Fatal(err)
	}
	second := ids.New(ids.Server)
	flood(t, p, second, 10)
	var order []bool
	for range 6 {
		p.Clock.Advance(time.Millisecond)
		c, err := d.Claim(ctx, false)
		if err != nil || c == nil {
			t.Fatal(c, err)
		}
		var server string
		if err := p.Pool.QueryRow(ctx, `SELECT cause_server_id FROM mail.outbox WHERE id = $1`, c.ID).Scan(&server); err != nil {
			t.Fatal(err)
		}
		order = append(order, server == second)
	}
	for i := 1; i < len(order); i++ {
		if order[i] == order[i-1] {
			t.Fatalf("no alternation: %v", order)
		}
	}
}

// AC-21 (River, injected clock): one delivery job round sends the foreign
// reset mail within the round, 15 s of fake time after it was queued, while
// the flooding server is held at its 200 per hour; another server's mail is
// not held by it (no global key).
// AC: SPEC-0008 AC-21
func TestDeliveryJobIsFair(t *testing.T) {
	p, victim := setup(t)
	ctx := context.Background()
	s := smtpfake.Start(t, smtpfake.Options{})
	configure(t, p, s.Host(), s.Port(), mail.EncryptionNone)
	flooder, quiet := ids.New(ids.Server), ids.New(ids.Server)
	flood(t, p, flooder, 1000)
	flood(t, p, quiet, 1)
	queued := p.Clock.Now()
	reset := resetMail(t, p, victim, "reset-token-fair")
	p.Clock.Advance(mail.DeliverInterval)

	// The River worker itself (rivertest would add a module dependency).
	w := mail.NewDeliverWorker(p.App.MailDelivery)
	job := &river.Job[mail.DeliverArgs]{JobRow: &rivertype.JobRow{ID: 1, Kind: mail.DeliverArgs{}.Kind()}}
	if w.Timeout(job) <= 0 {
		t.Fatal("delivery round without a timeout")
	}
	if err := w.Work(ctx, job); err != nil {
		t.Fatal(err)
	}
	var sentAt time.Time
	if err := p.Pool.QueryRow(ctx, `SELECT sent_at FROM mail.outbox WHERE id = $1 AND state = 'sent'`, reset).Scan(&sentAt); err != nil {
		t.Fatal("reset mail not sent:", err)
	}
	if sentAt.Sub(queued) >= time.Minute {
		t.Fatal(sentAt.Sub(queued))
	}
	if payloads(t, p, reset) != 0 {
		t.Fatal("payload kept after send (D35)")
	}
	var flooded, quietSent int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE cause_server_id = $1), count(*) FILTER (WHERE cause_server_id = $2) FROM mail.outbox WHERE state = 'sent'`, flooder, quiet).Scan(&flooded, &quietSent); err != nil {
		t.Fatal(err)
	}
	if flooded != mail.KeyLimit || quietSent != 1 {
		t.Fatal(flooded, quietSent)
	}
	found := false
	for _, m := range s.Messages() {
		if m.To[0] == victim.Email {
			found = strings.Contains(m.Data, "password-reset/confirm#token=3D")
		}
	}
	if !found || len(s.Messages()) != mail.KeyLimit+2 {
		t.Fatal(found, len(s.Messages()))
	}
	if strings.Contains(p.Logs.String(), "reset-token-fair") {
		t.Fatal("token in logs")
	}
	// The next hour frees the flooding server again.
	p.Clock.Advance(time.Hour)
	if c, err := p.App.MailDelivery.Claim(ctx, false); err != nil || c == nil {
		t.Fatal(c, err)
	}
}

// D41: at most 20 notification mails per recipient and hour; excess rows
// wait for the window.
func TestRecipientLimit(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	for i := range mail.RecipientLimit + 5 {
		if _, err := p.Pool.Exec(ctx, `INSERT INTO mail.outbox (template, recipient_address, locale, data, next_attempt_at, cause_server_id, created_at)
			VALUES ('install_finished', $1, 'en', '{}', $2, $3, $2)`, strings.ToUpper(u.Email[:1])+u.Email[1:], p.Clock.Now(), ids.New(ids.Server)); err != nil {
			t.Fatal(err, i)
		}
	}
	d := p.App.MailDelivery
	for i := range mail.RecipientLimit {
		c, err := d.Claim(ctx, false)
		if err != nil || c == nil {
			t.Fatal(i, c, err)
		}
		if _, err := d.Settle(ctx, c, nil); err != nil {
			t.Fatal(err)
		}
	}
	if c, err := d.Claim(ctx, false); err != nil || c != nil {
		t.Fatalf("21st mail to one recipient claimed: %+v %v", c, err)
	}
	// Auth mails are not held by the notification limit.
	reset := resetMail(t, p, u, "tok")
	if c, err := d.Claim(ctx, false); err != nil || c == nil || c.ID != reset {
		t.Fatalf("%+v %v", c, err)
	}
	p.Clock.Advance(time.Hour + time.Second)
	if c, err := d.Claim(ctx, false); err != nil || c == nil || c.Template != "install_finished" {
		t.Fatalf("%+v %v", c, err)
	}
}

// AC-10, D12: a 4xx reply retries with backoff 1 min, 5 min, 30 min, 2 h,
// 6 h (injected clock), then the row fails; a 5xx reply fails at once.
// AC: SPEC-0008 AC-10
func TestRetryBackoff(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	s := smtpfake.Start(t, smtpfake.Options{Replies: map[string]string{"RCPT": "451 4.3.0 try later"}})
	configure(t, p, s.Host(), s.Port(), mail.EncryptionNone)
	// A notification row: an auth mail's payload would expire (60 min)
	// before the later backoff steps (D41 drops it, TestPayloadExpiry).
	id := enqueue(t, p, mail.Message{Template: "password_changed", RecipientUserID: u.ID, RecipientAddress: u.Email})
	d := p.App.MailDelivery
	for attempt := 1; attempt <= mail.MaxAttempts; attempt++ {
		if _, err := d.Deliver(ctx); err != nil {
			t.Fatal(err)
		}
		st, n, next, errType := state(t, p, id)
		if n != attempt || errType == nil || *errType != mail.ErrorTypeSendFailed {
			t.Fatal(attempt, st, n, errType)
		}
		if attempt == mail.MaxAttempts {
			if st != "failed" || payloads(t, p, id) != 0 {
				t.Fatal("exhausted row:", st)
			}
			break
		}
		if st != "pending" || !next.Equal(p.Clock.Now().Add(mail.Backoff[attempt-1]).Truncate(time.Microsecond)) {
			t.Fatal(attempt, st, next)
		}
		// Not due yet: nothing is sent.
		p.Clock.Advance(mail.Backoff[attempt-1] - time.Second)
		if _, err := d.Deliver(ctx); err != nil {
			t.Fatal(err)
		}
		if _, n2, _, _ := state(t, p, id); n2 != attempt {
			t.Fatal("retried early")
		}
		p.Clock.Advance(time.Second)
	}
	perm := smtpfake.Start(t, smtpfake.Options{Replies: map[string]string{"RCPT": "550 5.1.1 unknown user"}})
	configure(t, p, perm.Host(), perm.Port(), mail.EncryptionNone)
	id2 := resetMail(t, p, u, "perm-token")
	if _, err := d.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	if st, n, _, _ := state(t, p, id2); st != "failed" || n != 1 || payloads(t, p, id2) != 0 {
		t.Fatal(st, n)
	}
	if strings.Contains(p.Logs.String(), "perm-token") {
		t.Fatal("token in logs")
	}
}

// R1, D43 pattern: a settle only applies under the attempt's own lease; an
// expired lease is re-claimed and the late result is discarded.
func TestLeaseExpiry(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	id := resetMail(t, p, u, "lease-token")
	d := p.App.MailDelivery
	first, err := d.Claim(ctx, true)
	if err != nil || first == nil {
		t.Fatal(first, err)
	}
	if c, _ := d.Claim(ctx, true); c != nil {
		t.Fatal("leased row claimed twice")
	}
	p.Clock.Advance(mail.Lease + time.Second)
	second, err := d.Claim(ctx, true)
	if err != nil || second == nil || second.ID != id || second.Attempts != 2 {
		t.Fatal(second, err)
	}
	if out, err := d.Settle(ctx, first, nil); err != nil || out != mail.OutcomeStale {
		t.Fatal(out, err)
	}
	if out, err := d.Settle(ctx, second, nil); err != nil || out != mail.OutcomeSent {
		t.Fatal(out, err)
	}
	// A lease that expires after the last attempt fails in the sweep.
	id2 := resetMail(t, p, u, "lease-token-2")
	if _, err := p.Pool.Exec(ctx, `UPDATE mail.outbox SET attempts = $2 - 1 WHERE id = $1`, id2, mail.MaxAttempts); err != nil {
		t.Fatal(err)
	}
	if c, err := d.Claim(ctx, true); err != nil || c == nil {
		t.Fatal(c, err)
	}
	p.Clock.Advance(mail.Lease + time.Second)
	if c, err := d.Claim(ctx, true); err != nil || c != nil {
		t.Fatal("exhausted row re-claimed", c, err)
	}
	if err := d.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _, _, _ := state(t, p, id2); st != "failed" || payloads(t, p, id2) != 0 {
		t.Fatal(st)
	}
}

// D35, D41: an auth mail whose payload expired is dropped, never sent; the
// sweep deletes expired payloads of unsent mails; settled rows are pruned
// after 30 days.
func TestPayloadExpiryAndRetention(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	d := p.App.MailDelivery
	id := enqueueAuth(t, p, mail.Message{Template: "account_setup", RecipientUserID: u.ID, RecipientAddress: u.Email, ExpiresAt: p.Clock.Now().Add(time.Minute)}, "setup-token")
	p.Clock.Advance(2 * time.Minute)
	if c, err := d.Claim(ctx, true); err != nil || c != nil {
		t.Fatal("expired auth mail claimed", c, err)
	}
	if st, _, _, _ := state(t, p, id); st != "canceled" || payloads(t, p, id) != 0 {
		t.Fatal(st)
	}
	other := p.CreateUser("carol", false)
	id2 := enqueueAuth(t, p, mail.Message{Template: "password_reset", RecipientUserID: other.ID, RecipientAddress: other.Email, ExpiresAt: p.Clock.Now().Add(time.Minute)}, "reset-token")
	p.Clock.Advance(2 * time.Minute)
	if err := d.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _, _, _ := state(t, p, id2); st != "canceled" || payloads(t, p, id2) != 0 {
		t.Fatal(st)
	}
	p.Clock.Advance(mail.Retention + time.Hour)
	n, err := d.Prune(ctx, p.Clock.Now())
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

// D46 (3): without an SMTP host and sender a round sends nothing and the
// rows wait.
func TestDeliverNotConfigured(t *testing.T) {
	p, u := setup(t)
	id := resetMail(t, p, u, "tok")
	if n, err := p.App.MailDelivery.Deliver(context.Background()); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if st, n, _, _ := state(t, p, id); st != "pending" || n != 0 {
		t.Fatal(st, n)
	}
	if ok, err := p.App.MailDelivery.Configured(context.Background()); err != nil || ok {
		t.Fatal(ok, err)
	}
}

// D12, R1: the SMTP session never runs inside a transaction: while a send
// is stalled on the server, the claimed row is committed as sending and
// its row lock is free.
func TestNoTransactionDuringSend(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	accepted := make(chan struct{}, 1)
	s := smtpfake.Start(t, smtpfake.Options{Stall: true, OnAccept: func() { accepted <- struct{}{} }})
	configure(t, p, s.Host(), s.Port(), mail.EncryptionNone)
	id := resetMail(t, p, u, "tok")
	d := p.App.MailDelivery
	d.Transport.MessageTimeout = 2 * time.Second
	done := make(chan error, 1)
	go func() { _, err := d.Deliver(ctx); done <- err }()
	<-accepted
	// The row is committed as sending and no transaction holds its lock
	// (TASK-0069 re-check R1): NOWAIT would fail on a held lock.
	var st string
	if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state FROM mail.outbox WHERE id = $1 FOR UPDATE NOWAIT`, id).Scan(&st)
	}); err != nil || st != "sending" {
		t.Fatal(st, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// A stalled greeting is a session-level failure (D63): the row is
	// requeued without counting the attempt and delivery pauses.
	if st, n, _, _ := state(t, p, id); st != "pending" || n != 0 {
		t.Fatal(fmt.Sprint(st, n))
	}
	if status, err := d.Status(ctx); err != nil || status.Stage != mail.StageGreeting || status.Failures != 1 {
		t.Fatal(status, err)
	}
}

// D12: with River workers the periodic delivery job (unique while it runs)
// sends a queued mail without any test driving it.
func TestRiverDeliversQueuedMail(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{Workers: 2})
	u := p.CreateUser("alice", false)
	got := make(chan smtpfake.Message, 1)
	s := smtpfake.Start(t, smtpfake.Options{OnMessage: func(m smtpfake.Message) { got <- m }})
	configure(t, p, s.Host(), s.Port(), mail.EncryptionNone)
	resetMail(t, p, u, "river-token")
	select {
	case m := <-got:
		if m.To[0] != u.Email {
			t.Fatal(m.To)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("the delivery job sent nothing")
	}
}

// D63 (M2): an AUTH 535 is a session-level failure: no message fails, the
// rows stay pending with their attempts and payloads, delivery pauses with
// a backoff of 1 min doubling up to 1 h and records one mail_send_failed
// status; fixing the settings resumes it at once and the queue delivers.
func TestSessionFailurePausesDelivery(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	ca := smtpfake.NewCA(t)
	s := smtpfake.Start(t, smtpfake.Options{CA: ca, StartTLS: true, AuthMechanisms: []string{"PLAIN"}, Username: "relay", Password: "the new password"})
	configure(t, p, s.Host(), s.Port(), mail.EncryptionStartTLS)
	update := func(changes map[string]settings.Change) {
		t.Helper()
		if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, changes); err != nil {
			t.Fatal(err)
		}
	}
	update(map[string]settings.Change{"mail.username": {Value: "relay"}, "mail.password": {Value: "the old password"}})
	d := p.App.MailDelivery
	d.Transport.RootCAs = ca.Pool
	// An account_setup mail (7 days): the backoff walk below outlasts a
	// reset payload's 60 minutes.
	reset := enqueueAuth(t, p, mail.Message{Template: "account_setup", RecipientUserID: u.ID, RecipientAddress: u.Email}, "pause-token")
	note := enqueue(t, p, mail.Message{Template: "password_changed", RecipientUserID: u.ID, RecipientAddress: u.Email})

	if n, err := d.Deliver(ctx); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	for _, id := range []int64{reset, note} {
		if st, n, _, errType := state(t, p, id); st != "pending" || n != 0 || errType != nil {
			t.Fatal(id, st, n, errType)
		}
	}
	if payloads(t, p, reset) != 1 {
		t.Fatal("payload dropped by a session failure")
	}
	st, err := d.Status(ctx)
	if err != nil || st.Failures != 1 || st.ErrorType != mail.ErrorTypeSendFailed || st.Stage != mail.StageAuth || st.Code != 535 ||
		st.PausedUntil == nil || !st.PausedUntil.Equal(p.Clock.Now().Add(time.Minute).Truncate(time.Microsecond)) {
		t.Fatalf("%+v %v", st, err)
	}
	logs := p.Logs.String()
	if !strings.Contains(logs, "Mail delivery paused") || strings.Contains(logs, "the old password") || strings.Contains(logs, "pause-token") {
		t.Fatal(logs)
	}
	// Paused: no connection until the backoff ends.
	conns := s.Connections()
	if n, err := d.Deliver(ctx); err != nil || n != 0 || s.Connections() != conns {
		t.Fatal("paused delivery connected", n, err)
	}
	// The backoff doubles per failure and stops at 1 h.
	for want := 2 * time.Minute; ; want *= 2 {
		p.Clock.Set(*st.PausedUntil)
		if _, err := d.Deliver(ctx); err != nil {
			t.Fatal(err)
		}
		if st, err = d.Status(ctx); err != nil {
			t.Fatal(err)
		}
		if want > time.Hour {
			want = time.Hour
		}
		if got := st.PausedUntil.Sub(p.Clock.Now().Truncate(time.Microsecond)); got != want {
			t.Fatal(st.Failures, got, want)
		}
		if want == time.Hour {
			break
		}
	}
	// A settings change resumes at once; the queue delivers.
	update(map[string]settings.Change{"mail.password": {Value: "the new password"}})
	if n, err := d.Deliver(ctx); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if st, err := d.Status(ctx); err != nil || st.Failures != 0 || st.ErrorType != "" || st.PausedUntil != nil {
		t.Fatalf("%+v %v", st, err)
	}
	if len(s.Messages()) != 2 || payloads(t, p, reset) != 0 {
		t.Fatal(len(s.Messages()))
	}
}

// D63 (M3): at most 10 000 pending notifications per instance and 500 per
// fairness key: further enqueues are dropped and counted (outside the
// caller's transaction, flushed by the delivery jobs), auth mails never;
// the claim reads the lane through outbox_claim, never with a table scan.
func TestOutboxBoundAndClaimPlan(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	for range mail.MaxPendingNotifications / mail.MaxPendingPerKey {
		flood(t, p, ids.New(ids.Server), mail.MaxPendingPerKey)
	}
	late := mail.Message{Template: "install_finished", RecipientAddress: "late@example.test", CauseServerID: ids.New(ids.Server)}
	if id := enqueue(t, p, late); id != 0 {
		t.Fatal("enqueued beyond the instance bound:", id)
	}
	enqueue(t, p, late)
	if got := p.App.Mail.Dropped()[mail.FairKey(late)]; got != 2 {
		t.Fatal("unflushed drops:", got)
	}
	var inTable int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM mail.dropped`).Scan(&inTable); err != nil || inTable != 0 {
		t.Fatal("drop counted in the business transaction:", inTable, err)
	}
	if err := p.App.MailDelivery.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	var dropped int64
	if err := p.Pool.QueryRow(ctx, `SELECT dropped FROM mail.dropped WHERE fair_key = $1`, mail.FairKey(late)).Scan(&dropped); err != nil || dropped != 2 {
		t.Fatal(dropped, err)
	}
	if len(p.App.Mail.Dropped()) != 0 {
		t.Fatal("drops kept after the flush")
	}
	var pending int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM mail.outbox WHERE state = 'pending'`).Scan(&pending); err != nil || pending != mail.MaxPendingNotifications {
		t.Fatal(pending, err)
	}
	if id := resetMail(t, p, u, "bound-token"); id == 0 {
		t.Fatal("auth mail dropped")
	}
	if _, err := p.Pool.Exec(ctx, `ANALYZE mail.outbox`); err != nil {
		t.Fatal(err)
	}
	for _, lane := range []string{mail.LaneAuth, mail.LaneNotify} {
		rows, err := p.Pool.Query(ctx, "EXPLAIN "+store.ClaimCandidateSQL, lane, p.Clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, line)
		}
		rows.Close()
		text := strings.Join(plan, "\n")
		t.Logf("%s plan:\n%s", lane, text)
		if !strings.Contains(text, "outbox_claim") || strings.Contains(text, "Seq Scan on outbox") {
			t.Fatalf("%s plan:\n%s", lane, text)
		}
	}
}

// D41 (L1): the reserved lane keeps looking for auth mails while the
// general lanes are held by a slow server, so a reset queued mid-round is
// sent without waiting for them.
func TestReservedLaneServesMidRound(t *testing.T) {
	p, victim := setup(t)
	ctx := context.Background()
	release := make(chan struct{})
	accepted := make(chan struct{}, 16)
	got := make(chan smtpfake.Message, 16)
	s := smtpfake.Start(t, smtpfake.Options{
		OnAccept:  func() { accepted <- struct{}{} },
		OnMessage: func(m smtpfake.Message) { got <- m },
		Gate: func(n int) {
			if n <= mail.Connections-1 {
				<-release
			}
		},
	})
	configure(t, p, s.Host(), s.Port(), mail.EncryptionNone)
	for range mail.Connections - 1 {
		flood(t, p, ids.New(ids.Server), 1)
	}
	d := p.App.MailDelivery
	d.AuthPoll = 20 * time.Millisecond
	done := make(chan error, 1)
	go func() { _, err := d.Deliver(ctx); done <- err }()
	for range mail.Connections - 1 {
		<-accepted
	}
	resetMail(t, p, victim, "mid-round-token")
	select {
	case m := <-got:
		if m.To[0] != victim.Email {
			t.Fatal("first delivered:", m.To)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("reset not sent while the general lanes were held")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(s.Messages()) != mail.Connections {
		t.Fatal(len(s.Messages()))
	}
}

// D63 (R1): one fairness key holds at most 500 pending notifications, so a
// flooding tenant cannot fill the instance bound and silence another
// tenant's notifications.
func TestPerKeyBoundKeepsOtherTenants(t *testing.T) {
	p, _ := setup(t)
	ctx := context.Background()
	flooder, other := ids.New(ids.Server), ids.New(ids.Server)
	flood(t, p, flooder, mail.MaxPendingPerKey)
	mine := mail.Message{Template: "install_finished", RecipientAddress: "a@example.test", CauseServerID: flooder}
	for range 3 {
		if id := enqueue(t, p, mine); id != 0 {
			t.Fatal("flooding key enqueued beyond its bound:", id)
		}
	}
	if id := enqueue(t, p, mail.Message{Template: "install_finished", RecipientAddress: "b@example.test", CauseServerID: other}); id == 0 {
		t.Fatal("another tenant's notification was dropped")
	}
	if err := p.App.Mail.FlushDrops(ctx, p.Pool); err != nil {
		t.Fatal(err)
	}
	var dropped int64
	if err := p.Pool.QueryRow(ctx, `SELECT dropped FROM mail.dropped WHERE fair_key = $1`, mail.FairKey(mine)).Scan(&dropped); err != nil || dropped != 3 {
		t.Fatal(dropped, err)
	}
	// Sent rows free the key again.
	if _, err := p.Pool.Exec(ctx, `UPDATE mail.outbox SET state = 'canceled' WHERE id IN (SELECT id FROM mail.outbox WHERE cause_server_id = $1 LIMIT 1)`, flooder); err != nil {
		t.Fatal(err)
	}
	if id := enqueue(t, p, mine); id == 0 {
		t.Fatal("key still blocked below its bound")
	}
}

// R3: the generated lane column (00068) and AuthTemplates agree for every
// template.
func TestLaneColumnMatchesAuthTemplates(t *testing.T) {
	p, _ := setup(t)
	ctx := context.Background()
	for _, tmpl := range mail.Templates {
		var lane string
		if err := p.Pool.QueryRow(ctx, `INSERT INTO mail.outbox (template, recipient_address, locale, data, next_attempt_at, created_at)
			VALUES ($1, 'lane@example.test', 'en', '{}', now(), now()) RETURNING lane`, tmpl).Scan(&lane); err != nil {
			t.Fatal(tmpl, err)
		}
		want := mail.LaneNotify
		if _, auth := mail.AuthTemplates[tmpl]; auth {
			want = mail.LaneAuth
		}
		if lane != want {
			t.Errorf("%s: lane %s, want %s", tmpl, lane, want)
		}
	}
}
