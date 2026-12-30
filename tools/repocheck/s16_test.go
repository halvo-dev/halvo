package main

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// s16Copy names one place outside tools/repocheck that repeats the S-16 list
// (AGENTS.md §6 is the source; SPEC-0012 D40 names the copies).
type s16Copy struct {
	file string
	// line selects the line that holds the list.
	line func(string) bool
}

var s16Copies = []s16Copy{
	{"AGENTS.md", linePrefix("**Security-critical paths**")},
	{"docs/architecture/01-panel-backend.md", linePrefix("**Security-critical paths**")},
	{"docs/architecture/03-daemon.md", linePrefix("**Security-critical paths**")},
	{"docs/architecture/06-cross-cutting.md", lineContains("For the security-critical paths (")},
	{"docs/architecture/threat-model.md", linePrefix("| **S-16** |")},
	{"docs/architecture/threat-model.md", linePrefix("| T-L03 |")},
}

func linePrefix(p string) func(string) bool {
	return func(l string) bool { return strings.HasPrefix(l, p) }
}
func lineContains(s string) func(string) bool {
	return func(l string) bool { return strings.Contains(l, s) }
}

var backtickedPath = regexp.MustCompile("`((?:internal|contracts|gen|tools/gen|deploy/install)/[^`]*|tools/gen|deploy/install)`")

// normalizeS16 maps "internal/x/**", "/internal/x/" and "internal/x" to
// "internal/x", and every spelling of the contracts directory to "contracts".
func normalizeS16(p string) string {
	p = strings.TrimSuffix(p, "/**")
	return strings.Trim(p, "/")
}

func sortedS16(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, normalizeS16(p))
	}
	sort.Strings(out)
	return out
}

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestS16ListCopiesMatch keeps every copy of the S-16 list identical to
// securityCriticalPaths (SPEC-0012 D40, TASK-0162 AC 1).
func TestS16ListCopiesMatch(t *testing.T) {
	want := sortedS16(securityCriticalPaths)

	for _, c := range s16Copies {
		var lines []string
		for l := range strings.SplitSeq(readRepoFile(t, c.file), "\n") {
			if c.line(l) {
				lines = append(lines, l)
			}
		}
		if len(lines) != 1 {
			t.Errorf("%s: want exactly one line with the S-16 list, found %d", c.file, len(lines))
			continue
		}
		var got []string
		for _, m := range backtickedPath.FindAllStringSubmatch(lines[0], -1) {
			got = append(got, m[1])
		}
		if got := sortedS16(got); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: S-16 list = %v, want %v", c.file, got, want)
		}
	}

	// CODEOWNERS: the first block of owner lines after the S-16 header.
	var owned []string
	inBlock := false
	for l := range strings.SplitSeq(readRepoFile(t, ".github/CODEOWNERS"), "\n") {
		switch {
		case strings.HasPrefix(l, "# Security-critical paths"):
			inBlock = true
		case !inBlock || strings.HasPrefix(l, "#"):
		case strings.TrimSpace(l) == "":
			inBlock = false
		default:
			f := strings.Fields(l)
			if len(f) != 2 || f[1] != "@fackelmeyer" {
				t.Errorf("CODEOWNERS: S-16 line %q must name exactly @fackelmeyer", l)
			}
			owned = append(owned, f[0])
		}
	}
	if got := sortedS16(owned); !reflect.DeepEqual(got, want) {
		t.Errorf(".github/CODEOWNERS: S-16 list = %v, want %v", got, want)
	}
}

// The packages run as root on every installation, so a change of them needs a
// review as well. They are no S-16 path: the test above keeps them out of that
// list.
//
// Task: TASK-0735 AC-03
func TestPackagingHasAnOwner(t *testing.T) {
	if !slices.Contains(strings.Split(readRepoFile(t, ".github/CODEOWNERS"), "\n"), "/packaging/                     @fackelmeyer") {
		t.Error(".github/CODEOWNERS names no owner for /packaging/")
	}
}

// TestScopeReleaseIsSecurityCritical: a task that owns the release verifier
// must be security_critical (SPEC-0012 D30, TASK-0162 AC 1).
func TestScopeReleaseIsSecurityCritical(t *testing.T) {
	tk := task{ID: "TASK-0001", AllowedPaths: []string{"internal/shared/release/**"}}
	files := []string{"internal/shared/release/verify.go", "internal/shared/release/keys.go"}
	got := checkScope(tk, files)
	if len(got) != len(files) {
		t.Fatalf("checkScope = %v, want one security-critical problem per file", got)
	}
	for _, p := range got {
		if !strings.Contains(p, "security-critical path, but TASK-0001 has security_critical: false") {
			t.Errorf("unexpected problem %q", p)
		}
	}
	tk.SecurityCritical = true
	if got := checkScope(tk, files); len(got) != 0 {
		t.Fatalf("checkScope with security_critical = %v", got)
	}
	// A sibling package with the same prefix is not an S-16 path.
	tk = task{ID: "TASK-0001", AllowedPaths: []string{"internal/shared/**"}}
	if got := checkScope(tk, []string{"internal/shared/releasenotes/x.go"}); len(got) != 0 {
		t.Fatalf("checkScope on a sibling package = %v", got)
	}
}
