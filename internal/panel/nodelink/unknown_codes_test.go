package nodelink_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0674. A node can be newer than the panel, for example after a
// rollback of the panel, and then knows error codes that the panel does not
// have. Such a code is stored as a general one. It never refuses the message:
// the node would send the result again with every Hello and stay offline.

const newerCode = "code_of_a_newer_node"

type unknownCodes struct {
	Level      string   `json:"level"`
	Message    string   `json:"msg"`
	Node       string   `json:"node_id"`
	In         string   `json:"in"`
	Codes      []string `json:"codes"`
	Suppressed int      `json:"suppressed"`
}

// unknownCodeWarnings are the logged summaries of unknown error codes.
func unknownCodeWarnings(t *testing.T, p *paneltest.Panel) (found []unknownCodes) {
	t.Helper()
	for line := range strings.SplitSeq(strings.TrimSpace(p.Logs.String()), "\n") {
		var record unknownCodes
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line: %v", err)
		}
		if strings.HasPrefix(record.Message, "error codes of a newer node") {
			found = append(found, record)
		}
	}
	return found
}

func wantUnknownCodes(t *testing.T, p *paneltest.Panel, node, in string, codes ...string) {
	t.Helper()
	got := unknownCodeWarnings(t, p)
	if len(got) != 1 || got[0].Level != "WARN" || got[0].Node != node || got[0].In != in || !slices.Equal(got[0].Codes, codes) {
		t.Errorf("summaries %+v, want one of %s with %v", got, in, codes)
	}
}

// Task: TASK-0674 AC-02
func TestResultWithAnUnknownErrorCodeSettlesItsCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		open  func(t *testing.T, w *orderWorld, cmd string)
		state string // of the command after the result
	}{
		{"server command", func(t *testing.T, w *orderWorld, cmd string) {
			w.exec(t, `INSERT INTO servers.commands(id,server_id,node_id,action,generation,status,expires_at,created_at) VALUES($1,$2,$3,'start',1,'accepted',now(),now())`, cmd, w.srvs[0], w.d.NodeID)
		}, `SELECT status || ' ' || error_code FROM servers.commands WHERE id = $1`},
		{"installation", func(t *testing.T, w *orderWorld, cmd string) {
			w.exec(t, `INSERT INTO servers.commands(id,server_id,node_id,action,generation,status,expires_at,created_at) VALUES($1,$2,$3,'install',1,'accepted',now(),now())`, cmd, w.srvs[0], w.d.NodeID)
			w.exec(t, `UPDATE servers.servers SET install_state = 'running', install_command_id = $2 WHERE id = $1`, w.srvs[0], cmd)
		}, `SELECT install_state || ' ' || install_error_code FROM servers.servers WHERE install_command_id = $1`},
		{"revocation", func(t *testing.T, w *orderWorld, cmd string) {
			w.exec(t, `INSERT INTO authz.revocation_log(seq,kind,server_id,node_id,grant_generation,created_at) VALUES(1000,'server',$1,$2,1,now())`, w.srvs[0], w.d.NodeID)
			w.exec(t, `INSERT INTO authz.revocation_commands(id,node_id,seq,status,expires_at,created_at) VALUES($1,$2,1000,'accepted',now() + interval '1 day',now())`, cmd, w.d.NodeID)
		}, `SELECT status || ' ' || error_code FROM authz.revocation_commands WHERE id = $1`},
		{"daemon update", func(t *testing.T, w *orderWorld, cmd string) {
			w.exec(t, `INSERT INTO updates.runs(id,target,node_id,to_version,channel,state,step,command_id,epoch,created_at,updated_at)
 VALUES($1,'node',$2,'1.2.0','stable','running','fetch',$3,1,now(),now())`, ids.New(ids.UpdateRun), w.d.NodeID, cmd)
		}, `SELECT state || ' ' || error_code FROM updates.runs WHERE command_id = $1`},
	} {
		for _, in := range []string{"Hello", "CommandResult"} {
			t.Run(tc.name+" in "+in, func(t *testing.T) {
				t.Parallel()
				w := newServersWorld(t, 1)
				cmd := ids.New(ids.Command)
				tc.open(t, w, cmd)
				res := paneltest.ResultMsg(cmd, newerCode)
				if in == "Hello" {
					w.helloWith(t, func(r *daemonv1.HelloRequest) {
						r.Commands = []*daemonv1.CommandStatus{{CommandId: cmd, Result: res}}
					})
				} else {
					s := w.d.Connect(t)
					// The event behind the result shows that the stream went on.
					for _, m := range []*daemonv1.ConnectRequest{
						{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}},
						paneltest.Event(w.d.Epoch, 1, w.srvs[0], running),
					} {
						if err := s.Send(m); err != nil {
							t.Fatal(err)
						}
					}
					if got := ack(t, s).GetSeq(); got != 1 {
						t.Fatalf("ack %d, want 1", got)
					}
				}
				if got := w.text(t, tc.state, cmd); got != "failed runtime_failed" {
					t.Errorf("stored %q, want failed runtime_failed", got)
				}
				wantUnknownCodes(t, w.p, w.d.NodeID, in, newerCode)
			})
		}
	}
}

