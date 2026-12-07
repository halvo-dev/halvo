package webhooks_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/webhooks"
	"github.com/halvo/halvo/internal/shared/ids"
)

var signaturePattern = regexp.MustCompile(`^v1=([0-9a-f]{64}); kid=([1-9][0-9]{0,9})$`)

// verify checks the D59 wire contract of one received request against key
// version and the expected body.
func verify(t *testing.T, r received, c created, version int64, event string, now time.Time) {
	t.Helper()
	if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Halvo-Event") != event || !ids.Valid(ids.WebhookDelivery, r.Header.Get("X-Halvo-Delivery")) {
		t.Fatalf("headers %v", r.Header)
	}
	ts := r.Header.Get("X-Halvo-Timestamp")
	if ts != strconv.FormatInt(now.Unix(), 10) {
		t.Fatalf("timestamp %s, want %d", ts, now.Unix())
	}
	m := signaturePattern.FindStringSubmatch(r.Header.Get("X-Halvo-Signature"))
	if m == nil || m[2] != strconv.FormatInt(version, 10) {
		t.Fatalf("signature %q", r.Header.Get("X-Halvo-Signature"))
	}
	if want := webhooks.Sign(c.key(t), version, ts, r.Body); r.Header.Get("X-Halvo-Signature") != want {
		t.Fatalf("signature does not verify with secret version %d", version)
	}
}

// AC-11, AC-22 (D22-D25, D33, D50, D59): a recorded event reaches a global
// webhook through safehttp: signed per attempt, custom headers sent, the
// endpoint's query kept, the body exactly the stored payload and the log.
// AC: SPEC-0008 AC-11
// AC: SPEC-0008 AC-22
func TestDeliverySignedAndLogged(t *testing.T) {
	w := newWorld(t)
	w.setting("webhooks.allow_private_network", true)
	body := hook(w.recv.url("/hook?token=s3cr3t"), "server:backup.complete")
	body["headers"] = []map[string]string{{"name": "X-Api-Key", "value": "k-123"}, {"name": "Authorization", "value": "Bearer abc"}}
	c, _ := w.create(w.rootC, "/api/application/webhooks", body, http.StatusCreated)
	other, _ := w.create(w.rootC, "/api/application/webhooks", hook(w.recv.url("/other"), "server:backup.start"), http.StatusCreated)
	w.record(w.backupComplete())
	if n := len(w.deliveries(other.ID)); n != 0 {
		t.Fatalf("unsubscribed webhook got %d deliveries", n)
	}
	ds := w.deliveries(c.ID)
	if len(ds) != 1 || ds[0].State != "pending" || ds[0].Attempts != 0 || ds[0].EndpointShown == nil || *ds[0].EndpointShown != c.EndpointDisplay {
		t.Fatalf("%+v", ds)
	}
	if n := w.runDue(); n != 1 {
		t.Fatalf("%d attempts", n)
	}
	got := w.recv.requests()
	if len(got) != 1 {
		t.Fatalf("%d requests", len(got))
	}
	r := got[0]
	verify(t, r, c, 1, "server:backup.complete", w.p.Clock.Now())
	if r.Path != "/hook?token=s3cr3t" || r.Header.Get("X-Api-Key") != "k-123" || r.Header.Get("Authorization") != "Bearer abc" || r.Header.Get("X-Halvo-Delivery") != ds[0].ID {
		t.Fatalf("%s %v", r.Path, r.Header)
	}
	ds = w.deliveries(c.ID)
	if ds[0].State != "sent" || *ds[0].Status != 204 || ds[0].Attempts != 1 || *ds[0].Version != 1 || !bytes.Equal(ds[0].Payload, r.Body) {
		t.Fatalf("%+v", ds[0])
	}
	if !strings.Contains(string(r.Body), `"server":{"id":"`+w.srv+`","name":`) || !strings.Contains(string(r.Body), `"properties":{"bytes":4096,"incomplete":false}`) {
		t.Fatalf("%s", r.Body)
	}
	// The log returns the body as sent, no header value or endpoint.
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: adminPath(c.ID) + "/deliveries", Cookie: w.rootC})
	var log struct {
		Data []struct {
			ID, Event, State, Payload string
			StatusCode                *int       `json:"status_code"`
			Attempts                  int        `json:"attempts"`
			SecretVersion             *int       `json:"secret_version"`
			LastAttemptAt             *time.Time `json:"last_attempt_at"`
		} `json:"data"`
	}
	res.JSON(t, &log)
	if len(log.Data) != 1 || log.Data[0].Payload != string(r.Body) || log.Data[0].State != "sent" || *log.Data[0].SecretVersion != 1 || log.Data[0].LastAttemptAt == nil {
		t.Fatalf("%s", res.Body)
	}
	if leak := contains(res.Body, "k-123", "Bearer abc", "s3cr3t"); leak != "" {
		t.Fatalf("log contains %s", leak)
	}
	// Nothing is sent twice.
	if n := w.runDue(); n != 0 {
		t.Fatalf("%d", n)
	}
}

