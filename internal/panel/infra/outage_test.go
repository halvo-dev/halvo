package infra_test

import (
	"errors"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

func assertStoredOutage(t *testing.T, p *paneltest.Panel, id string, start, end *time.Time) {
	t.Helper()
	n, err := p.App.Infra.GetNode(t.Context(), nil, id)
	if err != nil {
		t.Fatal(err)
	}
	same := func(a, b *time.Time) bool { return a == nil && b == nil || a != nil && b != nil && a.Equal(*b) }
	if !same(n.LastOutageStartedAt, start) || !same(n.LastOutageEndedAt, end) {
		t.Fatalf("outage = %v / %v, want %v / %v", n.LastOutageStartedAt, n.LastOutageEndedAt, start, end)
	}
	// The bulk and scoped-list readers must carry the same stored fields.
	bulk, err := p.App.Infra.GetNodes(t.Context(), []string{id})
	if err != nil {
		t.Fatal(err)
	}
	list, err := p.App.Infra.ListNodesIn(t.Context(), authz.OnNodes(id), "", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	for _, n := range []infra.Node{bulk[id], list[0]} {
		if !same(n.LastOutageStartedAt, start) || !same(n.LastOutageEndedAt, end) {
			t.Fatalf("bulk/list lost outage: %+v", n)
		}
	}
}

// Task: TASK-0451 AC-02
// AC: SPEC-0015 AC-13
func TestNodeOutageContacts(t *testing.T) {
	for _, writer := range []string{"hello", "heartbeat"} {
		t.Run(writer, func(t *testing.T) {
			p := paneltest.New(t, paneltest.Options{})
			d := p.EnrollNode("outage")
			assertStoredOutage(t, p, d.NodeID, nil, nil)
			p.Clock.Advance(time.Minute)
			d.MustHello(t)
			assertStoredOutage(t, p, d.NodeID, nil, nil)
			before := activitytest.LastID(t, p.Pool)
			contact := func() {
				t.Helper()
				if writer == "hello" {
					d.MustHello(t)
				} else if err := p.App.Infra.Touch(t.Context(), d.NodeID, 1); err != nil {
					t.Fatal(err)
				}
			}
			p.Clock.Advance(infra.OnlineWindow - time.Microsecond)
			contact()
			assertStoredOutage(t, p, d.NodeID, nil, nil)
			start := p.Clock.Now()
			// Status is offline at exactly OnlineWindow, so it must count too.
			p.Clock.Advance(infra.OnlineWindow)
			end := p.Clock.Now()
			contact()
			assertStoredOutage(t, p, d.NodeID, &start, &end)
			contact()
			p.Clock.Advance(time.Second)
			contact()
			assertStoredOutage(t, p, d.NodeID, &start, &end)
			start = p.Clock.Now()
			p.Clock.Advance(2 * infra.OnlineWindow)
			end = p.Clock.Now()
			contact()
			assertStoredOutage(t, p, d.NodeID, &start, &end)
			if after := activitytest.LastID(t, p.Pool); after != before {
				t.Fatal("node contacts recorded an activity event")
			}
		})
	}
}

// Task: TASK-0451 AC-02
func TestNodeOutagePanelRestart(t *testing.T) {
	for _, writer := range []string{"hello", "heartbeat"} {
		for _, prior := range []bool{false, true} {
			t.Run(writer+"/prior="+map[bool]string{false: "false", true: "true"}[prior], func(t *testing.T) {
				p := paneltest.New(t, paneltest.Options{})
				d := p.EnrollNode("restart")
				d.MustHello(t)
				start := p.Clock.Now()
				p.Clock.Advance(time.Minute)
				end := p.Clock.Now()
				if prior {
					d.MustHello(t)
				}
				p.Clock.Advance(time.Minute)
				panelURL, err := url.Parse(p.URL)
				if err != nil {
					t.Fatal(err)
				}
				// A fresh service on the existing database models a process restart.
				restarted, err := infra.NewService(p.Pool, p.Clock, nil, infra.Config{PanelURL: panelURL, Dev: true})
				if err != nil {
					t.Fatal(err)
				}
				contact := func() {
					t.Helper()
					var err error
					if writer == "hello" {
						err = db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error {
							_, err := restarted.RecordHello(t.Context(), tx, infra.HelloInput{
								NodeID: d.NodeID, Epoch: 1, Version: "test", ContractVersion: infra.ContractVersion,
								Facts: infra.Facts{DiskQuotaMode: "measured", UserlandProxy: "unknown", TransparentHugePages: "unknown"},
							})
							return err
						})
					} else {
						err = restarted.Touch(t.Context(), d.NodeID, 1)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				// Even a contact long after startup must not record a gap that
				// began before startup, nor erase the previous completed outage.
				p.Clock.Advance(time.Minute)
				contact()
				if prior {
					assertStoredOutage(t, p, d.NodeID, &start, &end)
				} else {
					assertStoredOutage(t, p, d.NodeID, nil, nil)
				}
				// The next outage starts within this process and is recorded.
				start = p.Clock.Now()
				p.Clock.Advance(time.Minute)
				end = p.Clock.Now()
				contact()
				assertStoredOutage(t, p, d.NodeID, &start, &end)
			})
		}
	}
}

// Task: TASK-0451 AC-02
func TestNodeOutageReenrollmentAndConcurrentHeartbeats(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("epochs")
	d.MustHello(t)
	start := p.Clock.Now()
	p.Clock.Advance(time.Minute)
	end := p.Clock.Now()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := p.App.Infra.Touch(t.Context(), d.NodeID, 1); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	assertStoredOutage(t, p, d.NodeID, &start, &end)
	enrollment, err := p.App.Infra.IssueEnrollmentToken(t.Context(), d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _, err := p.EnrollWith(enrollment.Token)
	if err != nil {
		t.Fatal(err)
	}
	assertStoredOutage(t, p, d.NodeID, nil, nil)
	n, err := p.App.Infra.GetNode(t.Context(), nil, d.NodeID)
	if err != nil || n.LastSeenAt != nil {
		t.Fatalf("re-enrollment retained last_seen_at: %+v %v", n, err)
	}
	p.Clock.Advance(time.Minute)
	if err := p.App.Infra.Touch(t.Context(), d.NodeID, 1); !errors.Is(err, infra.ErrEpochMismatch) {
		t.Fatalf("old heartbeat: %v", err)
	}
	if _, err := d.Hello(nil, nil); paneltest.ErrorCode(err) != "node_auth_failed" {
		t.Fatalf("old Hello: %v", err)
	}
	assertStoredOutage(t, p, d.NodeID, nil, nil)
	fresh.MustHello(t)
	assertStoredOutage(t, p, d.NodeID, nil, nil)
}
