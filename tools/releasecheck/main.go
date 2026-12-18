// Command releasecheck aggregates SPEC-0015's release criteria without
// signing, tagging, uploading, publishing, or granting the final release go.
//
// The release checklist, the parity coverage table, the task files and the
// release evidence are internal notes (TASK-0324): each is read at the
// repository root, else under $HALVO_INTERNAL_DIR (default internal-notes).
// Without the release checklist the command fails (exit 1), except in the
// public export (marker .halvo-public, scripts/split/export.sh), where it
// prints "internal notes not present: releasecheck skipped" and exits 0
// (TASK-0335).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/tools/internal/notes"
)

type config struct {
	root, results, freshVM, version string
	timeout                         time.Duration
	// now, fetch and keys judge the published channel indexes (TASK-0516
	// AC-03); tests inject them, main uses the clock, the network and the
	// built-in release keys.
	now   func() time.Time
	fetch fetcher
	keys  []release.PublicKey
}

type runner func(string, ...string) (string, error)

func main() { os.Exit(command(os.Args[1:], os.Stdout, os.Stderr)) }

func command(args []string, out, stderr io.Writer) int {
	c := config{root: ".", version: "1.0.0-rc.1", timeout: 30 * time.Minute, now: time.Now, fetch: httpFetch, keys: release.BuiltinKeys[:]}
	f := flag.NewFlagSet("releasecheck", flag.ContinueOnError)
	f.SetOutput(stderr)
	f.StringVar(&c.root, "root", c.root, "repository root")
	f.StringVar(&c.results, "results", "", "downloaded CI artifacts for HEAD, with commit.txt")
	f.StringVar(&c.freshVM, "fresh-vm", "", "TASK-0119 report.md, with sibling commit.txt for HEAD")
	f.StringVar(&c.version, "version", c.version, "unsigned candidate version")
	f.DurationVar(&c.timeout, "timeout", c.timeout, "timeout for each fixed command")
	if err := f.Parse(args); err != nil || f.NArg() != 0 || c.timeout <= 0 {
		return 2
	}
	if _, ok := releaseProfile(c.version); !ok {
		_, _ = fmt.Fprintln(stderr, "releasecheck: version must be X.Y.Z, X.Y.Z-rc.N or X.Y.Z-beta.N (N at least 1, no leading zero), without a leading v or build metadata")
		return 2
	}
	if _, ok := notes.Resolve(c.root, checklistPath); !ok {
		return notes.Missing(out, stderr, c.root, "releasecheck")
	}
	run := func(name string, args ...string) (string, error) {
		_, _ = fmt.Fprintln(stderr, "checking:", name, strings.Join(args, " "))
		ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
		defer cancel()
		var cmd *exec.Cmd
		switch name {
		case "go":
			cmd = exec.CommandContext(ctx, "go")
		case "git":
			cmd = exec.CommandContext(ctx, "git")
		case "task":
			cmd = exec.CommandContext(ctx, "task")
		default:
			return "", fmt.Errorf("unapproved executable %q", name)
		}
		cmd.Args = append(cmd.Args, args...)
		configureProcess(cmd)
		cmd.Dir = c.root
		b, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		code := 0
		if err != nil {
			code = -1
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			}
		}
		_, _ = fmt.Fprintf(stderr, "completed: %s %s (exit %d)\n", name, strings.Join(args, " "), code)
		return string(b), err
	}
	return printReport(out, evaluate(c, run))
}

type criterion struct {
	id       int
	title    string
	problems []string
	// notes are printed under the criterion but never fail it (a
	// "warning: " or "note: " line).
	notes []string
}

func (c *criterion) require(err error) {
	if err != nil {
		c.problems = append(c.problems, err.Error())
	}
}

func printReport(out io.Writer, rows []criterion) int {
	var failing []string
	for _, r := range rows {
		state := "PASS"
		if len(r.problems) > 0 {
			state = "FAIL"
			failing = append(failing, fmt.Sprint(r.id))
		}
		_, _ = fmt.Fprintf(out, "%s (%d) %s\n", state, r.id, r.title)
		for _, p := range r.problems {
			_, _ = fmt.Fprintf(out, "  %s\n", p)
		}
		for _, n := range r.notes {
			_, _ = fmt.Fprintf(out, "  %s\n", n)
		}
	}
	if len(failing) > 0 {
		_, _ = fmt.Fprintf(out, "Verdict: failing criteria: %s\n", strings.Join(failing, ", "))
		return 1
	}
	_, _ = fmt.Fprintln(out, "Verdict: ready for Jonas's decision")
	return 0
}
