package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/tools/internal/notes"
)

func selectShard(ts []target, shard string) ([]target, error) {
	f := strings.Split(shard, "/")
	if len(f) != 2 {
		return nil, fmt.Errorf("SHARD must be i/n")
	}
	i, e1 := strconv.Atoi(f[0])
	n, e2 := strconv.Atoi(f[1])
	if e1 != nil || e2 != nil || i < 1 || n < i {
		return nil, fmt.Errorf("invalid SHARD %q", shard)
	}
	var selected []target
	for j, t := range ts {
		if j%n == i-1 {
			selected = append(selected, t)
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("SHARD %s selects no targets", shard)
	}
	return selected, nil
}

func fuzzRun(ctx context.Context, root string, all []target, budget time.Duration, shard string, jobs int, evidence bool, out io.Writer) error {
	if budget <= 0 || jobs < 1 || jobs > 32 {
		return fmt.Errorf("positive fuzztime and jobs in 1..32 required")
	}
	ts, err := selectShard(all, shard)
	if err != nil {
		return err
	}
	start := time.Now().UTC()
	var log bytes.Buffer
	var mu sync.Mutex
	var statuses = map[target]string{}
	for _, t := range ts {
		statuses[t] = "skip"
	}
	work, err := os.MkdirTemp("", "halvo-attack-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	runErr := func() error {
		bins := map[string]string{}
		for _, t := range ts {
			if bins[t.Package] != "" {
				continue
			}
			bin := filepath.Join(work, strings.ReplaceAll(strings.TrimPrefix(t.Package, "./"), "/", "_")+".test")
			if err := run(ctx, root, io.MultiWriter(out, &log), "go", "test", "-p", "2", "-c", "-fuzz=.", "-o", bin, t.Package); err != nil {
				return err
			}
			bins[t.Package] = bin
		}
		cache, err := output(ctx, root, "go", "env", "GOCACHE")
		if err != nil {
			return err
		}
		mod, err := output(ctx, root, "go", "list", "-m")
		if err != nil {
			return err
		}
		queue := make(chan target)
		var wg sync.WaitGroup
		var errs []error
		for range jobs {
			wg.Go(func() {
				for t := range queue {
					var buf bytes.Buffer
					fmt.Fprintf(&buf, "$ %s -test.run=^$ -test.fuzz=^%s$ -test.fuzztime=%s -test.parallel=2\n", t.Package, t.Name, budget)
					pkg := strings.TrimSpace(string(mod)) + "/" + strings.TrimPrefix(t.Package, "./")
					err := run(ctx, filepath.Join(root, t.Package), &buf, "go", "tool", "test2json", "-p", pkg, "-t", bins[t.Package], "-test.v=test2json", "-test.paniconexit0", "-test.run=^$", "-test.fuzz=^"+t.Name+"$", "-test.fuzztime="+budget.String(), "-test.fuzzminimizetime=2s", "-test.parallel=2", "-test.timeout="+(budget+5*time.Minute).String(), "-test.fuzzcachedir="+filepath.Join(strings.TrimSpace(string(cache)), "fuzz", strings.TrimSpace(string(mod)), strings.TrimPrefix(t.Package, "./")))
					status := fuzzStatus(buf.Bytes(), t.Name)
					if err == nil && status != "pass" {
						err = fmt.Errorf("%s: JSON result was %s, want pass", t.Name, status)
					}
					mu.Lock()
					_, _ = log.Write(buf.Bytes())
					if err != nil {
						statuses[t] = "fail"
						errs = append(errs, err)
						_, _ = out.Write(buf.Bytes())
					} else {
						statuses[t] = status
						_, _ = fmt.Fprintf(out, "ok %s %s\n", t.Package, t.Name)
					}
					mu.Unlock()
				}
			})
		}
		for _, t := range ts {
			queue <- t
		}
		close(queue)
		wg.Wait()
		return errors.Join(errs...)
	}()
	if runErr != nil {
		fmt.Fprintln(&log, runErr)
	}
	if evidence {
		err := writeEvidence(ctx, root, start, time.Now().UTC(), budget, shard, jobs, ts, statuses, log.Bytes(), runErr)
		switch {
		case errors.Is(err, errNoNotes):
			notes.Skipped(out, "attack-long evidence")
		case err != nil:
			return errors.Join(runErr, err)
		}
	}
	return runErr
}

// The TSV status is derived from test2json events, not from a log substring.
func fuzzStatus(data []byte, name string) string {
	status := "skip"
	for _, line := range bytes.Split(data, []byte("\n")) {
		var ev struct{ Action, Test string }
		if json.Unmarshal(line, &ev) != nil || ev.Test != name {
			continue
		}
		if ev.Action == "fail" {
			return "fail"
		}
		if ev.Action == "pass" || ev.Action == "skip" {
			status = ev.Action
		}
	}
	return status
}

func writeEvidence(ctx context.Context, root string, start, end time.Time, budget time.Duration, shard string, jobs int, ts []target, statuses map[target]string, log []byte, runErr error) error {
	commit, err := output(ctx, root, "git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	dirty, err := output(ctx, root, "git", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return err
	}
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	sha := strings.TrimSpace(string(commit))
	base := fmt.Sprintf("%s-%09dZ-%s", start.Format("2006-01-02T150405"), start.Nanosecond(), sha[:12])
	evidenceDir, ok := notes.WriteDir(root, "docs/release/evidence")
	if !ok {
		if notes.Public(root) {
			return errNoNotes
		}
		return fmt.Errorf("internal notes not present and no %s: attack-long evidence cannot be written; clone halvo-internal into ./%s or set %s", notes.PublicMarker, notes.DefaultDir, notes.EnvDir)
	}
	dir := filepath.Join(root, evidenceDir, "attack-long")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	var results strings.Builder
	results.WriteString("# file or package\ttest\tstatus\n")
	mod, err := output(ctx, root, "go", "list", "-m")
	if err != nil {
		return err
	}
	for _, t := range ts {
		fmt.Fprintf(&results, "%s/%s\t%s\t%s\n", strings.TrimSpace(string(mod)), strings.TrimPrefix(t.Package, "./"), t.Name, statuses[t])
	}
	if err := os.WriteFile(filepath.Join(dir, base+".results.tsv"), []byte(results.String()), 0o600); err != nil {
		return err
	}
	code := 0
	if runErr != nil {
		code = 1
	}
	lines := strings.Split(strings.TrimSuffix(string(log), "\n"), "\n")
	if len(lines) > 2000 {
		lines = lines[len(lines)-2000:]
	}
	// Indented code cannot be closed by a fuzz log containing backticks.
	var tail strings.Builder
	for _, line := range lines {
		tail.WriteString("    " + line + "\n")
	}
	md := fmt.Sprintf("# Long attack evidence\n\n- Commit: `%s`\n- Host: `%s` (%s/%s)\n- Command: `task attack:long FUZZTIME=%s SHARD=%s ATTACK_JOBS=%d`\n- Start (UTC): %s\n- End (UTC): %s\n- Exit code: %d\n- Summary: %d selected fuzz targets; dirty tree: %t (dirty evidence is diagnostic, not candidate proof).\n- Log SHA-256: `%x`\n- Results: [%s.results.tsv](%s.results.tsv)\n\n## Log tail (at most 2,000 lines)\n\n%s", sha, host, runtime.GOOS, runtime.GOARCH, budget, shard, jobs, start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), code, len(ts), len(bytes.TrimSpace(dirty)) != 0, sha256.Sum256(log), base, base, tail.String())
	return os.WriteFile(filepath.Join(dir, base+".md"), []byte(md), 0o600)
}
