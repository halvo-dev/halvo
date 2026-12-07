package webhooks_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/webhooks"
)

// F1 (D52): two concurrent global deletes, each recording
// admin:webhook.delete whose fan-out reaches the other webhook, never
// deadlock: the second waits for the first at the global lock.
func TestConcurrentGlobalDeletes(t *testing.T) {
	w := newWorld(t)
	w1 := w.globalHook("admin:webhook.delete")
	w2 := w.globalHook("admin:webhook.delete")
	svc := w.p.App.Webhooks
	defer svc.Hooks.Set(nil)
	reached, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	svc.Hooks.Set(func(_ context.Context, p string) {
		if p == webhooks.PointDeleted && once.CompareAndSwap(false, true) {
			close(reached)
			<-release
		}
	})
	del := func(id string) chan int {
		done := make(chan int, 1)
		go func() {
			done <- w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: adminPath(id), Cookie: w.rootC}).Status
		}()
		return done
	}
	first := del(w1.ID)
	paneltest.Wait(t, reached)
	second := del(w2.ID)
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	for _, ch := range []chan int{first, second} {
		select {
		case status := <-ch:
			if status != http.StatusNoContent {
				t.Fatalf("delete answered %d (a 40P01 is a 500)", status)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("delete did not finish")
		}
	}
	if n := w.count(`SELECT count(*) FROM webhooks.webhooks`); n != 0 {
		t.Fatalf("%d webhooks left", n)
	}
}

// F2: the dispatcher admits at most PerWebhookInFlight attempts per
// webhook and PerOwnerInFlight per owner, in round-robin order.
func TestDispatchAdmission(t *testing.T) {
	var cands []webhooks.Candidate
	for i := range 3 {
		for _, wh := range []string{"a1", "a2", "a3", "b"} {
			owner := "owner:x"
			if wh == "b" {
				owner = "owner:y"
			}
			cands = append(cands, webhooks.NewCandidate(wh+string(rune('0'+i)), wh, owner))
		}
	}
	got := webhooks.Pick(cands, 8)
	var ids []string
	for _, c := range got {
		ids = append(ids, c.ID())
	}
	// Owner x: four slots over a1, a2, a3; b keeps its two.
	if strings.Join(ids, ",") != "a10,a20,a30,b0,a11,b1" {
		t.Fatal(strings.Join(ids, ","))
	}
	if n := len(webhooks.Pick(cands, 3)); n != 3 {
		t.Fatalf("free slots ignored: %d", n)
	}
	// The fair query interleaves webhooks: each one's oldest first.
	w := newWorld(t)
	a, b := w.globalHook("server:backup.complete"), w.globalHook("server:backup.complete")
	w.exec(`UPDATE webhooks.webhooks SET events = '{server:backup.start}' WHERE id = $1`, b.ID)
	for range 5 {
		w.record(w.backupComplete())
	}
	w.exec(`UPDATE webhooks.webhooks SET events = '{server:backup.complete}' WHERE id = $1`, b.ID)
	w.p.Clock.Advance(time.Second)
	w.record(w.backupComplete())
	order, err := w.p.App.WebhookDeliverer.Candidates(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	// a has six due rows, b one: a's first, then b's first (rn 1), then a's
	// second (rn 2); nothing beyond PerWebhookInFlight per webhook.
	if strings.Join(order, ",") != strings.Join([]string{a.ID, b.ID, a.ID}, ",") {
		t.Fatalf("%v, want %s, %s, %s", order, a.ID, b.ID, a.ID)
	}
}

// F2: a tarpit endpoint (accepts, never answers) holds only its own slots;
// another tenant's delivery recorded meanwhile goes out at once.
func TestTarpitDoesNotDelayOthers(t *testing.T) {
	w := newWorld(t)
	var inside, peak atomic.Int32
	hold := make(chan struct{})
	tarpit := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		n := inside.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		select {
		case <-hold:
		case <-r.Context().Done():
		}
		inside.Add(-1)
	}))
	defer tarpit.Close()
	defer close(hold)
	w.setting("webhooks.allow_private_network", true)
	slow, _ := w.create(w.rootC, "/api/application/webhooks", hook(tarpit.URL+"/slow", "server:backup.complete"), http.StatusCreated)
	for range 6 {
		w.record(w.backupComplete())
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.p.App.WebhookDeliverer.Dispatch(ctx, time.Minute) }()
	defer func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	paneltest.Eventually(t, 10*time.Second, "the tarpit filling its slots", func() bool { return inside.Load() >= webhooks.PerWebhookInFlight })
	fast, _ := w.create(w.rootC, "/api/application/webhooks", hook(w.recv.url("/fast"), "server:backup.start"), http.StatusCreated)
	props := map[string]any{"name": "b", "scheduled": false}
	ev := w.backupComplete()
	ev.Name, ev.Properties = "server:backup.start", props
	w.record(ev)
	sent := func() bool { ds := w.deliveries(fast.ID); return len(ds) == 1 && ds[0].State == "sent" }
	paneltest.Eventually(t, 5*time.Second, "the other tenant's delivery despite the tarpit", sent)
	if p := peak.Load(); p > webhooks.PerWebhookInFlight {
		t.Fatalf("tarpit held %d slots", p)
	}
	if inside.Load() != webhooks.PerWebhookInFlight {
		t.Fatalf("the tarpit's attempts ended early: %d", inside.Load())
	}
	if n := w.count(`SELECT count(*) FROM webhooks.deliveries WHERE webhook_id = $1 AND state = 'sending'`, slow.ID); n != webhooks.PerWebhookInFlight {
		t.Fatalf("%d tarpit attempts leased", n)
	}
}

