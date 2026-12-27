package nodelink_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

type newerWarning struct {
	Message    string   `json:"msg"`
	Node       string   `json:"node_id"`
	Fields     []string `json:"fields"`
	Count      int      `json:"count"`
	Sample     []string `json:"sample_ids"`
	Suppressed int      `json:"suppressed"`
}

func newerWarnings(t *testing.T, p *paneltest.Panel, message string) []newerWarning {
	t.Helper()
	var out []newerWarning
	for line := range strings.SplitSeq(strings.TrimSpace(p.Logs.String()), "\n") {
		var w newerWarning
		if err := json.Unmarshal([]byte(line), &w); err != nil {
			t.Fatal(err)
		}
		if w.Message == message {
			out = append(out, w)
		}
	}
	return out
}

func operationEvent(e *daemonv1.OperationEvent, epoch uint64) *daemonv1.ConnectRequest {
	e.Epoch, e.Seq = epoch, 1
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_OperationEvent{OperationEvent: e}}
}

// waitForAck sends a known event and waits for its ack: everything sent
// before it has been processed.
func waitForAck(t *testing.T, s *paneltest.Stream, epoch uint64) {
	t.Helper()
	if err := s.Send(operationEvent(&daemonv1.OperationEvent{}, epoch)); err != nil {
		t.Fatal(err)
	}
	for {
		msg, err := s.Next(t)
		if err != nil {
			t.Fatal(err)
		}
		if msg.GetOperationEventAck() != nil {
			return
		}
	}
}

// Task: TASK-0511 AC-03
func TestTASK0511StreamNeverCarriesNewCommands(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	for _, version := range []string{"v1.10", "v1.11", "v1.12"} {
		d := p.EnrollNode("node-" + strings.ReplaceAll(version, ".", "-"))
		d.Contract = version
		d.MustHello(t)
		s := d.Connect(t)
		for _, c := range []*daemonv1.Command{
			{CommandId: "delete", Action: &daemonv1.Command_DeleteServerFiles{DeleteServerFiles: &daemonv1.DeleteServerFiles{ServerId: "srv_x", Paths: []string{"a"}}}},
			{CommandId: "release", Action: &daemonv1.Command_ReleaseSharedServer{ReleaseSharedServer: &daemonv1.ReleaseSharedServer{}}},
			{CommandId: "adopt", Action: &daemonv1.Command_AdoptSharedServer{AdoptSharedServer: &daemonv1.AdoptSharedServer{}}},
			{CommandId: "unrelease", Action: &daemonv1.Command_UnreleaseSharedServer{}}, // a typed nil payload is still the command
			{CommandId: "download", Action: &daemonv1.Command_PrepareBackupDownload{PrepareBackupDownload: &daemonv1.PrepareBackupDownload{DownloadId: "bdl_x", ResumableExport: true}}},
			{CommandId: "last", Action: &daemonv1.Command_CreateServer{CreateServer: &daemonv1.CreateServer{ServerId: "srv_x"}}},
		} {
			if err := sendWhenAttached(t.Context(), p, d.NodeID, c); err != nil {
				t.Fatal(err)
			}
		}
		var got []string
		for !slices.Contains(got, "last") {
			msg, err := s.NextIgnoringNodeSettings(t)
			if err != nil {
				t.Fatal(err)
			}
			if msg.GetCommand().GetPrepareBackupDownload().GetResumableExport() {
				t.Errorf("a %s node received resumable_export", version)
			}
			got = append(got, msg.GetCommand().GetCommandId())
		}
		if !slices.Equal(got, []string{"download", "last"}) {
			t.Errorf("a %s node received %v", version, got)
		}
	}
}

// Task: TASK-0511 (review finding 2)
func TestTASK0511DropWarningsAreThrottled(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("flood")
	d.MustHello(t)
	s := d.Connect(t)
	const message, n = "NodeLink message newer than the node's contract dropped", 100
	flood := func(count int) {
		t.Helper()
		for range count {
			if err := s.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: &daemonv1.CommandResult{
				CommandId: "cmd_x", AdoptSharedServer: &daemonv1.AdoptSharedServerOutcome{Attempt: 1}}}}); err != nil {
				t.Fatal(err)
			}
		}
		waitForAck(t, s, d.Epoch)
	}
	flood(n)
	if got := newerWarnings(t, p, message); len(got) != 1 || got[0].Node != d.NodeID || got[0].Suppressed != 0 {
		t.Fatalf("%d messages wrote %+v, want one warning", n, got)
	}
	p.Clock.Advance(time.Minute)
	flood(1)
	if got := newerWarnings(t, p, message); len(got) != 2 || got[1].Suppressed != n-1 {
		t.Fatalf("after the interval: %+v, want a second warning with %d suppressed", got, n-1)
	}
}

