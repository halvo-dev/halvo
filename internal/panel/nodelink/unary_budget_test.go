package nodelink_test

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// unaryCalls are the four unary NodeLink RPCs under the per-node unary
// budget, each a valid call for d and its server srv.
func unaryCalls(d *paneltest.Daemon, srv string) map[string]func() error {
	ctx := context.Background()
	return map[string]func() error{
		"Hello": func() error {
			_, err := d.Client().Hello(ctx, &daemonv1.HelloRequest{Version: "t", ContractVersion: paneltest.ContractVersion, EnrollmentEpoch: d.Epoch, System: paneltest.System()})
			return err
		},
		"GetServer": func() error {
			_, err := d.Client().GetServer(ctx, &daemonv1.GetServerRequest{ServerId: srv})
			return err
		},
		"RenewSftpSessions": func() error {
			_, err := d.Client().RenewSftpSessions(ctx, &daemonv1.RenewSftpSessionsRequest{Leases: []*daemonv1.SftpLease{{SessionId: "s", ServerId: srv, AuthVersion: 1, GrantGeneration: 1}}})
			return err
		},
		"GetRevocationSnapshot": func() error {
			_, err := d.Client().GetRevocationSnapshot(ctx, &daemonv1.GetRevocationSnapshotRequest{})
			return err
		},
	}
}

// G2-GAP-1 (T-P06, SPEC-0001 § Limits "NodeLink budgets"): Hello, GetServer,
// RenewSftpSessions and GetRevocationSnapshot share one per-node budget of
// UnaryRate per second and UnaryBurst. A node over it is refused with
// resource_exhausted + rate_limited on every one of them before any work;
// another node is not affected, and the budget refills with the clock.
func TestUnaryBudgetPerNode(t *testing.T) {
	w := newSftpWorld(t)
	callsA, callsB := unaryCalls(w.a, w.srvA), unaryCalls(w.b, w.srvB)
	for name, call := range callsA {
		if err := call(); err != nil {
			t.Fatalf("%s within budget: %v", name, err)
		}
	}
	// Drain node A's budget with the cheapest RPC; the clock does not move,
	// so nothing refills while the loop runs.
	taken := len(callsA)
	for ; ; taken++ {
		err := callsA["GetRevocationSnapshot"]()
		if err == nil {
			if taken > nodelink.UnaryBurst {
				t.Fatalf("%d calls accepted, budget burst is %d", taken+1, nodelink.UnaryBurst)
			}
			continue
		}
		wantCode(t, "draining node A", err, connect.CodeResourceExhausted, "rate_limited")
		break
	}
	if taken < nodelink.UnaryBurst-10 { // setup (EnrollNode, CreateServer) may take a few units
		t.Fatalf("refused after %d calls, want about %d", taken, nodelink.UnaryBurst)
	}
	for name, call := range callsA {
		wantCode(t, name+" over budget", call(), connect.CodeResourceExhausted, "rate_limited")
	}
	for name, call := range callsB {
		if err := call(); err != nil {
			t.Fatalf("node B %s while node A is over budget: %v", name, err)
		}
	}
	w.p.Clock.Advance(time.Second / nodelink.UnaryRate)
	if err := callsA["GetServer"](); err != nil {
		t.Fatalf("node A after refill: %v", err)
	}
	wantCode(t, "node A after one refilled unit", callsA["Hello"](), connect.CodeResourceExhausted, "rate_limited")
}