// Task: TASK-0674 AC-02
func TestMigrationWithAnUnknownErrorCodeStays(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"Hello", "ResourceReport"} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			w := newServersWorld(t, 1)
			migrations := []*daemonv1.MigrationStatus{{ServerId: w.srvs[0], Phase: daemonv1.MigrationPhase_MIGRATION_PHASE_FAILED, ErrorCode: newerCode, UpdatedAt: timestamppb.Now()}}
			if in == "Hello" {
				w.helloWith(t, func(r *daemonv1.HelloRequest) { r.Migrations = migrations })
			} else if err := w.process(w.p.App.NodeLink, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: &daemonv1.ResourceReport{
				SampledAt: timestamppb.New(w.p.Clock.Now()), Epoch: w.d.Epoch, Migrations: migrations,
				Node: &daemonv1.NodeResources{MemoryAvailableBytes: 1 << 30, DataCapacityBytes: 10 << 30, DataFreeBytes: 6 << 30, DataCommittedBytes: 1 << 30},
			}}}); err != nil {
				t.Fatalf("report closes the stream: %v\n%s", err, w.p.Logs.String())
			}
			if got := w.text(t, `SELECT storage_migration::text FROM servers.servers WHERE id = $1`, w.srvs[0]); !strings.Contains(got, `"runtime_failed"`) || strings.Contains(got, newerCode) {
				t.Errorf("stored %s", got)
			}
			wantUnknownCodes(t, w.p, w.d.NodeID, in, newerCode)
		})
	}
}

// What cannot be a code is refused as before (S-07), and never logged.
// Task: TASK-0674 AC-02
func TestResultWithAMalformedErrorCodeIsRefused(t *testing.T) {
	t.Parallel()
	w := newServersWorld(t, 1)
	for name, code := range map[string]string{"none": "", "markup": "<script>", "upper case": "Internal", "over-long": strings.Repeat("a", 65), "a line break": "internal\nraw"} {
		res := paneltest.ResultMsg(w.creates[0], "internal")
		res.ErrorCode = code
		if err := w.process(w.p.App.NodeLink, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}}); err == nil {
			t.Errorf("%s: the panel took %q", name, code)
		}
	}
	if st, _ := w.p.Command(w.creates[0]); st == "failed" || st == "succeeded" {
		t.Errorf("command is %s, want open", st)
	}
	if got := unknownCodeWarnings(t, w.p); len(got) != 0 {
		t.Errorf("summaries %+v, want none", got)
	}
}

// The log gets one line per node and interval with a bounded number of codes,
// whatever a node sends (S-07).
// Task: TASK-0674 AC-02
func TestUnknownErrorCodesAreLoggedOncePerInterval(t *testing.T) {
	t.Parallel()
	w := newServersWorld(t, 0)
	send := func(codes int) {
		t.Helper()
		w.helloWith(t, func(r *daemonv1.HelloRequest) {
			for i := range codes {
				cmd := ids.New(ids.Command)
				r.Commands = append(r.Commands, &daemonv1.CommandStatus{CommandId: cmd, Result: paneltest.ResultMsg(cmd, fmt.Sprintf("newer_%03d", i))})
			}
		})
	}
	send(100)
	send(1)
	w.p.Clock.Advance(time.Minute)
	send(1)
	got := unknownCodeWarnings(t, w.p)
	if len(got) != 2 || len(got[0].Codes) != 16 || got[0].Suppressed != 0 || !slices.Equal(got[1].Codes, []string{"newer_000"}) || got[1].Suppressed != 1 {
		t.Errorf("summaries %+v, want 16 codes, then one with one suppressed", got)
	}
}
