package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// tapReporter is the node --test reporter that writes TAP with every
// test's location (node's own TAP reporter prints it only for failures).
//
//go:embed tap-reporter.mjs
var tapReporter []byte

// ResultsDirEnv names the directory `accheck run` records results in. CI
// sets it; without it `accheck run` only runs the command unchanged.
const ResultsDirEnv = "AC_RESULTS_DIR"

// runCommand is `accheck run`: it runs a test command and, with
// AC_RESULTS_DIR set, records the outcome of every test as
// $AC_RESULTS_DIR/<name>.tsv (SPEC-0015 D15). It reads the runner's
// machine-readable output (go test -json, the Playwright and Vitest JSON
// reporters, node --test and bats TAP); the raw reports stay out of the results
// directory, so no test output (which may quote secrets) is uploaded. The
// exit status is the command's.
func runCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("accheck run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("name", "", "results file name (without .tsv)")
	format := fs.String("format", "", "gotest, playwright, vitest, node-tap or bats-tap")
	dir := fs.String("C", "", "run the command in this directory")
	reporter := fs.String("reporter", "", "playwright: the configured reporters to keep (comma-separated)")
	root := fs.String("root", ".", "repository root (makes reported paths repo-relative)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	argv := fs.Args()
	if len(argv) == 0 || *name == "" || strings.ContainsAny(*name, `/\`) {
		_, _ = fmt.Fprintln(stderr, "usage: accheck run -name NAME -format gotest|playwright|vitest|node-tap|bats-tap [-C DIR] [-reporter R] -- COMMAND...")
		return 2
	}
	switch *format {
	case "gotest", "playwright", "vitest", "node-tap", "bats-tap":
	default:
		_, _ = fmt.Fprintf(stderr, "accheck run: unknown format %q\n", *format)
		return 2
	}
	out := os.Getenv(ResultsDirEnv)
	if out == "" {
		return execute(argv, *dir, nil, stdout, stderr, nil)
	}
	if err := os.MkdirAll(out, 0o755); err != nil { //nolint:gosec // results directory, no secrets
		_, _ = fmt.Fprintf(stderr, "accheck run: %v\n", err)
		return 2
	}
	tmp, err := os.MkdirTemp("", "accheck-run-")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "accheck run: %v\n", err)
		return 2
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	raw := filepath.Join(tmp, "report")
	abs := pathMapper(*root)

	var env []string
	var results []Result
	var readErr error
	code := 0
	switch *format {
	case "gotest":
		argv, err = insertAfter(argv, isGoTestVerb, "-json")
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "accheck run: %v\n", err)
			return 2
		}
		col := &goCollector{final: map[[2]string]Status{}}
		code = execute(argv, *dir, nil, nil, stderr, func(r io.Reader) {
			readErr = condenseGoTest(r, stdout, col)
		})
		results = col.results()
	case "playwright":
		reporters := "json"
		if *reporter != "" {
			reporters = *reporter + ",json"
		}
		argv = append(argv, "--reporter="+reporters)
		env = []string{"PLAYWRIGHT_JSON_OUTPUT_FILE=" + raw}
		code = execute(argv, *dir, env, stdout, stderr, nil)
		results, readErr = readRawJSON(raw, abs)
	case "vitest":
		argv = append(argv, "--reporter=default", "--reporter=json", "--outputFile.json="+raw, "--includeTaskLocation")
		code = execute(argv, *dir, nil, stdout, stderr, nil)
		results, readErr = readRawJSON(raw, abs)
	case "bats-tap":
		// The command prints bats TAP (`bats --tap`) on stdout, which also
		// reaches the log; bats TAP names no file, so results match bats
		// tests by title (TASK-0431).
		code = execute(argv, *dir, nil, nil, stderr, func(r io.Reader) {
			results, readErr = readTAP(io.TeeReader(r, stdout), abs)
		})
	case "node-tap":
		reporter := filepath.Join(tmp, "tap-reporter.mjs")
		if err := os.WriteFile(reporter, tapReporter, 0o600); err != nil {
			_, _ = fmt.Fprintf(stderr, "accheck run: %v\n", err)
			return 2
		}
		argv, err = insertAfter(argv, func(a []string, i int) bool { return a[i] == "--test" },
			"--test-reporter=spec", "--test-reporter-destination=stdout",
			"--test-reporter="+reporter, "--test-reporter-destination="+raw)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "accheck run: %v\n", err)
			return 2
		}
		code = execute(argv, *dir, nil, stdout, stderr, nil)
		if f, err := os.Open(raw); err == nil { //nolint:gosec // the wrapper's own temporary report
			results, readErr = readTAP(f, abs)
			_ = f.Close()
		} else {
			readErr = err
		}
	}
	if readErr != nil {
		_, _ = fmt.Fprintf(stderr, "accheck run: reading the %s results: %v\n", *format, readErr)
		if code == 0 {
			code = 1
		}
	}
	sortResults(results)
	if err := writeResults(out, *name, results); err != nil {
		_, _ = fmt.Fprintf(stderr, "accheck run: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

func readRawJSON(path string, abs func(string) string) ([]Result, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the wrapper's own temporary report
	if err != nil {
		return nil, fmt.Errorf("read report: %w", err)
	}
	return readJSONResults(data, abs)
}

// writeResults writes <name>.tsv, or <name>-2.tsv … when a run of the same
// name already wrote one in this job.
func writeResults(dir, name string, rs []Result) error {
	for n := 1; n < 100; n++ {
		file := name + ".tsv"
		if n > 1 {
			file = fmt.Sprintf("%s-%d.tsv", name, n)
		}
		f, err := os.OpenFile(filepath.Join(dir, file), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // results file, no secrets
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("write results: %w", err)
		}
		if err := writeTSV(f, rs); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("write results: %w", err)
		}
		return nil
	}
	return fmt.Errorf("write results: too many %s files", name)
}

func isGoTestVerb(a []string, i int) bool {
	if a[i] != "test" {
		return false
	}
	for j := 0; j < i; j++ {
		if a[j] == "go" || strings.HasSuffix(a[j], "/go") {
			return true
		}
	}
	return false
}

// insertAfter inserts extra after the first argument at that matches.
func insertAfter(argv []string, at func([]string, int) bool, extra ...string) ([]string, error) {
	for i := range argv {
		if at(argv, i) {
			out := append([]string{}, argv[:i+1]...)
			out = append(out, extra...)
			return append(out, argv[i+1:]...), nil
		}
	}
	return nil, fmt.Errorf("cannot find where to add %s in %q", strings.Join(extra, " "), strings.Join(argv, " "))
}

// execute runs argv with the given extra environment. With pipe set, the
// command's stdout goes to pipe instead of stdout.
func execute(argv []string, dir string, env []string, stdout, stderr io.Writer, pipe func(io.Reader)) int {
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...) //nolint:gosec // the test command of the Taskfile
	cmd.Dir = dir
	cmd.Stdin = os.Stdin
	cmd.Stderr = stderr
	// The test processes never see AC_RESULTS_DIR, so no test can drop its
	// own results file into the uploaded directory.
	cmd.Env = append(withoutEnv(os.Environ(), ResultsDirEnv), env...)
	var pr io.ReadCloser
	if pipe != nil {
		var err error
		pr, err = cmd.StdoutPipe()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "accheck run: %v\n", err)
			return 2
		}
	} else {
		cmd.Stdout = stdout
	}
	if err := cmd.Start(); err != nil {
		_, _ = fmt.Fprintf(stderr, "accheck run: %v\n", err)
		return 127
	}
	if pipe != nil {
		pipe(pr)
		_, _ = io.Copy(io.Discard, pr)
	}
	err := cmd.Wait()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		if c := exit.ExitCode(); c > 0 {
			return c
		}
		return 1
	default:
		_, _ = fmt.Fprintf(stderr, "accheck run: %v\n", err)
		return 1
	}
}

// goCollector keeps the final status of every test and subtest.
type goCollector struct {
	final map[[2]string]Status
	order [][2]string
}

func (c *goCollector) add(ev goEvent) {
	// Subtests are kept: a reference inside a subtest needs its result.
	if ev.Test == "" {
		return
	}
	var st Status
	switch ev.Action {
	case "pass":
		st = Pass
	case "fail":
		st = Fail
	case "skip":
		st = Skip
	default:
		return
	}
	key := [2]string{ev.Package, ev.Test}
	prev, seen := c.final[key]
	if !seen {
		c.order = append(c.order, key)
	}
	// A test that ran more than once (-count) passes only if every run passed.
	if !seen || prev == Pass {
		c.final[key] = st
	}
}

func (c *goCollector) results() []Result {
	out := make([]Result, 0, len(c.order))
	for _, k := range c.order {
		out = append(out, Result{Pkg: k[0], Test: k[1], Status: c.final[k]})
	}
	return out
}

// condenseGoTest prints go test -json as go test without -v would: the
// package lines, build output and the output of failing tests.
func condenseGoTest(r io.Reader, w io.Writer, col *goCollector) error {
	buf := map[[2]string]*bytes.Buffer{}
	// started keeps the order of the tests with buffered output per package.
	started := map[string][][2]string{}
	// done holds the tests whose "--- PASS" or "--- SKIP" line was seen but
	// whose result event test2json still defers (TASK-0227).
	done := map[[2]string]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	bw := bufio.NewWriter(w)
	defer func() { _ = bw.Flush() }()
	for sc.Scan() {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 || line[0] != '{' {
			_, _ = bw.Write(line)
			_ = bw.WriteByte('\n')
			continue
		}
		var ev goEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			_, _ = bw.Write(line)
			_ = bw.WriteByte('\n')
			continue
		}
		col.add(ev)
		key := [2]string{ev.Package, ev.Test}
		switch {
		case ev.Action == "build-output":
			_, _ = bw.WriteString(ev.Output)
		case ev.Action == "output" && ev.Test == "":
			if ev.Output != "PASS\n" {
				_, _ = bw.WriteString(ev.Output)
			}
		case ev.Action == "output" && done[key]:
			// A finished test prints nothing more. test2json attributes the
			// lines that follow its report to it until the next update, such
			// as go test's "signal: killed" for a binary that dies right
			// after; its deferred pass event would drop them with the buffer.
			_, _ = bw.WriteString(ev.Output)
		case ev.Action == "output":
			if reportsDone(ev) {
				done[key] = true
			}
			b := buf[key]
			if b == nil {
				b = &bytes.Buffer{}
				buf[key] = b
				started[ev.Package] = append(started[ev.Package], key)
			}
			b.WriteString(ev.Output)
		case ev.Action == "fail" && ev.Test != "":
			if b := buf[key]; b != nil {
				_, _ = bw.Write(b.Bytes())
			}
			delete(buf, key)
			delete(done, key)
		case ev.Action == "pass" || ev.Action == "skip":
			delete(buf, key)
			delete(done, key)
		}
		if ev.Test == "" && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip") {
			// A test binary that dies (a panic outside a test, a timeout, an
			// OOM kill) leaves its running tests without a result; test2json
			// attributes the cause, such as "signal: killed", to the test it
			// last saw.
			var unfinished []string
			for _, k := range started[ev.Package] {
				if b := buf[k]; b != nil && ev.Action == "fail" {
					_, _ = bw.Write(b.Bytes())
					unfinished = append(unfinished, k[1])
				}
				delete(buf, k)
				delete(done, k)
			}
			delete(started, ev.Package)
			if len(unfinished) > 0 {
				tests := "tests"
				if len(unfinished) == 1 {
					tests = "test"
				}
				_, _ = fmt.Fprintf(bw, "accheck run: %s: the test binary ended with %d %s still running (%s); the line go test printed for it (\"signal: killed\", \"exit status N\") or the panic is above\n",
					ev.Package, len(unfinished), tests, summarizeTests(unfinished, 3))
			}
			_ = bw.Flush()
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("go test -json: %w", err)
	}
	return nil
}

// reportsDone reports whether ev is the test's own "--- PASS" or "--- SKIP"
// line (indented for a subtest).
func reportsDone(ev goEvent) bool {
	line := strings.TrimLeft(ev.Output, " ")
	return strings.HasPrefix(line, "--- PASS: "+ev.Test+" (") || strings.HasPrefix(line, "--- SKIP: "+ev.Test+" (")
}

// summarizeTests lists up to n names and how many more there are.
func summarizeTests(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:n], ", "), len(names)-n)
}

func withoutEnv(env []string, name string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, name+"=") {
			out = append(out, kv)
		}
	}
	return out
}
