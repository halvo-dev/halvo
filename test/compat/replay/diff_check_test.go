package replay_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/test/compat/record"
)

// notes is a test that writes down what fails.
type notes struct {
	testing.TB
	errors []string
}

func (n *notes) Errorf(format string, args ...any) {
	n.errors = append(n.errors, fmt.Sprintf(format, args...))
}

func (n *notes) Logf(string, ...any) {}

// Whatever differs from a recording is reported, a listed difference that no
// answer has as well, and one of a route that the contract calls mapped. A
// route without a node is left out with its differences.
//
// Task: TASK-0532 AC-01 (SPEC-0016 AC-13)
func TestComparisonSeesEveryDifference(t *testing.T) {
	t.Parallel()
	const d = record.Pelican
	recorded := filepath.Join("..", "testdata", d.Dir())
	run := func(change func(dir *os.Root), without ...string) string {
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS(recorded)); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		change(root)
		if err := root.Close(); err != nil {
			t.Fatal(err)
		}
		n := &notes{TB: t}
		compare(n, d, without, recorded, dir)
		return strings.Join(n.errors, "\n")
	}
	replace := func(name, from, to string) func(*os.Root) {
		return func(dir *os.Root) {
			text, err := dir.ReadFile(name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(text), from) {
				t.Fatalf("%s has no %q", name, from)
			}
			if err := dir.WriteFile(name+".json", []byte(strings.Replace(string(text), from, to, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	same := run(func(*os.Root) {})
	if strings.Contains(same, "→") || !strings.Contains(same, "no answer has the difference") {
		t.Errorf("the recording itself:\n%s", same)
	}
	for _, c := range []struct {
		name   string
		change func(*os.Root)
		want   string
	}{
		{"another value", replace("A25/one", `"name": "Alpha"`, `"name": "Beta"`), "attributes.name: "},
		{"another type", replace("A25/one", `"memory": 128`, `"memory": "128"`), "limits.memory: "},
		{"a field less", replace("A25/one", `"suspended": false,`, ``), "attributes.suspended: "},
		{"a field more", replace("A25/one", `"suspended": false,`, `"suspended": false, "more": 1,`), "attributes.more: "},
		{"another status", replace("A25/one", `"status": 200`, `"status": 201`), ".response: "},
		{"no answer", func(dir *os.Root) {
			if err := dir.Remove("A25/one.json"); err != nil {
				t.Fatal(err)
			}
		}, "A25/one is not replayed"},
	} {
		if got := run(c.change); !strings.Contains(got, c.want) || strings.Contains(same, c.want) {
			t.Errorf("%s is not reported:\n%s", c.name, got)
		}
	}
	if got := run(func(*os.Root) {}, "A49"); strings.Contains(got, `"A49/*"`) || !strings.Contains(got, `"A92/test"`) {
		t.Errorf("without A49:\n%s", got)
	}
	// A route that is mapped has no difference of its own.
	for _, r := range compat.Routes() {
		if r.ID == "A68" && r.Mapping != compat.Mapped {
			t.Fatal("A68 is not mapped any more, take another route")
		}
	}
	n := &notes{TB: t}
	list := []difference{{cases: "A68/delete", at: "status", reason: "none"}}
	if left := unexpectedIn(n, list, d, nil, []change{{"A68/delete", ".response.status", "204", "200"}}); len(left) != 0 || len(n.errors) != 1 || !strings.Contains(n.errors[0], "without a difference in the contract") {
		t.Errorf("a mapped route: %v, %v", left, n.errors)
	}
}
