//go:build halvo_gitoracle && (linux || darwin)

package fs

// The optional differential test of TASK-0130 AC-3: it runs the installed
// git binary as an oracle (git check-ignore --no-index) and compares it with
// Denylist.Match on Halvo's own vectors and on generated cases. Only the git
// binary is used, no git source or test data. Run it with
//
//	go test -tags halvo_gitoracle -run TestDenylistGitOracle ./internal/daemon/fs/
//
// HALVO_ORACLE_CASES sets the number of generated cases (default 2000).
//
// It needs git on PATH and fails without it (no silent skip).

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestDenylistGitOracle(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatal("the oracle test needs git on PATH:", err)
	}
	type c struct {
		patterns []string
		path     string
		dir      bool
	}
	var cases []c
	for _, v := range denylistVectors {
		// git expands nothing else, but a name with a control byte or a
		// trailing space is awkward on some filesystems; vectors use none.
		cases = append(cases, c{v.patterns, v.path, v.dir})
	}
	rng := newSplitmix(0x71300a1e)
	// Class atoms, including the bracket and colon scans of review L1.
	classes := []string{"[ab]", "[!a]", "[a-b]", "[[:alpha:]]", "[]a]", "[a-]", "[!]]", `[\]a]`, "[[:]", "[[:x]", "[/]",
		`\/`, `a\`, "[z-a]", "[a-[:digit:]]", "[[:x][[:alpha:]-z]", "[[:digit:]-z]", "[[::]]", "[^x]", "[[:]]a]", "[x[:]", "[:a]"}
	n := 2000
	if v, err := strconv.Atoi(os.Getenv("HALVO_ORACLE_CASES")); err == nil && v > 0 {
		n = v // a longer run, e.g. HALVO_ORACLE_CASES=40000
	}
	for range n {
		patterns := genPatterns(rng)
		for range rng.IntN(3) {
			c := classes[rng.IntN(len(classes))]
			switch rng.IntN(3) {
			case 0:
				patterns = append(patterns, c)
			case 1:
				patterns = append(patterns, "**/"+c)
			default:
				patterns = append(patterns, c+"*")
			}
		}
		name, dir := genPath(rng)
		cases = append(cases, c{patterns, name, dir})
	}
	// gitIgnored answers whether git check-ignore ignores path; ok is false
	// for a name the host filesystem cannot hold.
	gitIgnored := func(i int, patterns []string, path string, dir bool) (ignored, ok bool) {
		repo := t.TempDir()
		run := func(args ...string) error {
			cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // fixed binary, arguments from this test
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+repo, "GIT_CONFIG_GLOBAL=/dev/null")
			return cmd.Run()
		}
		if err := run("init", "-q"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(strings.Join(patterns, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		full := filepath.Join(repo, filepath.FromSlash(path))
		var err error
		if dir {
			err = os.MkdirAll(full, 0o700)
		} else if err = os.MkdirAll(filepath.Dir(full), 0o700); err == nil {
			err = os.WriteFile(full, nil, 0o600)
		}
		if err != nil {
			return false, false
		}
		err = run("-c", "core.ignorecase=false", "check-ignore", "-q", "--no-index", "--", "./"+path) // "./": a leading ':' is pathspec magic
		var exit *exec.ExitError
		switch {
		case err == nil:
			return true, true
		case errors.As(err, &exit) && exit.ExitCode() == 1:
			return false, true
		default:
			t.Fatalf("case %d: git check-ignore: %v", i, err)
			return false, false
		}
	}
	// TASK-0226: git 2.43.0 (Ubuntu 24.04) and 2.47.3 (Debian 13) strip a
	// pattern's literal prefix before wildmatch, so "a**/*/" becomes a leading "**/*/" and
	// matches the directory "ab", against gitignore(5) ("other consecutive
	// asterisks are considered regular asterisks"; "a*/*/" does not match).
	// Git 2.52.0 fixed it ("foo**/bar" matched "foobar", jk/match-pathname-fix).
	// Such a git is no oracle: refuse it instead of reporting its defect as
	// matcher disagreements (CI pins a fixed git, tools/ci/oracle-git.sh).
	if ignored, ok := gitIgnored(-1, []string{"a**/*/"}, "ab", true); !ok || ignored {
		out, _ := exec.CommandContext(t.Context(), "git", "--version").Output() //nolint:gosec // fixed binary and argument
		t.Fatalf("%s: this git matches \"a**/*/\" against the directory \"ab\" (literal-prefix globstar defect); use a fixed git (tools/ci/oracle-git.sh)", strings.TrimSpace(string(out)))
	}
	compared := 0
	for i, tc := range cases {
		if tc.path == "." || strings.HasSuffix(tc.path, " ") {
			continue
		}
		ignored, ok := gitIgnored(i, tc.patterns, tc.path, tc.dir)
		if !ok {
			continue // a name the host filesystem cannot hold
		}
		d, err := CompileDenylist(tc.patterns)
		if err != nil {
			t.Fatal(err)
		}
		if got := d.Match(tc.path, tc.dir); got != ignored {
			t.Errorf("case %d: Match(%q, dir=%v) with %q = %v, git %v", i, tc.path, tc.dir, tc.patterns, got, ignored)
		}
		compared++
	}
	if compared < len(cases)*9/10 {
		t.Fatalf("only %d of %d cases reached git", compared, len(cases))
	}
	t.Logf("%d cases agree with git", compared)
}
