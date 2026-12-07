package webhooks_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/webhooks"
	"github.com/halvo/halvo/internal/shared/ids"
)

// TASK-0191 AC-02 (D67).

// AC: SPEC-0008 AC-11
// TASK-0191 AC-04 (D67).
// AC: SPEC-0008 AC-11
func TestRedeliveryAtomicAndIdempotent(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	w.runDue()
	original := w.deliveries(c.ID)[0]
	path := adminPath(c.ID) + "/deliveries/" + original.ID + "/redeliver"
	request := paneltest.Request{Method: http.MethodPost, Path: path, Cookie: w.rootC,
		Headers: map[string]string{"Idempotency-Key": "call-1"}}
	var results [2]paneltest.Response
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i] = w.p.Do(request) })
	}
	wg.Wait()
	for _, res := range results {
		if res.Status != http.StatusCreated {
			t.Fatalf("redeliver %d: %s", res.Status, res.Body)
		}
	}
	if !bytes.Equal(results[0].Body, results[1].Body) {
		t.Fatalf("replay changed response: %s / %s", results[0].Body, results[1].Body)
	}
	var copy webhooks.Delivery
	results[0].JSON(t, &copy)
	if copy.ID == original.ID || copy.Payload != string(original.Payload) || copy.State != "pending" || copy.Attempts != 0 {
		t.Fatalf("bad copy: %+v", copy)
	}
	if got := w.deliveries(c.ID); len(got) != 2 || got[0].State != "sent" || got[0].Attempts != 1 {
		t.Fatalf("original changed: %+v", got)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminWebhookRedeliver,
		activitytest.HasSubject("webhook", c.ID), activitytest.Actor(genactivity.UserActor, w.root.ID),
		activitytest.Prop("delivery_id", original.ID), activitytest.Prop("redelivery_id", copy.ID))
	// Delivery completion and a service reconstruction do not change the
	// saved response; a new call gets a new delivery and event.
	w.runDue()
	replay := w.p.Do(request)
	if !bytes.Equal(replay.Body, results[0].Body) {
		t.Fatalf("completed delivery changed replay: %s", replay.Body)
	}
	svc := w.redeliveryService()
	key := "call-1"
	out, err := svc.Redeliver(context.Background(), paneltest.Subject(w.root), webhooks.Scope{}, c.ID, original.ID, &key, webhooks.Meta{})
	if err != nil || out.ID != copy.ID || out.State != "pending" {
		t.Fatalf("restart replay: %+v / %v", out, err)
	}
	request.Headers["Idempotency-Key"] = "call-2"
	if res := w.p.Do(request); res.Status != http.StatusCreated || bytes.Equal(res.Body, replay.Body) {
		t.Fatalf("new call: %d %s", res.Status, res.Body)
	}
	request.Path = adminPath(c.ID) + "/deliveries/" + copy.ID + "/redeliver"
	if res := w.p.Do(request); res.Status != http.StatusUnprocessableEntity || !bytes.Contains(res.Body, []byte("idempotency_key_reused")) {
		t.Fatalf("reused key: %d %s", res.Status, res.Body)
	}
	// Redelivery records do not trigger webhook fan-out or synchronous HTTP.
	if len(w.recv.requests()) != 2 {
		t.Fatal("redelivery event sent an HTTP request inside its transaction")
	}
	activitytest.AssertRecorded(t, w.p.Pool, genactivity.AdminWebhookRedeliver)
}

type refusingRecorder struct{}

func (w *world) redeliveryService() *webhooks.Service {
	s := w.p.App.Webhooks
	return &webhooks.Service{Pool: s.Pool, Clock: s.Clock, Master: s.Master, Authz: s.Authz, TxGrants: s.TxGrants,
		Recorder: s.Recorder, Settings: s.Settings, Deliverer: s.Deliverer, Logger: s.Logger}
}

func (refusingRecorder) Record(context.Context, pgx.Tx, genactivity.Event, ...genactivity.RecordOption) error {
	return errors.New("audit unavailable")
}

// TASK-0191 AC-02 (D67).

// AC: SPEC-0008 AC-11
// TASK-0191 AC-04 (D67).
// AC: SPEC-0008 AC-11
func TestRedeliveryAuditFailureRollsBack(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	source := w.deliveries(c.ID)[0].ID
	svc := w.redeliveryService()
	svc.Recorder = refusingRecorder{}
	key := "rolled-back"
	_, err := svc.Redeliver(context.Background(), paneltest.Subject(w.root), webhooks.Scope{}, c.ID, source, &key, webhooks.Meta{})
	if err == nil || len(w.deliveries(c.ID)) != 1 || w.count(`SELECT count(*) FROM webhooks.redelivery_calls`) != 0 {
		t.Fatalf("audit error left delivery/call: %v", err)
	}
}

