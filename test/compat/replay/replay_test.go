package replay_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/test/compat/record"
	"github.com/halvo/halvo/test/compat/redact"
)

type object = map[string]any

// setup creates the locations, the nodes and their allocations as the recorder
// does before it starts the node (record.Runner.Record).
func setup(d record.Dialect) []*record.Step {
	create := func(id, name, path string, body object, save map[string]string) *record.Step {
		return &record.Step{ID: id, Case: name, Key: "app", Method: http.MethodPost, Path: "application/" + path, Body: body, Save: save}
	}
	read := func(path string, save map[string]string) *record.Step {
		return &record.Step{ID: "A16", Key: "app", Method: http.MethodGet, Path: "application/" + path, Save: save}
	}
	node := func(name, tag string) object {
		out := object{"name": name, "fqdn": name + "." + d.String() + ".example.com", "scheme": "http", "behind_proxy": false, "public": true,
			"memory": 4096, "memory_overallocate": 0, "disk": 20480, "disk_overallocate": 0, "upload_size": 100, "daemon_sftp": 2022, "daemon_listen": 8080}
		if d == record.Pterodactyl {
			out["location_id"] = record.Ref("loc_" + tag)
			return out
		}
		out["cpu"], out["cpu_overallocate"], out["daemon_connect"], out["tags"] = 400, 0, 8080, []any{tag}
		return out
	}
	id := func(name string) map[string]string { return map[string]string{name: "attributes.id"} }
	ports := func(names map[string]string) map[string]string {
		out := map[string]string{}
		for name, port := range names {
			out[name] = "data.port=" + port + ".attributes.id"
		}
		return out
	}
	var out []*record.Step
	address := "192.0.2.20"
	if d == record.Pterodactyl {
		address = "192.0.2.10"
		out = append(out,
			create("A21", "create", "locations", object{"short": "fra", "long": "Frankfurt"}, id("loc_fra")),
			create("A21", "", "locations", object{"short": "nyc", "long": "New York"}, id("loc_nyc")))
	}
	return append(out,
		create("A13", "create", "nodes", node("node1", "fra"), id("node1")),
		create("A13", "", "nodes", node("node2", "nyc"), id("node2")),
		create("A17", "create", "nodes/{node1}/allocations", object{"ip": address, "alias": "play.example.com", "ports": []any{"25565-25574", "25580"}}, nil),
		create("A17", "", "nodes/{node2}/allocations", object{"ip": "192.0.2.11", "ports": []any{"25565-25569"}}, nil),
		read("nodes/{node1}/allocations", ports(map[string]string{"alloc_a": "25565", "alloc_b": "25566", "alloc_c": "25567", "alloc_d": "25568", "alloc_e": "25569",
			"alloc_free": "25580", "alloc_spare": "25574"})),
		read("nodes/{node2}/allocations", ports(map[string]string{"alloc_n2": "25565", "alloc_n2b": "25566"})),
	)
}

// Every recorded request, sent to Halvo with a key of the dialect, gets the
// recorded answer or one that differs where differences_test.go says so.
//
// Task: TASK-0532 AC-01 (SPEC-0016 AC-13)
func TestReplay(t *testing.T) {
	t.Parallel()
	for _, d := range record.Dialects {
		t.Run(d.String(), func(t *testing.T) {
			t.Parallel()
			raw, out := t.TempDir(), t.TempDir()
			if keep := os.Getenv("HALVO_REPLAY_OUT"); keep != "" {
				out = keep // the answers of Halvo, to look at them
			}
			w := newWorld(t, d, raw)
			// The errors of the steps are in the log, see log.Write.
			_ = w.runner.Run(t.Context(), append(record.Seed(d), setup(d)...))
			if t.Failed() {
				t.FailNow() // everything else would follow from it
			}
			_ = w.runner.Run(t.Context(), record.Cases(d))
			if _, err := redact.Dir(filepath.Join(raw, d.Dir()), filepath.Join(out, d.Dir())); err != nil {
				t.Fatal(err)
			}
			var without []string
			if w.filesURL == "" {
				without = nodeRoutes
				t.Logf("not replayed here, but on Linux and with -tags halvo_e2e: %v", without)
			}
			compare(t, d, without, filepath.Join("..", "testdata", d.Dir()), filepath.Join(out, d.Dir()))
		})
	}
}
