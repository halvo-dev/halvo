package nodelink_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0661. PostgreSQL refuses a NUL byte in a text and in a JSON
// string. A value with one costs the entry it stands in, never the message:
// a Hello that fails, or a result that closes the stream, comes again and keeps
// the node offline.

// nul is a malformed value; "raw-value" must never get into the log.
const nul = "raw-value\x00"

type malformedWarning struct {
	Message    string   `json:"msg"`
	Node       string   `json:"node_id"`
	In         string   `json:"in"`
	Count      int      `json:"count"`
	Fields     []string `json:"fields"`
	Suppressed int      `json:"suppressed"`
}

// malformedWarnings are the logged summaries of malformed values.
func malformedWarnings(t *testing.T, p *paneltest.Panel) (found []malformedWarning) {
	t.Helper()
	logs := p.Logs.String()
	if strings.Contains(logs, "raw-value") {
		t.Errorf("a malformed value is in the log:\n%s", logs)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var record malformedWarning
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line: %v", err)
		}
		if record.Message == "malformed values of a node message discarded (summary)" {
			found = append(found, record)
		}
	}
	return found
}

func wantMalformed(t *testing.T, p *paneltest.Panel, in, field string) {
	t.Helper()
	got := malformedWarnings(t, p)
	if len(got) != 1 || got[0].In != in || got[0].Count != 1 || !slices.Equal(got[0].Fields, []string{field}) || got[0].Suppressed != 0 {
		t.Errorf("summaries %+v, want one of %s with %s", got, in, field)
	}
}

func (w *orderWorld) text(t *testing.T, query string, args ...any) (s string) {
	t.Helper()
	if err := w.p.Pool.QueryRow(t.Context(), query, args...).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (w *orderWorld) helloWith(t *testing.T, edit func(*daemonv1.HelloRequest)) {
	t.Helper()
	req := &daemonv1.HelloRequest{Version: "1.2.3", ContractVersion: paneltest.ContractVersion, EnrollmentEpoch: w.d.Epoch, System: paneltest.System()}
	edit(req)
	if _, err := w.d.Client().Hello(t.Context(), req); err != nil {
		t.Fatalf("Hello: %v\n%s", err, w.p.Logs.String())
	}
}

func appliedIn(srv, container string) *daemonv1.AppliedResources {
	return &daemonv1.AppliedResources{ServerId: srv, ContainerRunning: true, ContainerId: container, ContainerStartedAt: timestamppb.Now(),
		CpuMode: daemonv1.CpuMode_CPU_MODE_SHARED, DiskQuotaMode: daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_PROJECT_QUOTA}
}

// Task: TASK-0661 AC-01
func TestHelloDiscardsAMalformedAppliedContainerAlone(t *testing.T) {
	t.Parallel()
	w := newServersWorld(t, 3)
	hello := func(containers ...string) {
		t.Helper()
		w.helloWith(t, func(r *daemonv1.HelloRequest) {
			for i, c := range containers {
				r.AppliedResources = append(r.AppliedResources, appliedIn(w.srvs[i], c))
			}
		})
	}
	hello("old", "old", "old")
	hello("new", nul, "new")
	for i, want := range []string{"new", "old", "new"} {
		if got := w.text(t, `SELECT applied_resources->>'container_id' FROM servers.servers WHERE id = $1`, w.srvs[i]); got != want {
			t.Errorf("server %d: container %q, want %q", i, got, want)
		}
	}
	wantMalformed(t, w.p, "Hello", "applied_resources.container_id")
}

// A Hello without a fact of the host still brings the node online.
// Task: TASK-0661 AC-01
func TestHelloAndEnrollDiscardAMalformedFactAlone(t *testing.T) {
	t.Parallel()
	facts := []struct {
		field, column string
		set           func(version *string, s *daemonv1.SystemInfo)
	}{
		{"version", "daemon_version", func(v *string, _ *daemonv1.SystemInfo) { *v = nul }},
		{"system.os", "system_os", func(_ *string, s *daemonv1.SystemInfo) { s.Os = nul }},
		{"system.arch", "system_arch", func(_ *string, s *daemonv1.SystemInfo) { s.Arch = nul }},
		{"system.kernel", "system_kernel", func(_ *string, s *daemonv1.SystemInfo) { s.Kernel = nul }},
		{"system.docker_version", "docker_version", func(_ *string, s *daemonv1.SystemInfo) { s.DockerVersion = nul }},
	}
	for _, tc := range facts {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			w := newServersWorld(t, 0)
			check := func(node string) {
				t.Helper()
				for _, other := range facts {
					want := "good"
					if other.field == tc.field {
						want = ""
					}
					if got := w.text(t, `SELECT coalesce(`+other.column+`, '') FROM infra.nodes WHERE id = $1`, node); got != want {
						t.Errorf("%s: %q, want %q", other.column, got, want)
					}
				}
			}
			system := func() *daemonv1.SystemInfo {
				s := paneltest.System()
				s.Os, s.Arch, s.Kernel, s.DockerVersion = "good", "good", "good", "good"
				return s
			}
			w.helloWith(t, func(r *daemonv1.HelloRequest) {
				r.Version, r.System = "good", system()
				tc.set(&r.Version, r.System)
			})
			check(w.d.NodeID)
			wantMalformed(t, w.p, "Hello", tc.field)

			id, token := w.p.CreateNode("enroll-" + tc.column)
			req := &daemonv1.EnrollRequest{EnrollmentToken: token.Reveal(), NodePublicKey: make([]byte, 32), Version: "good", ContractVersion: paneltest.ContractVersion, System: system()}
			tc.set(&req.Version, req.System)
			if _, err := w.p.EnrollClient().Enroll(t.Context(), req); err != nil {
				t.Fatalf("Enroll: %v\n%s", err, w.p.Logs.String())
			}
			check(id)
			if got := malformedWarnings(t, w.p); len(got) != 2 || got[1].Node != id || got[1].In != "Enroll" || !slices.Equal(got[1].Fields, []string{tc.field}) {
				t.Errorf("summaries: %+v", got)
			}
		})
	}
}