// The stream and Hello agree: a result with a newer shape takes no effect on
// either path. The rest of the Hello is processed, so the node stays online,
// and an update whose entry was dropped is not settled as lost.
//
// Task: TASK-0511 (review finding 3)
func TestTASK0511HelloDropsWhatTheStreamDrops(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	for _, version := range []string{"v1.10", "v1.11", "v1.12"} {
		t.Run(version, func(t *testing.T) {
			d := p.EnrollNode("node-" + strings.ReplaceAll(version, ".", "-"))
			d.Contract = version
			d.MustHello(t)
			server, command := p.CreateServer(admin, d.NodeID, "")
			_, valid := p.CreateServer(admin, d.NodeID, "")
			row := func(query, id string) string {
				t.Helper()
				var s string
				if err := p.Pool.QueryRow(t.Context(), query, id).Scan(&s); err != nil {
					t.Fatal(err)
				}
				return s
			}
			commandRow := func(id string) string {
				return row(`SELECT to_jsonb(c)::text FROM servers.commands c WHERE id=$1`, id)
			}

			result := paneltest.ResultMsg(command, "")
			result.AdoptSharedServer = &daemonv1.AdoptSharedServerOutcome{Attempt: 1}
			before := commandRow(command)
			s := d.Connect(t)
			if err := s.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
				t.Fatal(err)
			}
			waitForAck(t, s, d.Epoch)
			if got := commandRow(command); got != before {
				t.Fatalf("the stream applied the result: %s, was %s", got, before)
			}

			// An uncertain update of the first server; its entry is dropped too.
			if _, err := p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready', runtime_state='offline', install_state='skipped' WHERE id=$1`, server); err != nil {
				t.Fatal(err)
			}
			res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + server + "/resources", Cookie: admin,
				Body: map[string]any{"expected_generation": 1, "cpu": nil, "jvm": nil, "confirm_unlimited_cpu_contention": false,
					"limits": map[string]int{"memory_mib": 256, "cpu_percent": 50, "disk_mib": 512}}})
			if res.Status != http.StatusAccepted {
				t.Fatalf("resource update: %d %s", res.Status, res.Body)
			}
			update := row(`UPDATE servers.resource_updates SET state='uncertain' WHERE server_id=$1 RETURNING command_id`, server)

			entries := []*daemonv1.CommandStatus{{CommandId: command, Result: result}, {CommandId: valid, Result: paneltest.ResultMsg(valid, "")}}
			// Two dropped entries, then two that are kept: tree_id is only
			// stripped, so they count as unknown commands, not as newer ones.
			for _, shape := range []func(*daemonv1.CommandResult){
				func(r *daemonv1.CommandResult) { r.DeleteServerFiles = &daemonv1.DeleteServerFilesOutcome{} },
				func(r *daemonv1.CommandResult) { r.ReleaseSharedServer = &daemonv1.ReleaseSharedServerOutcome{} },
				func(r *daemonv1.CommandResult) {
					r.Backup = &daemonv1.BackupOutcome{TreeId: strings.Repeat("z", 1000)}
				},
				func(r *daemonv1.CommandResult) {
					r.Snapshots = &daemonv1.SnapshotList{Snapshots: []*daemonv1.SnapshotInfo{{Id: "a", TreeId: "\x00"}}}
				},
			} {
				id := ids.New(ids.Command)
				r := paneltest.ResultMsg(id, "")
				shape(r)
				entries = append(entries, &daemonv1.CommandStatus{CommandId: id, Result: r})
			}
			lost := paneltest.ResultMsg(update, "")
			lost.UnreleaseSharedServer = &daemonv1.UnreleaseSharedServerOutcome{State: 77}
			entries = append(entries, &daemonv1.CommandStatus{CommandId: update, Result: lost})

			system := paneltest.System()
			system.InstallerScratch = &daemonv1.InstallerScratch{LimitBytes: 1}
			request := &daemonv1.HelloRequest{SupportsPanelOrigins: true, Version: "hostile", ContractVersion: version, EnrollmentEpoch: d.Epoch, System: system,
				Commands: entries, SupportsBackupExports: true, StoragePool: &daemonv1.StoragePoolReport{PoolId: strings.Repeat("p", 1000), Name: "\x00\x1b[31m", Usable: true}}
			for range 2 {
				if _, err := d.Client().Hello(t.Context(), request); err != nil {
					t.Fatalf("the Hello was refused: %v", err)
				}
			}
			if got := commandRow(command); got != before {
				t.Errorf("Hello applied a result the stream drops: %s, was %s", got, before)
			}
			if got := row(`SELECT status FROM servers.commands WHERE id=$1`, valid); got != "succeeded" {
				t.Errorf("the valid entry of the same Hello is %s", got)
			}
			if got := row(`SELECT state FROM servers.resource_updates WHERE command_id=$1`, update); got != "uncertain" {
				t.Errorf("the update with a dropped entry is %s, want uncertain", got)
			}
			if got := row(`SELECT to_jsonb(n)::text FROM infra.nodes n WHERE id=$1`, d.NodeID); !strings.Contains(got, `"hostile"`) || strings.Contains(got, "ppppp") || strings.Contains(got, "installer_scratch") {
				t.Errorf("the node row has the wrong Hello content: %s", got)
			}
			var got []newerWarning
			for _, w := range newerWarnings(t, p, "Hello content newer than the node's contract dropped") {
				if w.Node == d.NodeID {
					got = append(got, w)
				}
			}
			if len(got) != 1 || got[0].Count != 4 || !slices.Equal(got[0].Sample, []string{command, entries[2].GetCommandId(), entries[3].GetCommandId(), update}) || !slices.Equal(got[0].Fields, []string{"storage_pool", "supports_backup_exports", "installer_scratch"}) {
				t.Errorf("warnings = %+v, want one with the four entries and the three fields", got)
			}
		})
	}
}
