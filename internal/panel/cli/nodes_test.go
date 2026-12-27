package cli_test

import (
	"bytes"
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

func nodeCLI(t *testing.T, p *paneltest.Panel) func(args ...string) (int, string, string) {
	t.Helper()
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath, config.EnvPublicURL: p.PublicURL.String()}
	return func(args ...string) (int, string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		code := cli.Main(context.Background(), args, cli.IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
			Env: func(k string) string { return env[k] }, Clock: p.Clock})
		return code, out.String(), errOut.String()
	}
}

// The JSON schema is stable for scripts: a renamed or removed field changes
// the golden file.
//
// Task: TASK-0537 AC-03
func TestNodeListJSON(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	run := nodeCLI(t, p)
	if code, out, errOut := run("nodes", "list", "--json", "--dev"); code != 0 || out != "{\n  \"nodes\": []\n}\n" {
		t.Fatalf("no nodes: %d %q %s", code, out, errOut)
	}
	d := p.EnrollNode("eins")
	d.MustHello(t)
	p.Clock.Advance(time.Second) // the list is ordered by ID, so by time
	never, _ := p.CreateNode("zwei")
	if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET public_url = 'https://' || name || '.example.test', public = (id = $1)`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	fixed := strings.NewReplacer(d.NodeID, "node_00000000000000000000000001", never, "node_00000000000000000000000002")
	want, err := os.ReadFile("testdata/node_list.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"node", "nodes"} {
		code, out, errOut := run(name, "list", "--json", "--dev")
		if out = fixed.Replace(out); code != 0 || out != string(want) {
			t.Fatalf("%s list --json: %d %s\ngot:\n%s\nwant:\n%s", name, code, errOut, out, want)
		}
	}
	if code, out, _ := run("node", "list", "--dev"); code != 0 || !strings.HasPrefix(out, "ID ") || strings.Contains(out, "{") {
		t.Fatalf("node list without --json: %d %s", code, out)
	}
}

// TASK-0537 AC-03: --node is repeatable, every server of every named node
// gets one line, and a bad node stops the run before the first command.
func TestServerPowerSeveralNodes(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	run := nodeCLI(t, p)
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	var nodes, servers []string
	for _, name := range []string{"a", "b", "c"} {
		d := p.EnrollNode(name)
		d.MustHello(t)
		id, _ := p.CreateServer(cookie, d.NodeID, root.ID)
		nodes, servers = append(nodes, d.NodeID), append(servers, id)
	}
	if _, err := p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline', install_state = 'succeeded'`); err != nil {
		t.Fatal(err)
	}
	queued := func() (ids []string) {
		t.Helper()
		if err := p.Pool.QueryRow(t.Context(), `SELECT coalesce(array_agg(server_id ORDER BY server_id), '{}') FROM servers.commands WHERE action = 'start'`).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	for _, bad := range [][]string{
		{"--node", nodes[0], "--node", "nope", "--all"},
		{"--node", nodes[0], "--node", "node_00000000000000000000000000", "--all"},
		{"--node", nodes[0], "--node", nodes[1], servers[0], servers[2]},
		{"--node", nodes[0], "--node", nodes[1]},
		{"--all"},
	} {
		if code, out, _ := run(append([]string{"server", "power", "--dev", "--action", "start"}, bad...)...); code == 0 || out != "" {
			t.Errorf("%v: %d %s", bad, code, out)
		}
	}
	if ids := queued(); len(ids) != 0 {
		t.Fatalf("a refused run queued commands for %v", ids)
	}
	code, out, errOut := run("servers", "power", "--dev", "--node", nodes[0], "--node", nodes[1], "--node", nodes[0], "--action", "start", "--all")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 || !strings.HasPrefix(lines[0], servers[0]+"\tqueued\tcmd_") || !strings.HasPrefix(lines[1], servers[1]+"\tqueued\tcmd_") {
		t.Fatalf("two nodes: %d %s %s", code, out, errOut)
	}
	want := slices.Sorted(slices.Values(servers[:2]))
	if ids := queued(); !slices.Equal(ids, want) {
		t.Fatalf("commands for %v, want %v", ids, want)
	}
}