// A result with a malformed value settles its command, on the stream and in the
// Hello that repeats it.
// Task: TASK-0661 AC-01
func TestResultWithAMalformedValueSettlesItsCommand(t *testing.T) {
	t.Parallel()
	const applied = `SELECT coalesce(applied_resources->>'container_id', 'none') FROM servers.servers WHERE id = $1`
	for _, tc := range []struct {
		name, action string
		field        string // in the summary; empty: nothing is lost, so nothing is logged
		result       func(*daemonv1.CommandResult)
		query, want  string // of the server
	}{
		{"container of a start", "start", "start.applied.container_id", func(r *daemonv1.CommandResult) {
			r.Start = &daemonv1.StartOutcome{EffectiveArgv: []string{"java"}, Applied: appliedIn("", nul)}
		}, applied, "none"},
		{"command line of a start", "start", "start.effective_argv", func(r *daemonv1.CommandResult) {
			r.Start = &daemonv1.StartOutcome{EffectiveArgv: []string{"java", "-D\x00x", "-jar"}}
		}, `SELECT effective_startup->>'argv' FROM servers.servers WHERE id = $1`, `["java", "-D�x", "-jar"]`},
		{"container of a resource update", "update_resources", "resource_update.applied.container_id", func(r *daemonv1.CommandResult) {
			r.ResourceUpdate = &daemonv1.ResourceUpdateOutcome{Applied: appliedIn("", nul)}
		}, applied, "none"},
		{"log of an installer", "install", "", func(r *daemonv1.CommandResult) {
			r.Install = &daemonv1.InstallOutcome{LogTail: []string{"before", "bin\x00ary", "after"}}
		}, `SELECT install_log_tail::text FROM servers.servers WHERE id = $1`, `["before", "bin�ary", "after"]`},
		{"detail of a daemon update", "", "update_daemon.detail", func(r *daemonv1.CommandResult) {
			r.Outcome, r.ErrorCode = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, "internal"
			r.UpdateDaemon = &daemonv1.UpdateDaemonOutcome{PhaseReached: daemonv1.UpdatePhase_UPDATE_PHASE_FETCHING, Detail: "helper\x00 failed"}
		}, "", ""},
	} {
		for _, in := range []string{"Hello", "CommandResult"} {
			t.Run(tc.name+" in "+in, func(t *testing.T) {
				t.Parallel()
				w := newServersWorld(t, 3)
				srv, cmd := w.srvs[1], ids.New(ids.Command)
				if tc.action == "" {
					w.exec(t, `INSERT INTO updates.runs(id,target,node_id,to_version,channel,state,step,command_id,epoch,created_at,updated_at)
 VALUES($1,'node',$2,'1.2.0','stable','running','fetch',$3,1,now(),now())`, ids.New(ids.UpdateRun), w.d.NodeID, cmd)
				} else {
					w.exec(t, `INSERT INTO servers.commands(id,server_id,node_id,action,generation,status,expires_at,created_at) VALUES($1,$2,$3,$4,1,'accepted',now(),now())`,
						cmd, srv, w.d.NodeID, tc.action)
				}
				switch tc.action {
				case "install":
					w.exec(t, `UPDATE servers.servers SET install_state = 'running', install_command_id = $2 WHERE id = $1`, srv, cmd)
				case "update_resources":
					w.exec(t, `INSERT INTO servers.resource_updates(command_id,server_id,node_id,state,base_generation,new_generation,memory_mib,cpu_percent,disk_mib,unlimited_disk,unlimited_cpu,cpu_mode,jvm_mode,jvm_extra_flags,requested_at)
 VALUES($1,$2,$3,'pending',1,2,1024,100,2048,false,false,'shared','off','[]',now())`, cmd, srv, w.d.NodeID)
				}
				res := paneltest.ResultMsg(cmd, "")
				tc.result(res)
				if in == "Hello" {
					w.helloWith(t, func(r *daemonv1.HelloRequest) {
						r.Commands = []*daemonv1.CommandStatus{{CommandId: w.creates[0], Open: true}, {CommandId: cmd, Result: res}, {CommandId: w.creates[2], Open: true}}
					})
					for _, i := range []int{0, 2} {
						if st, _ := w.p.Command(w.creates[i]); st != "accepted" {
							t.Errorf("command %d is %s, want accepted", i, st)
						}
					}
				} else if err := w.process(w.p.App.NodeLink, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}}); err != nil {
					t.Fatalf("result closes the stream: %v\n%s", err, w.p.Logs.String())
				}
				if tc.action == "" {
					if got := w.text(t, `SELECT state || ': ' || detail FROM updates.runs WHERE command_id = $1`, cmd); got != "failed: helper� failed" {
						t.Errorf("update run %q", got)
					}
				} else {
					if st, _ := w.p.Command(cmd); st != "succeeded" {
						t.Errorf("command is %s, want succeeded", st)
					}
					if got := w.text(t, tc.query, srv); got != tc.want {
						t.Errorf("stored %s, want %s", got, tc.want)
					}
				}
				if tc.field != "" {
					wantMalformed(t, w.p, in, tc.field)
				} else if got := malformedWarnings(t, w.p); len(got) != 0 {
					t.Errorf("summaries %+v, want none", got)
				}
			})
		}
	}
}

