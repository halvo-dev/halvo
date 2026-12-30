package main

import (
	"go/build"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// compiles reports whether a set includes a Go file: its build constraint and
// the platform in its name.
func (s vetSet) compiles(t *testing.T, file string) bool {
	t.Helper()
	c := build.Default
	c.GOOS, c.GOARCH, c.CgoEnabled = s.OS, s.arch(), true
	c.BuildTags = strings.Split(s.Tags, ",")
	ok, err := c.MatchFile(filepath.Dir(file), filepath.Base(file))
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return ok
}

// uncompiled returns the files that none of the sets includes.
func uncompiled(t *testing.T, files []string, sets []vetSet) []string {
	t.Helper()
	var out []string
	for _, file := range files {
		if !slices.ContainsFunc(sets, func(s vetSet) bool { return s.compiles(t, file) }) {
			out = append(out, file)
		}
	}
	return out
}

type unvetted struct {
	Paths globs
	Why   string
}

// notVetted are the files that no vetSet compiles, each with its reason.
var notVetted = []unvetted{
	{globs{"internal/daemon/egg/configfile/race_test.go", "internal/panel/eggs/importer/race_on_test.go"}, "the Go shards test every package with -race"},
	{globs{"tools/deps/m1.go"}, "holds modules in go.mod; go mod tidy reads it, nothing compiles it"},
	{globs{"internal/daemon/fs/ioc_powerpc_mips_linux.go", "internal/daemon/quota/ioc_powerpc_mips_linux.go", "internal/daemon/backup/seccomp_call_other_linux.go"}, "Halvo ships amd64 and arm64 only"},
	{globs{"internal/panel/admin/health/statfs_other.go", "internal/panel/admin/logs/owner_other.go", "internal/panel/cli/echo_other.go", "internal/panel/doctor/nofollow_other.go", "internal/shared/connlimit/rlimit_other.go", "internal/shared/connlimit/sendqueue_other.go", "tools/eggcatalog/toolpin_other.go", "tools/releasecheck/process_other.go"}, "stubs for platforms Halvo does not run on"},
}

// goFiles are the tracked Go files that `./...` of the main module can reach.
func goFiles(t *testing.T) []string {
	t.Helper()
	return slices.DeleteFunc(trackedFiles(t), func(file string) bool {
		_, err := os.Stat(file)
		return !strings.HasSuffix(file, ".go") || strings.Contains(file, "/testdata/") || strings.HasPrefix(file, "tools/release/") || os.IsNotExist(err)
	})
}

// Task: TASK-0705 AC-03
func TestEveryGoFileIsCompiled(t *testing.T) {
	atRepoRoot(t)
	files := goFiles(t)
	missing := uncompiled(t, files, vetSets)
	for _, file := range missing {
		if !slices.ContainsFunc(notVetted, func(n unvetted) bool { return n.Paths.match(file) }) {
			t.Errorf("no job compiles %s; add its build tags to vetSets", file)
		}
	}
	for _, n := range notVetted {
		for _, file := range n.Paths {
			if !slices.Contains(missing, file) {
				t.Errorf("notVetted names %s, which is gone or compiled", file)
			}
		}
	}
	// A list without a tag would compile its files no more.
	for _, tag := range strings.Split(allBuildTags, ",") {
		without := slices.DeleteFunc(slices.Clone(vetSets), func(s vetSet) bool { return slices.Contains(strings.Split(s.Tags, ","), tag) })
		if len(uncompiled(t, files, without)) <= len(missing) {
			t.Errorf("no file misses the tag %s; it is gone from the tree", tag)
		}
	}
}

// Task: TASK-0705 AC-03
func TestATagNobodyBuildsIsFound(t *testing.T) {
	dir := t.TempDir()
	want := []string{}
	for name, source := range map[string]string{
		"plain.go":             "package p\n",
		"rootless_test.go":     "//go:build linux && halvo_rootless\n\npackage p\n",
		"mac.go":               "//go:build !linux\n\npackage p\n",
		"release.go":           "//go:build !halvo_e2e\n\npackage p\n",
		"new_test.go":          "//go:build halvo_nobody\n\npackage p\n",
		"both_test.go":         "//go:build halvo_dbhost && halvo_rootless\n\npackage p\n",
		"rootless_windows.go":  "package p\n",
		"rootless_nothing.go":  "//go:build halvo_rootless && !linux\n\npackage p\n",
		"documented_nobody.go": "// The tag halvo_nobody is only named here.\n\npackage p\n",
	} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"both_test.go", "new_test.go", "rootless_nothing.go", "rootless_windows.go"} {
		want = append(want, filepath.Join(dir, name))
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	if got := uncompiled(t, files, vetSets); !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
}

// Task: TASK-0705 AC-03
//
// A file can stop compiling with one combination of tags only. So every list
// of tags that a job, a task or a script uses is vetted as it is.
func TestTagsInUseAreVetted(t *testing.T) {
	atRepoRoot(t)
	sorted := func(tags string) string { return strings.Join(slices.Sorted(strings.SplitSeq(tags, ",")), ",") }
	vetted := map[string]bool{}
	for _, s := range vetSets {
		if s.OS == "linux" {
			vetted[sorted(s.Tags)] = true
		}
	}
	list := regexp.MustCompile(`-tags[ =](halvo_[a-z0-9_,]+)`)
	used := map[string]string{}
	for _, file := range trackedFiles(t) {
		if !(globs{".github/workflows/*.yml", "Taskfile.yml", "taskfiles/*.yml", "**/*.sh"}).match(file) {
			continue
		}
		data, err := os.ReadFile(file) //nolint:gosec // a file of this repository
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			for _, m := range list.FindAllStringSubmatch(line, -1) {
				used[sorted(m[1])] = file
			}
		}
	}
	for tags, file := range used {
		if !vetted[tags] {
			t.Errorf("%s uses the tags %s, which is no vetSet", file, tags)
		}
	}
	if len(used) < 9 {
		t.Errorf("found only the tags %q; the matcher is stale", slices.Sorted(maps.Keys(used)))
	}
}