// AC-22 (D50): every attempt signs with the current secret version; a
// rotation between a 429 and its retry makes the retry use the new key.
// AC: SPEC-0008 AC-22
func TestRetrySignsWithRotatedSecret(t *testing.T) {
	w := newWorld(t)
	w.recv.respond = func(n int, rw http.ResponseWriter) {
		if n == 0 {
			rw.Header().Set("Retry-After", "30")
			rw.WriteHeader(http.StatusTooManyRequests)
			return
		}
		rw.WriteHeader(http.StatusOK)
	}
	c := w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	w.runDue()
	ds := w.deliveries(c.ID)
	if ds[0].State != "pending" || *ds[0].Status != 429 || ds[0].Attempts != 1 {
		t.Fatalf("%+v", ds[0])
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: adminPath(c.ID) + "/rotate-secret", Cookie: w.rootC})
	var rot created
	res.JSON(t, &rot)
	if n := w.runDue(); n != 0 {
		t.Fatal("retried before Retry-After")
	}
	w.p.Clock.Advance(31 * time.Second)
	w.runDue()
	got := w.recv.requests()
	if len(got) != 2 {
		t.Fatalf("%d requests", len(got))
	}
	verify(t, got[0], c, 1, "server:backup.complete", w.p.Clock.Now().Add(-31*time.Second))
	verify(t, got[1], rot, 2, "server:backup.complete", w.p.Clock.Now())
	if !bytes.Equal(got[0].Body, got[1].Body) || got[0].Header.Get("X-Halvo-Delivery") != got[1].Header.Get("X-Halvo-Delivery") {
		t.Fatal("a retry changed the delivery")
	}
	if ds := w.deliveries(c.ID); ds[0].State != "sent" || *ds[0].Version != 2 || ds[0].Attempts != 2 {
		t.Fatalf("%+v", ds[0])
	}
}