// Task: TASK-0661 AC-01
func TestResourceReportDiscardsAMalformedServerAlone(t *testing.T) {
	t.Parallel()
	w := newServersWorld(t, 2)
	report := &daemonv1.ResourceReport{SampledAt: timestamppb.New(w.p.Clock.Now()), Epoch: w.d.Epoch,
		Node: &daemonv1.NodeResources{MemoryAvailableBytes: 1 << 30, DataCapacityBytes: 10 << 30, DataFreeBytes: 6 << 30, DataCommittedBytes: 1 << 30}}
	for _, id := range []string{w.srvs[0], nul, w.srvs[1]} {
		report.Servers = append(report.Servers, &daemonv1.ServerResources{ServerId: id, WindowSeconds: 30, DiskQuotaBytes: 1 << 30,
			DiskState: daemonv1.DiskState_DISK_STATE_UNKNOWN, CpuBurst: daemonv1.CpuBurstState_CPU_BURST_STATE_ENABLED})
	}
	if err := w.process(w.p.App.NodeLink, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: report}}); err != nil {
		t.Fatalf("report closes the stream: %v\n%s", err, w.p.Logs.String())
	}
	if n := w.count(t, `SELECT count(*) FROM servers.resource_samples WHERE server_id = ANY($1)`, w.srvs); n != 2 {
		t.Errorf("%d samples, want 2", n)
	}
	wantMalformed(t, w.p, "ResourceReport", "servers.server_id")
}

