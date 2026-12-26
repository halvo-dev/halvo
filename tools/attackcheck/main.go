// Command attackcheck checks SPEC-0015 D5, D18, D25 and D28 evidence.
// Static checks never claim that a test passed. Release mode additionally
// requires CI artifacts for the exact candidate commit (see s-rules.md).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/tools/internal/notes"
)

const d28UnsignedResidual = ": D28 requires mitigated, found accepted residual ("

func main() { os.Exit(command(os.Args[1:], os.Stdout, os.Stderr)) }

func command(args []string, out, stderr io.Writer) int {
	mode := "check"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		mode, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("attackcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root")
	results := fs.String("results", "", "CI artifact directory containing commit.txt, ci-verdict and ac-results-JOB directories")
	release := fs.Bool("release", false, "require passing CI tests for every priority-h threat (D28)")
	fuzztime := fs.Duration("fuzztime", 10*time.Minute, "long-run budget per fuzz target")
	shard := fs.String("shard", "1/1", "deterministic 1-based shard i/n")
	needsEnv := fs.String("needs-env", "", "verdict: environment variable holding toJSON(needs) of the CI job")
	verdictOut := fs.String("out", "", "verdict: file to write")
	jobs := fs.Int("jobs", 2, "concurrent fuzz targets (each uses two workers)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 2
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	ctx := context.Background()
	switch mode {
	case "check":
		findings, err := check(ctx, abs, *results, *release, goListing)
		// The threat check reads the CI results and their verdict, so a release
		// check without the notes would report success without opening them.
		if errors.Is(err, errNoNotes) && *release {
			err = fmt.Errorf("-release needs the internal notes, without them no CI result is checked: %w", err)
		} else if errors.Is(err, errNoNotes) {
			if code := notes.Missing(out, stderr, abs, "attackcheck threat ownership (SPEC-0015 D25, D28)"); code != 0 {
				return code
			}
			err = nil
		}
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
		for _, f := range findings {
			fix := "update the owning test/evidence task and re-check with TASK-0164"
			if _, detail, ok := strings.Cut(f, d28UnsignedResidual); ok && strings.HasPrefix(detail, d28WaiverPrefix) {
				fix = "list the D28 waiver with its evidence under " + residualItems + " in the release checklist and have Jonas sign " + residualBatch
			}
			_, _ = fmt.Fprintf(out, "FAIL %s; proposed fix: %s\n", f, fix)
		}
		_, _ = fmt.Fprintf(out, "attackcheck: %d findings (release=%t)\n", len(findings), *release)
		if len(findings) != 0 {
			return 1
		}
	case "short", "long", "targets":
		targets, err := loadTargets(abs)
		if err == nil {
			err = validateTargets(ctx, abs, targets, goListing)
		}
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		if mode == "targets" {
			for _, t := range targets {
				_, _ = fmt.Fprintln(out, t.Package, t.Name)
			}
			return 0
		}
		if mode == "short" {
			if err := run(ctx, abs, out, "go", "run", "./tools/accheck", "run", "-name", "attack", "-format", "gotest", "--", "go", "test", "-p", "2", "-count=1", "-run", "Attack", "./..."); err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return 1
			}
			*fuzztime, *shard = 5*time.Second, "1/1"
		}
		if err := fuzzRun(ctx, abs, targets, *fuzztime, *shard, *jobs, mode == "long", out); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
	case "verdict":
		if *needsEnv == "" || *results == "" || *verdictOut == "" {
			_, _ = fmt.Fprintln(stderr, "verdict needs -needs-env, -results and -out")
			return 2
		}
		if err := writeVerdict(abs, os.Getenv(*needsEnv), *results, *verdictOut, os.Getenv); err != nil {
			_, _ = fmt.Fprintln(stderr, "no verdict:", err)
			return 1
		}
		_, _ = fmt.Fprintln(out, "verdict of a green full run written to", *verdictOut)
	default:
		_, _ = fmt.Fprintln(stderr, "unknown mode:", mode)
		return 2
	}
	return 0
}

func output(ctx context.Context, root, name string, args ...string) ([]byte, error) {
	cmd, err := process(ctx, root, name, args...)
	if err != nil {
		return nil, err
	}
	b, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, b)
	}
	return b, nil
}

// envOutput is output with extra environment variables, such as the GOOS of
// a CI build context.
func envOutput(ctx context.Context, root string, env []string, name string, args ...string) ([]byte, error) {
	cmd, err := process(ctx, root, name, args...)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(os.Environ(), env...)
	b, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s %s %s: %w: %s", strings.Join(env, " "), name, strings.Join(args, " "), err, b)
	}
	return b, nil
}

func run(ctx context.Context, root string, w io.Writer, name string, args ...string) error {
	cmd, err := process(ctx, root, name, args...)
	if err != nil {
		return err
	}
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// Only fixed build tools may execute. Arguments are always passed directly,
// without a shell; go tool test2json starts the privately built fuzz binary.
func process(ctx context.Context, root, name string, args ...string) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	switch name {
	case "go":
		cmd = exec.CommandContext(ctx, "go")
	case "git":
		cmd = exec.CommandContext(ctx, "git")
	default:
		return nil, fmt.Errorf("unapproved executable %q", name)
	}
	cmd.Args, cmd.Dir = append(cmd.Args, args...), root
	return cmd, nil
}
