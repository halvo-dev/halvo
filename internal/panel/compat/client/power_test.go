package client_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// offline makes a node one that the panel has not heard of for a day.
const offline = `UPDATE infra.nodes SET last_seen_at = last_seen_at - interval '1 day' WHERE name = $1`

// The use of a server answers as recorded: while it runs, when it is offline,
// and when its node does not answer.
//
// Task: TASK-0530 AC-01
func TestResourcesAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.replay(t, "C20/offline", w.owner, nil) // and never reported

		w.exec(offline, "node2")
		w.replay(t, "C20/daemon-offline", w.owner, nil)
		w.exec(`UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, w.servers["Beta"])
		w.replay(t, "C20/suspended", w.owner, nil)

		recorded := object(w.recorded("C20/running").attributes()["resources"].(map[string]any))
		number := func(name string) uint64 { return uint64(recorded[name].(float64)) }
		disk := number("disk_bytes")
		w.running("Alpha")
		w.Clock.Advance(time.Duration(recorded["uptime"].(float64)) * time.Millisecond)
		w.report(0, &daemonv1.ServerResources{ServerId: w.servers["Alpha"], WindowSeconds: 10, MemoryCurrentBytes: number("memory_bytes"), DiskUsedBytes: &disk,
			DiskState: daemonv1.DiskState_DISK_STATE_OK, DiskSource: daemonv1.DiskSource_DISK_SOURCE_QUOTA,
			NetworkRxBytes: number("network_rx_bytes"), NetworkTxBytes: number("network_tx_bytes")})
		w.exec(`UPDATE infra.nodes SET last_seen_at = $1 WHERE name = 'node1'`, w.Clock.Now())
		w.replay(t, "C20/running", w.owner, nil)
	})
}

// running makes a server one whose container has just started.
func (w *world) running(server string) {
	w.t.Helper()
	w.exec(`UPDATE servers.servers SET runtime_state = 'running', applied_resources = jsonb_build_object('container_running', true, 'container_started_at', $2::timestamptz)
		WHERE id = $1`, w.servers[server], w.Clock.Now())
}

// The units of a sample, and what a server uses in the states between.
//
// Task: TASK-0530 AC-01
func TestResourcesOfAServer(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		disk, path := uint64(5<<20), w.path("Alpha")+"/resources"
		sample := &daemonv1.ServerResources{ServerId: w.servers["Alpha"], WindowSeconds: 10, CpuUsagePermille: 1250, MemoryCurrentBytes: 64 << 20, DiskUsedBytes: &disk,
			DiskState: daemonv1.DiskState_DISK_STATE_OK, DiskSource: daemonv1.DiskSource_DISK_SOURCE_QUOTA, NetworkRxBytes: 10, NetworkTxBytes: 20}
		w.running("Alpha")
		w.Clock.Advance(5 * time.Second)
		w.report(0, sample)
		read := func() (string, map[string]any) {
			stats := w.get(t, w.owner, path).attributes()
			use := stats["resources"].(map[string]any)
			delete(use, "disk_io_read_bytes")
			delete(use, "disk_io_write_bytes")
			return stats.text("current_state"), use
		}
		use := func(cpu, memory, rx, tx, uptime float64) map[string]any {
			return map[string]any{"cpu_absolute": cpu, "memory_bytes": memory, "disk_bytes": float64(disk), "network_rx_bytes": rx, "network_tx_bytes": tx, "uptime": uptime}
		}
		for _, c := range []struct {
			native, state string
			want          map[string]any
		}{
			{"running", "running", use(125, 64<<20, 10, 20, 5000)}, {"starting", "starting", use(125, 64<<20, 10, 20, 5000)}, {"stopping", "stopping", use(125, 64<<20, 10, 20, 5000)},
			// Without a container the last sample says only what is on the disk.
			{"offline", "offline", use(0, 0, 0, 0, 0)}, {"unknown", "offline", use(0, 0, 0, 0, 0)},
		} {
			w.exec(`UPDATE servers.servers SET runtime_state = $2 WHERE id = $1`, w.servers["Alpha"], c.native)
			state, got := read()
			if state != c.state {
				t.Errorf("%s: state %s, want %s", c.native, state, c.state)
			}
			compare(t, c.native, "", got, c.want)
		}

		// The container started again after the sample: its use is not known.
		w.Clock.Advance(time.Second)
		w.running("Alpha")
		w.Clock.Advance(2 * time.Second)
		_, got := read()
		compare(t, "after a restart", "", got, use(0, 0, 0, 0, 2000))
	})
}

// The states in which a server or its node cannot do what is asked, on the
// routes for its use, its power and its console.
//
// Task: TASK-0530 AC-01
func TestServersThatCannotAnswer(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		alpha := w.servers["Alpha"]
		w.running("Alpha")
		for _, c := range []struct{ name, set, unset string }{
			{"suspended", `UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, `UPDATE servers.servers SET suspended_at = NULL WHERE id = $1`},
			{"in transfer", insertTransfer, `DELETE FROM servers.transfers WHERE server_id = $1`},
			{"installing", `UPDATE servers.servers SET install_state = 'running' WHERE id = $1`, `UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1`},
			{"restoring", `UPDATE servers.servers SET restore_state = 'running' WHERE id = $1`, `UPDATE servers.servers SET restore_state = NULL WHERE id = $1`},
			{"node in maintenance", `UPDATE infra.nodes SET maintenance_mode = true WHERE id = (SELECT node_id FROM servers.servers WHERE id = $1)`,
				`UPDATE infra.nodes SET maintenance_mode = false WHERE id = (SELECT node_id FROM servers.servers WHERE id = $1)`},
		} {
			w.exec(c.set, alpha)
			for route, body := range serverRoutes {
				method, path, _ := strings.Cut(route, " ")
				if path == "" {
					continue // the details answer in every state
				}
				for _, u := range []paneltest.User{w.owner, w.member} {
					refused(t, c.name+": "+route+" of "+u.Username, w.send(t, u, method, w.path("Alpha")+path, body), http.StatusConflict, "ServerStateConflictException", "")
				}
			}
			w.exec(c.unset, alpha)
		}

		w.exec(offline, "node1")
		status, code := http.StatusGatewayTimeout, "DaemonConnectionException"
		if d == compat.Pelican {
			status, code = http.StatusInternalServerError, "HttpException"
		}
		for route, body := range serverRoutes {
			method, path, _ := strings.Cut(route, " ")
			if method != http.MethodPost {
				continue
			}
			refused(t, "node offline: "+route, w.send(t, w.owner, method, w.path("Alpha")+path, body), status, code, "")
		}
		if n := w.count(`SELECT count(*) FROM servers.commands WHERE action <> 'create'`); n != 0 {
			t.Errorf("%d commands for the node", n)
		}
	})
}