// TASK-0191 AC-04 (D67).

// AC: SPEC-0008 AC-11
func TestRedeliveryInvalidCallKey(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	source := w.deliveries(c.ID)[0].ID
	for _, key := range []string{strings.Repeat("a", 129), "non-ascii-ä"} {
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Cookie: w.rootC,
			Path: adminPath(c.ID) + "/deliveries/" + source + "/redeliver", Headers: map[string]string{"Idempotency-Key": key}})
		if res.Status != http.StatusUnprocessableEntity || !bytes.Contains(res.Body, []byte("/Idempotency-Key")) {
			t.Fatalf("invalid key: %d %s", res.Status, res.Body)
		}
	}
	if len(w.deliveries(c.ID)) != 1 || w.count(`SELECT count(*) FROM webhooks.redelivery_calls`) != 0 {
		t.Fatal("invalid key wrote a delivery or call")
	}
}

// TASK-0191 AC-02 (D67).

// AC: SPEC-0008 AC-11
// TASK-0191 AC-04 (D67).
// AC: SPEC-0008 AC-11
func TestRedeliveryScopeAndAuthorization(t *testing.T) {
	w := newWorld(t)
	c, _ := w.create(w.ownerC, w.serverPath(""), hook("https://hooks.example.com/hook", "server:backup.complete"), http.StatusCreated)
	g := w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	source := w.deliveries(c.ID)[0].ID
	path := w.serverPath(c.ID) + "/deliveries/" + source + "/redeliver"
	for _, tc := range []struct {
		name, path, cookie string
		status             int
	}{
		{"anonymous", path, "", http.StatusUnauthorized},
		{"non-admin global", adminPath(g.ID) + "/deliveries/" + w.deliveries(g.ID)[0].ID + "/redeliver", w.ownerC, http.StatusForbidden},
		{"cross-webhook", adminPath(g.ID) + "/deliveries/" + source + "/redeliver", w.rootC, http.StatusNotFound},
		{"cross-scope", adminPath(c.ID) + "/deliveries/" + source + "/redeliver", w.rootC, http.StatusNotFound},
		{"missing delivery", w.serverPath(c.ID) + "/deliveries/" + ids.New(ids.WebhookDelivery) + "/redeliver", w.ownerC, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := w.count(`SELECT count(*) FROM webhooks.deliveries`)
			res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: tc.path, Cookie: tc.cookie})
			if res.Status != tc.status || w.count(`SELECT count(*) FROM webhooks.deliveries`) != before {
				t.Fatalf("%d %s, want %d and no writes", res.Status, res.Body, tc.status)
			}
		})
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: w.ownerC})
	if res.Status != http.StatusCreated {
		t.Fatalf("owner: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerWebhookRedeliver, activitytest.Server(w.srv), activitytest.HasSubject("webhook", c.ID))
	w.exec(`UPDATE webhooks.webhooks SET active = false WHERE id = $1`, c.ID)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: w.ownerC})
	if res.Status != http.StatusConflict {
		t.Fatalf("inactive: %d %s", res.Status, res.Body)
	}
	// A rejected call leaves neither a call record nor a delivery.
	if n := w.count(`SELECT count(*) FROM webhooks.redelivery_calls`); n != 0 {
		t.Fatalf("rejected calls wrote %d records", n)
	}
}

// TASK-0191 AC-02 (D67).

// AC: SPEC-0008 AC-11
// TASK-0191 AC-04 (D67).
// AC: SPEC-0008 AC-11
func TestRedeliveryCallsRetention(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	id := w.deliveries(c.ID)[0].ID
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: adminPath(c.ID) + "/deliveries/" + id + "/redeliver",
		Cookie: w.rootC, Headers: map[string]string{"Idempotency-Key": "retained"}})
	if res.Status != http.StatusCreated {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	if _, err := webhooks.PruneDeliveries(context.Background(), w.p.Pool, w.p.Clock.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM webhooks.redelivery_calls`); n != 1 {
		t.Fatalf("call pruned early: %d", n)
	}
	if _, err := webhooks.PruneDeliveries(context.Background(), w.p.Pool, w.p.Clock.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM webhooks.redelivery_calls`); n != 0 {
		t.Fatalf("calls leaked: %d", n)
	}
}