// F4 (D33): the stored protection view is the Deny list: a global webhook
// with the private-network setting to the panel's own listener is refused
// without a request; an empty view fails closed and only waits.
func TestProtectionViewDeny(t *testing.T) {
	w := newWorld(t)
	w.setting("webhooks.allow_private_network", true)
	panel, _ := w.create(w.rootC, "/api/application/webhooks", hook(w.p.URL+"/api/client/health", "server:backup.complete"), http.StatusCreated)
	w.record(w.backupComplete())
	w.runDue()
	if d := w.deliveries(panel.ID)[0]; d.State != "failed" || d.Status != nil || d.ErrorType == nil || *d.ErrorType != webhooks.ErrorEndpointRefused {
		t.Fatalf("panel listener reached: %+v", d)
	}
	ok := w.globalHook("server:backup.complete")
	w.exec(`UPDATE infra.panel_protection SET tuples = '[]'`)
	w.record(w.backupComplete())
	for range 3 {
		w.runDue()
	}
	d := w.deliveries(ok.ID)[0]
	if d.State != "pending" || d.Attempts != 0 || len(w.recv.requests()) != 0 {
		t.Fatalf("sent without a protection view: %+v", d)
	}
	if n := w.count(`SELECT count(*) FROM webhooks.deliveries WHERE id = $1 AND next_attempt_at > $2`, d.ID, w.p.Clock.Now()); n != 1 {
		t.Fatal("no back-off")
	}
}

// F3: unreadable webhook material ends the delivery (fixed class) instead
// of a poison row that stays due forever.
func TestUnreadableMaterialFails(t *testing.T) {
	w := newWorld(t)
	a, b := w.globalHook("server:backup.complete"), w.globalHook("server:backup.complete")
	w.exec(`UPDATE webhooks.webhooks SET endpoint = '\x7b7d' WHERE id = $1`, a.ID)
	w.exec(`DELETE FROM webhooks.webhook_secrets WHERE webhook_id = $1`, b.ID)
	w.record(w.backupComplete())
	w.runDue()
	for _, id := range []string{a.ID, b.ID} {
		d := w.deliveries(id)[0]
		if d.State != "failed" || d.Attempts != 0 || d.ErrorType == nil || *d.ErrorType != webhooks.ErrorInternal {
			t.Fatalf("%+v", d)
		}
	}
	if n := w.runDue(); n != 0 || len(w.recv.requests()) != 0 {
		t.Fatal("poison rows retried")
	}
}

// F6 (D46 (4)): reads refresh the rights rule: a webhook whose creator lost
// server.webhooks.manage reads as inactive (permission_lost) at once, its
// pending deliveries canceled, before any dispatch.
func TestReadsRefreshLostRights(t *testing.T) {
	w := newWorld(t)
	member := w.p.CreateUser("member", false)
	sub := w.subuser(member, "server.webhooks.manage", "server.webhooks.read")
	c := w.serverHook(w.p.Login(member), "server:backup.complete")
	w.record(w.backupComplete())
	w.exec(`UPDATE authz.subusers SET permissions = '{server.webhooks.read}' WHERE id = $1`, sub)
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.serverPath(""), Cookie: w.ownerC})
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"deactivated_reason":"permission_lost"`) || strings.Contains(string(res.Body), `"active":true`) {
		t.Fatalf("%s", res.Body)
	}
	if d := w.deliveries(c.ID)[0]; d.State != "canceled" || d.Attempts != 0 {
		t.Fatalf("%+v", d)
	}
}