// D67: 5xx and connection errors retry for up to 24 h. 429 keeps its
// five-attempt rule; other statuses and redirects stay final.
// AC: SPEC-0008 AC-11
// TASK-0191 AC-01 (D67).
// AC: SPEC-0008 AC-11
func TestRetryRules(t *testing.T) {
	w := newWorld(t)
	status := http.StatusInternalServerError
	w.recv.respond = func(_ int, rw http.ResponseWriter) {
		switch status {
		case http.StatusFound:
			rw.Header().Set("Location", w.recv.url("/redirected"))
		case http.StatusTooManyRequests:
			rw.Header().Set("Retry-After", "5")
		}
		rw.WriteHeader(status)
	}
	c := w.globalHook("server:backup.complete")
	run := func(steps int, advance time.Duration) deliveryRow {
		for range steps {
			w.runDue()
			w.p.Clock.Advance(advance)
		}
		ds := w.deliveries(c.ID)
		return ds[len(ds)-1]
	}
	// D67: a receiver outage stays retryable beyond the old five-attempt cap.
	w.record(w.backupComplete())
	if d := run(6, time.Hour); d.State != "pending" || *d.Status != 500 || d.Attempts != 6 {
		t.Fatalf("500: %+v", d)
	}
	w.p.Clock.Advance(24 * time.Hour)
	w.runDue()
	if d := w.deliveries(c.ID)[0]; d.State != "failed" || d.Attempts != 6 {
		t.Fatalf("500 after 24 h: %+v", d)
	}
	if n := len(w.recv.requests()); n != 6 {
		t.Fatalf("expired retry sent HTTP: %d requests", n)
	}
	// 302: final, not followed.
	status = http.StatusFound
	w.record(w.backupComplete())
	if d := run(3, time.Hour); d.State != "failed" || *d.Status != 302 || d.Attempts != 1 {
		t.Fatalf("302: %+v", d)
	}
	for _, r := range w.recv.requests() {
		if r.Path == "/redirected" {
			t.Fatal("redirect followed")
		}
	}
	// 429: five attempts in total.
	status = http.StatusTooManyRequests
	w.record(w.backupComplete())
	if d := run(8, 6*time.Second); d.State != "failed" || *d.Status != 429 || d.Attempts != 5 {
		t.Fatalf("429: %+v", d)
	}
	// 429 with Retry-After beyond one hour: final.
	w.recv.respond = func(_ int, rw http.ResponseWriter) {
		rw.Header().Set("Retry-After", "7200")
		rw.WriteHeader(http.StatusTooManyRequests)
	}
	w.record(w.backupComplete())
	if d := run(2, 3*time.Hour); d.State != "failed" || d.Attempts != 1 {
		t.Fatalf("429 > 1 h: %+v", d)
	}
	// Connection errors: exponential backoff, bounded by 24 hours.
	w.recv.srv.Close()
	w.record(w.backupComplete())
	w.runDue()
	d := w.deliveries(c.ID)[4]
	if d.State != "pending" || d.Attempts != 1 || d.ErrorType == nil || *d.ErrorType != webhooks.ErrorEndpointRefused {
		t.Fatalf("connection 1: %+v", d)
	}
	w.p.Clock.Advance(29 * time.Second)
	if w.runDue() != 0 {
		t.Fatal("retried before the backoff")
	}
	if d := run(6, time.Hour); d.State != "pending" || d.Attempts <= 3 || d.Status != nil {
		t.Fatalf("connection: %+v", d)
	}
	w.p.Clock.Advance(24 * time.Hour)
	w.runDue()
	if d := w.deliveries(c.ID)[4]; d.State != "failed" || d.Status != nil {
		t.Fatalf("connection after 24 h: %+v", d)
	}
}

// AC-11 (D23): 50 failed deliveries in a row deactivate the webhook with
// the reason shown; a success resets the count.
// AC: SPEC-0008 AC-11
func TestDeactivationAfterFailures(t *testing.T) {
	w := newWorld(t)
	failing := true
	w.recv.respond = func(_ int, rw http.ResponseWriter) {
		if failing {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		rw.WriteHeader(http.StatusOK)
	}
	c := w.globalHook("server:backup.complete")
	for range 49 {
		w.record(w.backupComplete())
	}
	w.drain()
	failing = false
	w.record(w.backupComplete())
	w.drain()
	failing = true
	if n := w.count(`SELECT consecutive_failures FROM webhooks.webhooks WHERE id = $1`, c.ID); n != 0 {
		t.Fatalf("success kept %d failures", n)
	}
	for range 52 {
		w.record(w.backupComplete())
	}
	w.drain()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: adminPath(c.ID), Cookie: w.rootC})
	var view created
	res.JSON(t, &view)
	if view.Active || view.Deactivated == nil || *view.Deactivated != "consecutive_failures" {
		t.Fatalf("%s", res.Body)
	}
	if n := w.count(`SELECT count(*) FROM webhooks.deliveries WHERE webhook_id = $1 AND state = 'canceled'`, c.ID); n != 2 {
		t.Fatalf("%d deliveries canceled after deactivation", n)
	}
	// Reactivation clears reason and count.
	res = w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: adminPath(c.ID), Cookie: w.rootC, Body: map[string]any{"active": true}})
	res.JSON(t, &view)
	if !view.Active || view.Deactivated != nil || w.count(`SELECT consecutive_failures FROM webhooks.webhooks WHERE id = $1`, c.ID) != 0 {
		t.Fatalf("%s", res.Body)
	}
}