// Power and a line for the console answer as recorded, reach the node and are
// recorded as what the key did. The line itself is in no event and no log.
//
// Task: TASK-0530 AC-01
func TestPowerAndCommandAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{Workers: 2})
		alpha := w.servers["Alpha"]
		w.replay(t, "C22/malformed-json", w.owner, nil)
		w.replay(t, "C23/validation", w.owner, nil)
		refused(t, "a server that does not run", w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/command", map[string]string{"command": "hello"}),
			http.StatusBadGateway, "HttpException", "Server must be online in order to send commands.")
		w.exec(offline, "node2")
		w.replay(t, "C23/daemon-offline", w.owner, func(want object) {
			if d == compat.Pelican { // it names a class of its own (errors.yaml)
				want["errors"].([]any)[0].(map[string]any)["code"] = "HttpException"
			}
		})

		stream := w.nodes[0].Connect(t)
		paneltest.Eventually(t, 20*time.Second, "the node is connected", func() bool {
			return w.App.Registry.(*nodelink.MemRegistry).Connected(w.nodes[0].NodeID)
		})
		// next is the next command for Alpha; the servers were created too.
		next := func() *daemonv1.Command {
			for {
				m, err := stream.NextIgnoringNodeSettings(t)
				w.must(err)
				if c := m.GetCommand(); c != nil && c.GetCreateServer() == nil {
					return c
				}
			}
		}
		for _, c := range []struct {
			signal string
			event  genactivity.Name
			is     func(*daemonv1.Command) bool
		}{
			{"start", genactivity.ServerPowerStart, func(c *daemonv1.Command) bool { return c.GetStartServer().GetServerId() == alpha }},
			{"stop", genactivity.ServerPowerStop, func(c *daemonv1.Command) bool { return c.GetStopServer().GetServerId() == alpha }},
			{"restart", genactivity.ServerPowerRestart, func(c *daemonv1.Command) bool { return c.GetRestartServer().GetServerId() == alpha }},
			{"kill", genactivity.ServerPowerKill, func(c *daemonv1.Command) bool { return c.GetKillServer().GetServerId() == alpha }},
		} {
			w.replay(t, "C23/"+c.signal, w.owner, nil)
			cmd := next()
			if !c.is(cmd) {
				t.Errorf("%s: %v", c.signal, cmd)
			}
			activitytest.AssertOne(t, w.Pool, c.event, activitytest.Server(alpha), activitytest.Actor(genactivity.APIKeyActor, w.keyIDs["owner"]))
			w.must(stream.Send(paneltest.Result(cmd.GetCommandId(), "")))
			paneltest.Eventually(t, 20*time.Second, "the command has ended", func() bool {
				status, _ := w.Command(cmd.GetCommandId())
				return status == "succeeded"
			})
		}

		w.running("Alpha")
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			w.replay(t, "C22/send", w.owner, nil)
		}()
		cmd := next()
		if line := cmd.GetSendConsoleCommand(); line.GetServerId() != alpha || line.GetCommand() != "hello" {
			t.Errorf("command %v", cmd)
		}
		select {
		case <-answered:
			t.Error("answered before the node has written the line")
		default:
		}
		result := paneltest.ResultMsg(cmd.GetCommandId(), "")
		result.Console = &daemonv1.ConsoleCommandOutcome{State: daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN, BytesWritten: 6}
		w.must(stream.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}))
		paneltest.Wait(t, answered)
		event := activitytest.AssertOne(t, w.Pool, genactivity.ServerConsoleCommand, activitytest.Server(alpha), activitytest.Actor(genactivity.APIKeyActor, w.keyIDs["owner"]))
		if strings.Contains(event.Raw, "hello") {
			t.Errorf("the event has the line: %s", event.Raw)
		}
	})
}

// A line that the console does not accept is refused with the name of the
// field that the client sent.
//
// Task: TASK-0530 AC-01
func TestCommandLines(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.running("Alpha")
		for name, body := range map[string]any{
			"none": map[string]any{}, "null": map[string]any{"command": nil}, "empty": map[string]any{"command": ""}, "a list": map[string]any{"command": []string{"a"}},
			"two lines": map[string]any{"command": "say a\nstop"}, "a control character": map[string]any{"command": "say \u001b[2J"},
			"too long": map[string]any{"command": strings.Repeat("a", 1<<14)},
		} {
			res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/command", body)
			var got struct {
				Errors []struct {
					Meta struct {
						Field string `json:"source_field"`
					}
				}
			}
			if res.JSON(t, &got); res.Status != http.StatusUnprocessableEntity || len(got.Errors) != 1 || got.Errors[0].Meta.Field != "command" {
				t.Errorf("%s: %d %s", name, res.Status, res.Body)
			}
		}
		if kinds := w.count(`SELECT count(*) FROM servers.commands WHERE action <> 'create'`); kinds != 0 {
			t.Errorf("%d commands", kinds)
		}
	})
}