// The summary comes once per node and interval, whatever message has the
// malformed values.
// Task: TASK-0661 AC-01
func TestMalformedValuesAreLoggedOncePerInterval(t *testing.T) {
	t.Parallel()
	w := newServersWorld(t, 2)
	hello := func(d *paneltest.Daemon, srvs ...string) {
		t.Helper()
		req := &daemonv1.HelloRequest{Version: nul, ContractVersion: paneltest.ContractVersion, EnrollmentEpoch: d.Epoch, System: paneltest.System()}
		for _, id := range srvs {
			req.AppliedResources = append(req.AppliedResources, appliedIn(id, nul))
		}
		if _, err := d.Client().Hello(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	hello(w.d, w.srvs...)
	hello(w.d)
	hello(w.other)
	w.p.Clock.Advance(time.Minute)
	hello(w.d)
	want := []malformedWarning{
		{Node: w.d.NodeID, Count: 3, Fields: []string{"applied_resources.container_id", "version"}},
		{Node: w.other.NodeID, Count: 1, Fields: []string{"version"}},
		{Node: w.d.NodeID, Count: 1, Fields: []string{"version"}, Suppressed: 1},
	}
	got := malformedWarnings(t, w.p)
	if len(got) != len(want) {
		t.Fatalf("%d summaries, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].Node != want[i].Node || got[i].Count != want[i].Count || !slices.Equal(got[i].Fields, want[i].Fields) || got[i].Suppressed != want[i].Suppressed {
			t.Errorf("summary %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// An exit reason that the panel cannot store costs only itself. The node
// repeats the state change until it is acknowledged, so the change applies, and
// the last known exit stays.
// Task: TASK-0661
func TestStateChangeWithAnUnknownExitReason(t *testing.T) {
	t.Parallel()
	const lastExit = `SELECT runtime_state || ', ' || coalesce(last_exit_reason, 'none') FROM servers.servers WHERE id = $1`
	event := func(w *orderWorld, seq uint64, state daemonv1.ServerState, reason *daemonv1.ExitReason) *daemonv1.ConnectRequest {
		m := paneltest.Event(w.d.Epoch, seq, w.srvs[0], state)
		m.GetStateChanged().ExitReason = reason
		return m
	}
	offline := daemonv1.ServerState_SERVER_STATE_OFFLINE
	t.Run("on the stream", func(t *testing.T) {
		t.Parallel()
		w := newServersWorld(t, 1)
		s := w.d.Connect(t)
		defer s.Close()
		for i, m := range []*daemonv1.ConnectRequest{
			event(w, 1, offline, daemonv1.ExitReason_EXIT_REASON_STOPPED.Enum()),
			event(w, 2, running, nil),
			event(w, 3, offline, daemonv1.ExitReason(99).Enum()),
		} {
			if err := s.Send(m); err != nil {
				t.Fatal(err)
			}
			if got := ack(t, s).GetSeq(); got != uint64(i+1) {
				t.Fatalf("ack %d, want %d", got, i+1)
			}
		}
		if got := w.text(t, lastExit, w.srvs[0]); got != "offline, stopped" {
			t.Errorf("server is %s, want offline, stopped", got)
		}
		wantMalformed(t, w.p, "ServerStateChanged", "exit_reason")
	})
	// The gate of the stream clears this value for a node whose contract does
	// not have it. The panel can store it, so it is no malformed one.
	t.Run("port conflict", func(t *testing.T) {
		t.Parallel()
		w := newServersWorld(t, 1)
		for i, m := range []*daemonv1.ConnectRequest{
			event(w, 1, running, nil),
			event(w, 2, offline, daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT.Enum()),
		} {
			if err := w.process(w.p.App.NodeLink, m); err != nil {
				t.Fatalf("event %d closes the stream: %v", i+1, err)
			}
		}
		if got := w.text(t, lastExit, w.srvs[0]); got != "offline, port_conflict" {
			t.Errorf("server is %s, want offline, port_conflict", got)
		}
		if got := malformedWarnings(t, w.p); len(got) != 0 {
			t.Errorf("summaries %+v, want none", got)
		}
	})
}