// AC-11, T-B12 (D22, D33): server webhooks are never private, even through
// a host name; a global webhook's private exception is the exact resolved
// address, so a different answer at dial time (DNS rebinding) is refused.
// AC: SPEC-0008 AC-11
func TestServerWebhookNeverPrivate(t *testing.T) {
	w := newWorld(t)
	w.setting("webhooks.allow_private_network", true)
	port := w.recv.srv.Listener.Addr().(interface{ AddrPort() netip.AddrPort }).AddrPort().Port()
	c, _ := w.create(w.ownerC, w.serverPath(""), hook("https://localhost:"+strconv.Itoa(int(port))+"/x", "server:backup.complete"), http.StatusCreated)
	w.record(w.backupComplete())
	w.runDue()
	if d := w.deliveries(c.ID)[0]; d.State != "failed" || d.ErrorType == nil || *d.ErrorType != webhooks.ErrorEndpointRefused {
		t.Fatalf("%+v", d)
	}
	// Rebinding: the exception is built from 10.9.9.9, the dial resolves
	// localhost to loopback.
	g, _ := w.create(w.rootC, "/api/application/webhooks", hook("http://localhost:"+strconv.Itoa(int(port))+"/x", "server:backup.complete"), http.StatusCreated)
	w.p.App.WebhookDeliverer.Resolver = fixedResolver{netip.MustParseAddr("10.9.9.9")}
	defer func() { w.p.App.WebhookDeliverer.Resolver = nil }()
	w.record(w.backupComplete())
	w.runDue()
	if d := w.deliveries(g.ID)[0]; d.State != "failed" || *d.ErrorType != webhooks.ErrorEndpointRefused {
		t.Fatalf("%+v", d)
	}
	if n := len(w.recv.requests()); n != 0 {
		t.Fatalf("%d requests reached the loopback receiver", n)
	}
	// Turning the setting off stops a stored http endpoint at once.
	w.p.App.WebhookDeliverer.Resolver = nil
	w.setting("webhooks.allow_private_network", false)
	w.record(w.backupComplete())
	w.runDue()
	if ds := w.deliveries(g.ID); ds[1].State != "failed" || len(w.recv.requests()) != 0 {
		t.Fatalf("%+v", ds[1])
	}
}

type fixedResolver struct{ addr netip.Addr }

func (r fixedResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.addr}, nil
}

