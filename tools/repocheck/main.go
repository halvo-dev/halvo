// Command repocheck enforces repository rules from AGENTS.md that linters do
// not cover: module import boundaries, valid task files, credentials in log
// calls (S-13), no HTTP transport in the SPA outside the generated client
// (webfetch, parity D3-01), that a pull request only touches the paths its task file
// allows and adds only the dependencies it lists, and that no public file
// links to a private path or names an internal host (public, TASK-0324).
//
// Task files are internal notes: tasks and scope read the task directory at the root,
// else under $HALVO_INTERNAL_DIR (default internal-notes). Without either
// they fail (exit 1), except in the public export, which carries the marker
// .halvo-public (scripts/split/export.sh): there they print "internal notes
// not present: ... skipped" and exit 0 (TASK-0335).
//
// Usage:
//
//	repocheck imports
//	repocheck tasks
//	repocheck secrets [packages]
//	repocheck webfetch
//	repocheck scope -title "TASK-0042: ..." [-base-gomod old.mod] [-base-toolchain-mod old.mod] < changed-files.txt
//	repocheck s16review < pull-request-evidence.json
//	repocheck public [-private scripts/split/private-paths.txt] [-require-hosts]
//
// It uses only the standard library and the go command (go list, go mod
// edit) so that it runs before any dependency is downloaded.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/halvo/halvo/tools/internal/notes"
)

const module = "github.com/halvo/halvo"

func main() { os.Exit(command(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

// command runs one subcommand in the current directory and returns the exit
// status: 0 clean (or skipped in public mode), 1 problems, 2 usage or error.
func command(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		return usage(stderr)
	}
	var problems []string
	var err error
	switch args[0] {
	case "imports":
		problems, err = checkImports(".", module)
	case "tasks":
		dir, ok := notes.Resolve(".", "tasks")
		if !ok {
			return notes.Missing(stdout, stderr, ".", "repocheck tasks")
		}
		_, problems, err = loadTasks(dir)
		problems = append(problems, markerInPrivateRepo(".", dir)...)
	case "secrets":
		patterns := args[1:]
		if len(patterns) == 0 {
			patterns = []string{"./..."}
		}
		problems, err = checkSecrets(".", patterns)
	case "webfetch":
		problems, err = checkWebFetch(".")
	case "scope":
		dir, ok := notes.Resolve(".", "tasks")
		if !ok {
			// Even the public export refuses a change to the marker itself:
			// adding it is what turns this check into a skip.
			changed, rerr := readChanged(stdin)
			if rerr != nil {
				_, _ = fmt.Fprintln(stderr, "repocheck:", rerr)
				return 2
			}
			if p := markerChanged(changed); len(p) > 0 {
				_, _ = fmt.Fprintln(stderr, p[0])
				return 1
			}
			return notes.Missing(stdout, stderr, ".", "repocheck scope")
		}
		problems, err = runScope(dir, args[1:], stdin)
	case "s16review":
		if len(args) != 1 {
			return usage(stderr)
		}
		problems, err = runS16Review(stdin)
	case "public":
		problems, err = checkPublic(".", args[1:], stdout)
	default:
		return usage(stderr)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "repocheck:", err)
		return 2
	}
	for _, p := range problems {
		_, _ = fmt.Fprintln(stderr, p)
	}
	if len(problems) > 0 {
		_, _ = fmt.Fprintf(stderr, "repocheck %s: %d problem(s)\n", args[0], len(problems))
		return 1
	}
	return 0
}

func runScope(tasksDir string, args []string, stdin io.Reader) ([]string, error) {
	fs := flag.NewFlagSet("scope", flag.ExitOnError)
	title := fs.String("title", "", "pull request title, must start with a task ID")
	baseGoMod := fs.String("base-gomod", "", "go.mod of the base branch, to detect new dependencies")
	baseToolchainMod := fs.String("base-toolchain-mod", "", "tools/gen/toolchain.mod of the base branch, to detect new tool dependencies")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	id, ok := taskIDFromTitle(*title)
	if !ok {
		return []string{fmt.Sprintf("PR title %q must start with \"TASK-0000: \"", *title)}, nil
	}
	tasks, problems, err := loadTasks(tasksDir)
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		return problems, nil
	}
	t, found := tasks[id]
	if !found {
		return []string{fmt.Sprintf("no task file for %s in tasks/", id)}, nil
	}
	changed, err := readChanged(stdin)
	if err != nil {
		return nil, err
	}
	problems = append(checkScope(t, changed), markerChanged(changed)...)
	for _, m := range []struct{ base, current string }{
		{*baseGoMod, "go.mod"},
		{*baseToolchainMod, toolchainMod},
	} {
		if m.base == "" {
			continue
		}
		oldMod, err := os.ReadFile(m.base)
		if err != nil {
			return nil, err
		}
		newMod, err := os.ReadFile(m.current)
		if err != nil {
			return nil, err
		}
		problems = append(problems, checkNewDependencies(t, m.current, string(oldMod), string(newMod))...)
	}
	return problems, nil
}

// readChanged reads the changed files, one per line.
func readChanged(stdin io.Reader) ([]string, error) {
	var changed []string
	sc := bufio.NewScanner(stdin)
	for sc.Scan() {
		if f := strings.TrimSpace(sc.Text()); f != "" {
			changed = append(changed, f)
		}
	}
	return changed, sc.Err()
}

// markerChanged reports a pull request that adds, changes or deletes the
// public-export marker: only scripts/split/export.sh writes it, never a
// pull request (TASK-0335).
func markerChanged(changed []string) []string {
	for _, f := range changed {
		if f == notes.PublicMarker {
			return []string{notes.PublicMarker + ": a pull request must not add, change or delete the public-export marker " +
				"(only scripts/split/export.sh writes it)"}
		}
	}
	return nil
}

// markerInPrivateRepo reports the public-export marker in a tree that holds
// the task files at its root: that is the private repository, where the
// marker would turn a later deletion of the task directory into a silent skip.
func markerInPrivateRepo(root, tasksDir string) []string {
	if tasksDir != "tasks" || !notes.Public(root) {
		return nil
	}
	return []string{notes.PublicMarker + ": the public-export marker must not be in the private repository " +
		"(only scripts/split/export.sh creates it in the public tree)"}
}

// toolchainMod is the module file of the code generation tools (ADR-0039).
const toolchainMod = "tools/gen/toolchain.mod"

func usage(stderr io.Writer) int {
	_, _ = fmt.Fprintln(stderr, "usage: repocheck imports | tasks | secrets [packages] | webfetch | scope -title TITLE [-base-gomod FILE] [-base-toolchain-mod FILE] < changed-files | s16review < pull-request-evidence.json | public [-private FILE] [-require-hosts]")
	return 2
}
