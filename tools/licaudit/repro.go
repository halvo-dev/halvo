package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/halvo/halvo/tools/internal/notes"
)

func compareTrees(first, second string) error {
	files := 0
	err := filepath.WalkDir(first, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(first, path)
		if err != nil {
			return err
		}
		a, err := readFile(path)
		if err != nil {
			return err
		}
		b, err := readFile(filepath.Join(second, rel))
		if err != nil {
			return err
		}
		if !bytes.Equal(a, b) {
			return fmt.Errorf("non-reproducible output %s: %x != %x", rel, sha256.Sum256(a), sha256.Sum256(b))
		}
		files++
		return nil
	})
	if err != nil {
		return err
	}
	if files == 0 {
		return fmt.Errorf("empty reproducibility output")
	}
	other := 0
	err = filepath.WalkDir(second, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			other++
		}
		return nil
	})
	if err != nil {
		return err
	}
	if files != other {
		return fmt.Errorf("different output file sets")
	}
	return nil
}

func repro(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("repro", flag.ContinueOnError)
	first := f.String("first", "", "compare fixture output tree")
	second := f.String("second", "", "compare fixture output tree")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	if *first != "" || *second != "" {
		if *first == "" || *second == "" {
			return fmt.Errorf("both output trees required")
		}
		return compareTrees(*first, *second)
	}
	// A source commit must be fixed before collecting D24 evidence. Evidence
	// files themselves are excluded because adding them cannot change artifacts.
	status, err := output(ctx, ".", "git", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return err
	}
	evidenceDir, haveNotes := reproEvidenceDir(".")
	for _, line := range strings.Split(string(status), "\n") {
		if line != "" && (len(line) < 4 || !haveNotes || !strings.HasPrefix(line[3:], filepath.ToSlash(evidenceDir)+"/")) {
			return fmt.Errorf("commit candidate sources before release:repro: %s", line)
		}
	}
	commit, err := output(ctx, ".", "git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	rev := strings.TrimSpace(string(commit))
	start := time.Now().UTC()
	var log bytes.Buffer
	jsonResults, runErr := runRepro(ctx, &log)
	end := time.Now().UTC()
	code := 0
	if runErr != nil {
		code = 1
		var exit *exec.ExitError
		if errors.As(runErr, &exit) {
			code = exit.ExitCode()
		}
	}
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	stem := filepath.Join(evidenceDir, start.Format("2006-01-02T150405Z")+"-"+rev[:12])
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) > 2000 {
		lines = lines[len(lines)-2000:]
	}
	text := fmt.Sprintf("# Reproducible release inputs and binaries\n\n- commit: %s\n- host: %s (%s/%s)\n- command: `task release:repro` (expanded commands in the log below)\n- start UTC: %s\n- end UTC: %s\n- exit code: %d\n- full log SHA-256: %x\n\nTwo fresh production SPA builds are compared byte for byte using the same comparator as the seeded non-reproducible fixture. The first is embedded by `task build`. The existing SPEC-0012 release test then builds both Linux/amd64 binaries twice with the release flags and an empty second build cache, compares bytes and verifies build metadata. No signing or publishing is performed.\n\n## Last 2,000 log lines\n\n```text\n%s\n```\n", rev, host, runtime.GOOS, runtime.GOARCH, start.Format(time.RFC3339), end.Format(time.RFC3339), code, sha256.Sum256(log.Bytes()), strings.Join(lines, "\n"))
	var results strings.Builder
	results.WriteString("file\ttest\tstatus\n")
	passed := false
	d := json.NewDecoder(bytes.NewReader(jsonResults))
	for {
		var event struct{ Action, Package, Test string }
		if err := d.Decode(&event); err != nil {
			break
		}
		if event.Test != "" && (event.Action == "pass" || event.Action == "fail" || event.Action == "skip") {
			fmt.Fprintf(&results, "%s\t%s\t%s\n", event.Package, event.Test, event.Action)
			if event.Test == "TestReproducibleBuild" && event.Action == "pass" {
				passed = true
			}
		}
	}
	if runErr == nil && !passed {
		runErr = fmt.Errorf("release reproducibility test did not report a pass")
		code = 1
	}
	if code != 0 {
		text = strings.Replace(text, "- exit code: 0\n", fmt.Sprintf("- exit code: %d\n", code), 1)
	}
	fmt.Print(log.String())
	if !haveNotes {
		// Public mode: the reproducibility test still ran and decides the
		// exit code; only the D24 record needs the internal notes.
		notes.Skipped(os.Stdout, "release:repro evidence")
		return runErr
	}
	if err := writeFile(stem+".md", []byte(text)); err != nil {
		return err
	}
	if err := writeFile(stem+".results.tsv", []byte(results.String())); err != nil {
		return err
	}
	fmt.Println("evidence:", stem+".md")
	return runErr
}

// reproEvidenceDir is the D24 directory of release:repro, relative to root:
// repro/ in the release evidence at the root, else in the internal notes
// (TASK-0324). ok is false in public mode.
func reproEvidenceDir(root string) (string, bool) {
	dir, ok := notes.WriteDir(root, "docs/release/evidence")
	if !ok {
		return "", false
	}
	return filepath.Join(dir, "repro"), true
}

func runRepro(ctx context.Context, log *bytes.Buffer) ([]byte, error) {
	// Build the actual production SPA and embed it before testing the release
	// binaries. A placeholder-only panel must never be accepted as evidence.
	fmt.Fprintln(log, "$ task build VERSION=0.0.0-repro")
	build := exec.CommandContext(ctx, "task", "build", "VERSION=0.0.0-repro")
	build.Env = gateEnv()
	build.Stdout = log
	build.Stderr = log
	if err := build.Run(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(".task/release-gates", 0o750); err != nil {
		return nil, err
	}
	snapshot, err := os.MkdirTemp(".task/release-gates", "repro-web-")
	if err != nil {
		return nil, err
	}
	if err := os.CopyFS(snapshot, os.DirFS("web/app/dist")); err != nil {
		return nil, err
	}
	fmt.Fprintln(log, "$ pnpm --dir web/app run build")
	web := exec.CommandContext(ctx, "pnpm", "--dir", "web/app", "run", "build")
	web.Env = gateEnv()
	web.Stdout = log
	web.Stderr = log
	if err := web.Run(); err != nil {
		return nil, err
	}
	if err := compareTrees(snapshot, "web/app/dist"); err != nil {
		return nil, err
	}
	fmt.Fprintln(log, "production SPA builds are byte-identical")
	fmt.Fprintln(log, "$ cd tools/release && go test -json -count=1 -p 2 -timeout 90m -run '^TestReproducibleBuild$' .")
	cmd := exec.CommandContext(ctx, "go", "test", "-json", "-count=1", "-p", "2", "-timeout", "90m", "-run", "^TestReproducibleBuild$", ".")
	cmd.Dir = "tools/release"
	cmd.Env = gateEnv()
	var results bytes.Buffer
	cmd.Stdout = &results
	cmd.Stderr = log
	err = cmd.Run()
	log.Write(results.Bytes())
	return results.Bytes(), err
}