// AC-11 (D24): the template renders in a single pass at event time: a
// property value that looks like a placeholder stays literal.
// AC: SPEC-0008 AC-11
func TestTemplateDeliverySinglePass(t *testing.T) {
	w := newWorld(t)
	w.setting("webhooks.allow_private_network", true)
	b := hook(w.recv.url("/t"), "server:settings.rename")
	b["payload_template"] = `{"text":"{{properties.new_name}} on {{server.name}}","raw":"{{properties.old_name}}"}`
	b["type"] = "discord"
	c, _ := w.create(w.rootC, "/api/application/webhooks", b, http.StatusCreated)
	if c.PayloadTemplate == nil {
		t.Fatal("template not returned")
	}
	props, _ := genactivity.ServerSettingsRenameProperties{OldName: "{{event}}", NewName: "{{server.name}}\"\n"}.Build()
	w.record(genactivity.Event{Name: genactivity.ServerSettingsRename, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.owner.ID}, ServerID: w.srv, Properties: props})
	w.runDue()
	got := w.recv.requests()
	var name string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT name FROM servers.servers WHERE id = $1`, w.srv).Scan(&name); err != nil {
		t.Fatal(err)
	}
	want := `{"text":"{{server.name}}\"\n on ` + name + `","raw":"{{event}}"}`
	if len(got) != 1 || string(got[0].Body) != want {
		t.Fatalf("%d %s, want %s", len(got), got[0].Body, want)
	}
}

// AC-22 (D26, D49, D59): the test send is synchronous, signed with the
// current version, uses halvo:webhook.test and a fresh whd_ ID, is limited
// to five per minute and stores neither a delivery nor an event.
// AC: SPEC-0008 AC-22
func TestTestSend(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:backup.complete")
	events := w.count(`SELECT count(*) FROM activity.events`)
	for i := range 5 {
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: adminPath(c.ID) + "/test", Cookie: w.rootC})
		var out struct {
			StatusCode    *int    `json:"status_code"`
			DurationMS    int     `json:"duration_ms"`
			ErrorType     *string `json:"error_type"`
			SecretVersion int     `json:"secret_version"`
		}
		res.JSON(t, &out)
		if res.Status != http.StatusOK || out.StatusCode == nil || *out.StatusCode != 204 || out.ErrorType != nil || out.SecretVersion != 1 {
			t.Fatalf("%d: %s", i, res.Body)
		}
	}
	got := w.recv.requests()
	verify(t, got[0], c, 1, "halvo:webhook.test", w.p.Clock.Now())
	if got[0].Header.Get("X-Halvo-Delivery") == got[1].Header.Get("X-Halvo-Delivery") {
		t.Fatal("test sends share a delivery ID")
	}
	if !strings.Contains(string(got[0].Body), `"event":"halvo:webhook.test"`) || !strings.Contains(string(got[0].Body), `"webhook_id":"`+c.ID+`"`) {
		t.Fatalf("%s", got[0].Body)
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: adminPath(c.ID) + "/test", Cookie: w.rootC}); res.Status != http.StatusTooManyRequests || res.Code() != "rate_limited" {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	if n := w.count(`SELECT count(*) FROM webhooks.deliveries`); n != 0 {
		t.Fatalf("%d deliveries stored", n)
	}
	if n := w.count(`SELECT count(*) FROM activity.events`); n != events {
		t.Fatal("the test send recorded an event")
	}
	// D49: the test event is never recordable (so never delivered by fan-out).
	err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
		return w.p.App.Recorder.Record(context.Background(), tx, genactivity.Event{Name: genactivity.HalvoWebhookTest,
			Actor: genactivity.Actor{Kind: genactivity.SystemActor}, Subjects: []genactivity.Subject{{Type: "webhook", ID: c.ID}},
			Properties: map[string]any{"webhook_id": c.ID}})
	})
	if !errors.Is(err, activity.ErrInvalidEvent) {
		t.Fatalf("halvo:webhook.test recorded: %v", err)
	}
	// A refused endpoint answers 200 with the error class and no status.
	s, _ := w.create(w.ownerC, w.serverPath(""), hook("https://localhost:1/x", "server:backup.complete"), http.StatusCreated)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: w.serverPath(s.ID) + "/test", Cookie: w.ownerC})
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"error_type":"urn:halvo:problem:webhook_endpoint_refused"`) || !strings.Contains(string(res.Body), `"status_code":null`) {
		t.Fatalf("%s", res.Body)
	}
}

// AC-02, D8, D23: deliveries older than webhooks.retention_days are pruned,
// in-flight ones are left to their job.
// AC: SPEC-0008 AC-02
func TestRetention(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	w.record(w.backupComplete())
	ds := w.deliveries(c.ID)
	w.exec(`UPDATE webhooks.deliveries SET state = 'sending', lease_id = gen_random_uuid(), lease_expires_at = now() WHERE id = $1`, ds[0].ID)
	n, err := webhooks.PruneDeliveries(context.Background(), w.p.Pool, w.p.Clock.Now().Add(time.Second))
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if left := w.deliveries(c.ID); len(left) != 1 || left[0].ID != ds[0].ID {
		t.Fatalf("%+v", left)
	}
}
