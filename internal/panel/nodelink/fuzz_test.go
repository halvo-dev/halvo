package nodelink_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func connectSeeds() []*daemonv1.ConnectRequest {
	now := time.Now()
	return []*daemonv1.ConnectRequest{
		paneltest.Heartbeat(),
		paneltest.Event(1, 1, "srv_01m834d12we2ev08cr3baqwge8", running),
		paneltest.Event(1, 0, "srv_x", running),
		paneltest.Event(0, 1<<63, "", daemonv1.ServerState(99)),
		paneltest.Accepted("cmd_01m834d12we2fb9r23srjpmns9", now),
		paneltest.Accepted("", time.Time{}),
		paneltest.Result("cmd_01m834d12we2fb9r23srjpmns9", ""),
		paneltest.Result("cmd_01m834d12we2fb9r23srjpmns9", "not_a_code"),
		paneltest.Result("cmd_01m834d12we2fb9r23srjpmns9", "Not a code\n"),
		paneltest.Result(strings.Repeat("c", 4096), "start_timeout"),
		{},
		// SPEC-0004: resource reports (also naming another node's server)
		// and results with start and update outcomes.
		{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: &daemonv1.ResourceReport{
			SampledAt: timestamppb.New(now), Epoch: 1, Node: &daemonv1.NodeResources{DataCapacityBytes: 1 << 30},
			Servers: []*daemonv1.ServerResources{{ServerId: "srv_01m834d12we2ev08cr3baqwge8", WindowSeconds: 30,
				DiskState: daemonv1.DiskState_DISK_STATE_OK, DiskSource: daemonv1.DiskSource_DISK_SOURCE_QUOTA,
				CpuBurst: daemonv1.CpuBurstState_CPU_BURST_STATE_ENABLED, QuotaRepairPending: true}},
			Migrations: []*daemonv1.MigrationStatus{{ServerId: "srv_01m834d12we2ev08cr3baqwge8", Phase: daemonv1.MigrationPhase_MIGRATION_PHASE_COPYING}},
		}}},
		{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: &daemonv1.CommandResult{CommandId: "cmd_01m834d12we2fb9r23srjpmns9",
			Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, Start: &daemonv1.StartOutcome{EffectiveArgv: []string{"java"},
				Applied: &daemonv1.AppliedResources{ServerId: "srv_01m834d12we2ev08cr3baqwge8", CpuMode: daemonv1.CpuMode_CPU_MODE_SHARED,
					DiskQuotaMode: daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_MEASURED}},
			ResourceUpdate: &daemonv1.ResourceUpdateOutcome{OnRestart: []daemonv1.ResourceField{daemonv1.ResourceField_RESOURCE_FIELD_JVM}}}}},
		// SPEC-0008 D9, D51: an activity batch (also naming another node's
		// server) is validated by the ingest, never a stream error.
		paneltest.ActivityBatch(1, 1, 0, paneltest.ConsoleActivity("srv_01m834d12we2ev08cr3baqwge8", "usr_01m834d12we2ev08cr3baqwge8", now, 7)),
	}
}

// The panel of the current fuzz run (one per run and fuzz worker process),
// against which messages are processed for real.
var (
	fuzzP    *paneltest.Panel
	fuzzNode string
	fuzzSrv  string
)

func checkConnectRequest(t *testing.T, data []byte) {
	var msg daemonv1.ConnectRequest
	if err := proto.Unmarshal(data, &msg); err != nil {
		return
	}
	verr := nodelink.ValidateConnectRequest(&msg)
	if fuzzP == nil {
		return
	}
	before := serverState(t)
	_, err := fuzzP.App.NodeLink.Process(context.Background(), fuzzNode, 1, &msg)
	switch {
	case verr != nil && msg.GetResourceReport() != nil:
		// An invalid report is dropped and the link kept (SPEC-0004 D15).
		if err != nil {
			t.Fatalf("invalid report %v closed the stream: %v", &msg, err)
		}
	case verr != nil && connect.CodeOf(err) != connect.CodeInvalidArgument:
		t.Fatalf("invalid message %v processed: %v", &msg, err)
	}
	if err != nil {
		var ce *connect.Error
		if !errors.As(err, &ce) || ce.Code() == connect.CodeInternal || ce.Code() == connect.CodeUnknown {
			t.Fatalf("Process(%v) = %v", &msg, err)
		}
	}
	// The other node's server never changes (S-04).
	if after := serverState(t); after != before {
		t.Fatalf("message %v changed another node's server: %+v → %+v", &msg, before, after)
	}
}

func serverState(t *testing.T) string {
	var s string
	if err := fuzzP.Pool.QueryRow(context.Background(), `SELECT s::text || coalesce(c::text, '') FROM servers.servers s
		LEFT JOIN servers.commands c ON c.server_id = s.id WHERE s.id = $1`, fuzzSrv).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// FuzzConnectRequest is the AC-44 target for panel-side ConnectRequest
// handling: arbitrary bytes are decoded, validated and processed for a
// node that owns no server; another node's server must never change.
// AC: SPEC-0001 AC-44
func FuzzConnectRequest(f *testing.F) {
	for _, m := range connectSeeds() {
		b, err := proto.Marshal(m)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	fuzzP = paneltest.New(f, paneltest.Options{})
	f.Cleanup(func() { fuzzP = nil })
	admin := fuzzP.Login(fuzzP.CreateUser("fuzz", true))
	other := fuzzP.EnrollNode("other")
	fuzzSrv, _ = fuzzP.CreateServer(admin, other.NodeID, "")
	d := fuzzP.EnrollNode("fuzzed")
	d.MustHello(f)
	fuzzNode = d.NodeID
	f.Fuzz(checkConnectRequest)
}

// TestAttackConnectRequests runs the corpus without a database: only the
// stateless validation.
func TestAttackConnectRequests(t *testing.T) {
	valid := 0
	for _, m := range connectSeeds() {
		if nodelink.ValidateConnectRequest(m) == nil {
			valid++
		}
	}
	// IDs are not checked here: unknown or malformed IDs are dropped while
	// processing, like messages about other nodes. The two SPEC-0004 seeds
	// (a resource report and a result with outcomes) and the SPEC-0008
	// activity batch are valid, and so is the result with a code that this
	// panel does not know (TASK-0674). The one that is no code at all is not.
	if valid != 10 {
		t.Fatalf("%d seeds valid, want 10", valid)
	}
}
