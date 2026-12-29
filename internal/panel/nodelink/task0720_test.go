package nodelink_test

import (
	"net/http"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A node repeats the result of an installation for days. It replaces a lost one.
// After that it changes nothing, also not when the server is installed again.
//
// Task: TASK-0720 AC-01, AC-02
func TestRepeatedInstallationResult(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("admin", true)
	admin := p.Login(root)
	d := p.EnrollNode("node")
	d.MustHello(t)
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: admin, Body: map[string]any{
		"name": "server", "node_id": d.NodeID, "egg": "egg_id", "egg_id": p.CreateEgg(root, paneltest.EggDefinition()).ID,
		"limits":    map[string]int{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 2048},
		"variables": []any{map[string]any{"env_name": "SECRET_TOKEN", "value": "x"}},
	}})
	var created struct {
		ID          string `json:"id"`
		LastCommand struct {
			ID string `json:"id"`
		} `json:"last_command"`
	}
	if res.JSON(t, &created); res.Status != http.StatusCreated {
		t.Fatal(res.Status, string(res.Body))
	}
	server, create := created.ID, created.LastCommand.ID
	process := func(message *daemonv1.ConnectRequest) {
		t.Helper()
		if _, err := p.App.NodeLink.Process(t.Context(), d.NodeID, epoch(d), message); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (command, state string) {
		t.Helper()
		if err := p.Pool.QueryRow(t.Context(), "SELECT install_command_id, install_state FROM servers.servers WHERE id = $1", server).Scan(&command, &state); err != nil {
			t.Fatal(err)
		}
		return command, state
	}
	hello := func(command string) {
		t.Helper()
		exit := int32(0)
		res := paneltest.ResultMsg(command, "")
		res.Install = &daemonv1.InstallOutcome{ExitCode: &exit, LogTail: []string{"done"}}
		if _, err := d.Hello([]*daemonv1.ServerObservation{{ServerId: server, ObservedGeneration: 1, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}},
			[]*daemonv1.CommandStatus{{CommandId: command, Result: res}}); err != nil {
			t.Fatal(err)
		}
	}
	process(paneltest.Accepted(create, p.Clock.Now().Add(time.Minute)))
	process(paneltest.Result(create, ""))
	first, _ := state()
	process(paneltest.Accepted(first, p.Clock.Now().Add(time.Minute)))
	p.Clock.Advance(3 * time.Hour)
	if err := p.App.Servers.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, code := p.Command(first); code == nil || *code != "command_lost" {
		t.Fatal("setup: the installation is not lost", code)
	}

	hello(first)
	if command, got := state(); command != first || got != "succeeded" {
		t.Fatalf("after the late result: %s", got)
	}
	unchanged := func(when string) {
		t.Helper()
		before := p.Snapshot()
		p.Clock.Advance(time.Hour)
		hello(first)
		if after := p.Snapshot(); after != before {
			t.Errorf("%s: a repeated result changed\n%s\nto\n%s", when, before, after)
		}
	}
	unchanged("installed")
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + server + "/reinstall", Cookie: p.Login(root)}); res.Status != http.StatusAccepted {
		t.Fatal(res.Status, string(res.Body))
	}
	second, got := state()
	if second == first || got == "succeeded" {
		t.Fatal("setup: not installed again", got)
	}
	unchanged("while it is installed again")
}
