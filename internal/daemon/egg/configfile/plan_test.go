package configfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
	"golang.org/x/sys/unix"
)

func owner() fs.Owner {
	uid, gid := os.Geteuid(), os.Getegid()
	if uid == 0 || gid == 0 {
		return fs.Owner{UID: 1000, GID: 1000}
	}
	return fs.Owner{UID: uid, GID: gid}
}

func volume(t *testing.T) (*fs.Root, string, string) {
	t.Helper()
	dir := t.TempDir()
	r, err := fs.New(context.Background(), dir, fs.Config{QuotaBytes: 64 << 20, Options: fs.Options{Owner: owner(), FileMode: 0640, DirMode: 0750}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	return r, dir, filepath.Join(t.TempDir(), "config-staging", "cmd_x")
}

func mapping() []Target {
	return []Target{{Path: "server.properties", Parser: Properties, Create: true, Edits: []Edit{{Key: "level", Value: "b", When: when("a")}, {Key: "level", Value: "c", When: when("b")}}}}
}

func content(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// AC-53 (1): no crash: a→b, b→c turns a into b.
// AC: SPEC-0002 AC-53
func TestPlanPublishMapping(t *testing.T) {
	r, dir, staging := volume(t)
	if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level=a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := Plan(context.Background(), r, staging, mapping())
	if err != nil || len(plan) != 1 || plan[0].State != StatePlanned || plan[0].Mode != 0600 || plan[0].OriginalSHA256 != digest([]byte("level=a\n")) || plan[0].ResultSHA256 != digest([]byte("level=b\n")) {
		t.Fatalf("plan %+v, %v", plan, err)
	}
	// Nothing is written to the volume by the plan pass.
	if got := content(t, dir, "server.properties"); got != "level=a\n" {
		t.Fatalf("plan wrote %q", got)
	}
	info, err := os.Stat(filepath.Join(staging, "0"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("staging %v, %v", info, err)
	}
	var journaled []int
	if err = Publish(context.Background(), r, staging, plan, func(i int) error { journaled = append(journaled, i); return nil }); err != nil {
		t.Fatal(err)
	}
	if got := content(t, dir, "server.properties"); got != "level=b\n" || len(journaled) != 1 || plan[0].State != StatePublished {
		t.Fatalf("got %q, journaled %v", got, journaled)
	}
	// The permission bits of the existing file are kept, the owner is set.
	if mode, uid, gid := stat(t, filepath.Join(dir, "server.properties")); mode != 0600 || uid != owner().UID || gid != owner().GID {
		t.Fatalf("mode %o owner %d:%d", mode, uid, gid)
	}
	if err = Discard(staging); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("staging not removed at done")
	}
}

// AC-53 (2): a crash after the plan and before the write publishes exactly
// the staged result on resume; nothing is re-evaluated.
// AC: SPEC-0002 AC-53
func TestCrashAfterPlan(t *testing.T) {
	r, dir, staging := volume(t)
	if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level=a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := Plan(context.Background(), r, staging, mapping())
	if err != nil {
		t.Fatal(err)
	}
	// Resume from the journaled plan only (the edits are not passed again).
	if err = Publish(context.Background(), r, staging, append([]Entry{}, plan...), func(int) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := content(t, dir, "server.properties"); got != "level=b\n" {
		t.Fatalf("got %q", got)
	}
}

// AC-53 (3): a crash after the write and before the entry is published: the
// resumed start finds b, marks the entry published and never turns it into c.
// AC: SPEC-0002 AC-53
func TestCrashAfterWriteBeforePublished(t *testing.T) {
	r, dir, staging := volume(t)
	if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level=a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := Plan(context.Background(), r, staging, mapping())
	if err != nil {
		t.Fatal(err)
	}
	crash := errors.New("crash")
	journal := append([]Entry{}, plan...)
	if err = Publish(context.Background(), r, staging, plan, func(int) error { return crash }); !errors.Is(err, crash) {
		t.Fatal(err)
	}
	if got := content(t, dir, "server.properties"); got != "level=b\n" || journal[0].State != StatePlanned {
		t.Fatalf("got %q state %s", got, journal[0].State)
	}
	// Remove the staging file to prove the resume does not read it when the
	// current content already has the result digest.
	if err = os.Remove(filepath.Join(staging, "0")); err != nil {
		t.Fatal(err)
	}
	marked := 0
	if err = Publish(context.Background(), r, staging, journal, func(int) error { marked++; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := content(t, dir, "server.properties"); got != "level=b\n" || marked != 1 || journal[0].State != StatePublished {
		t.Fatalf("got %q, marked %d", got, marked)
	}
	// A naive re-plan would have turned b into c; the journal prevents it.
	again, err := Plan(context.Background(), r, staging, mapping())
	if err != nil || len(again) != 1 || again[0].ResultSHA256 != digest([]byte("level=c\n")) {
		t.Fatalf("re-plan sanity %+v, %v", again, err)
	}
}

// AC-53: a crash during the plan pass re-plans from the unchanged files.
// AC: SPEC-0002 AC-53
func TestCrashDuringPlan(t *testing.T) {
	r, dir, staging := volume(t)
	if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level=a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(staging, 0700); err != nil {
		t.Fatal(err)
	}
	// A partial staging file from the crashed plan.
	if err := os.WriteFile(filepath.Join(staging, "0"), []byte("garbage"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := Plan(context.Background(), r, staging, mapping())
	if err != nil || len(plan) != 1 || plan[0].ResultSHA256 != digest([]byte("level=b\n")) {
		t.Fatalf("%+v, %v", plan, err)
	}
	if err = Publish(context.Background(), r, staging, plan, func(int) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := content(t, dir, "server.properties"); got != "level=b\n" {
		t.Fatalf("got %q", got)
	}
}

// AC-24: created files and parents carry the owner and the defined modes;
// missing files without create are skipped; unchanged files are not planned.
// AC: SPEC-0002 AC-24
func TestCreateSkipAndUnchanged(t *testing.T) {
	old := syscall.Umask(0077)
	defer syscall.Umask(old)
	r, dir, staging := volume(t)
	if err := os.WriteFile(filepath.Join(dir, "same.properties"), []byte("a=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	files := []Target{
		{Path: "config/paper/global.yml", Parser: YAML, Create: true, Edits: []Edit{{Key: "proxies.velocity.enabled", Value: "true", Type: TypeBoolean}}},
		{Path: "skipped.json", Parser: JSON, Create: false, Edits: set1("a", "1")},
		{Path: "same.properties", Parser: Properties, Edits: set1("a", "1")},
	}
	plan, err := Plan(context.Background(), r, staging, files)
	if err != nil || len(plan) != 1 || !plan[0].Missing || plan[0].Index != 0 {
		t.Fatalf("%+v, %v", plan, err)
	}
	if err = Publish(context.Background(), r, staging, plan, func(int) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := content(t, dir, "config/paper/global.yml"); got != "proxies:\n  velocity:\n    enabled: true\n" {
		t.Fatalf("got %q", got)
	}
	for name, mode := range map[string]os.FileMode{"config": 0750, "config/paper": 0750, "config/paper/global.yml": 0640} {
		if got, uid, gid := stat(t, filepath.Join(dir, name)); got != mode || uid != owner().UID || gid != owner().GID {
			t.Fatalf("%s: mode %o owner %d:%d", name, got, uid, gid)
		}
	}
	if _, err = os.Stat(filepath.Join(dir, "skipped.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing file without create was created")
	}
}

// AC-23 attack tests: a symlink to a host file, a symlink in the volume, a
// FIFO, a hard-linked file, an oversized file, a deep and an aliased YAML file
// fail with config_patch_failed and leave the target unchanged.
// AC: SPEC-0002 AC-23
func TestAttackConfigFiles(t *testing.T) {
	host := filepath.Join(t.TempDir(), "shadow")
	if err := os.WriteFile(host, []byte("root:x:0:0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, setup := range map[string]func(dir string) error{
		"symlink to a host file": func(dir string) error { return os.Symlink(host, filepath.Join(dir, "c")) },
		"symlink in the volume": func(dir string) error {
			if err := os.WriteFile(filepath.Join(dir, "real"), []byte("a=1\n"), 0600); err != nil {
				return err
			}
			return os.Symlink("real", filepath.Join(dir, "c"))
		},
		"symlinked parent": func(dir string) error { return os.Symlink(filepath.Dir(host), filepath.Join(dir, "p")) },
		"fifo":             func(dir string) error { return unix.Mkfifo(filepath.Join(dir, "c"), 0600) },
		"hardlink":         func(dir string) error { return os.Link(host, filepath.Join(dir, "c")) },
		"oversized": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "c"), []byte(strings.Repeat("a", MaxFileBytes+1)), 0600)
		},
		"deep yaml": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "c"), []byte(strings.Repeat("[", 80)+strings.Repeat("]", 80)), 0600)
		},
		"aliased yaml": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "c"), []byte("a: &x [1]\nb: *x\n"), 0600)
		},
		"directory": func(dir string) error { return os.Mkdir(filepath.Join(dir, "c"), 0750) },
	} {
		t.Run(name, func(t *testing.T) {
			r, dir, staging := volume(t)
			if err := setup(dir); err != nil {
				t.Fatal(err)
			}
			parser, target := Properties, "c"
			if strings.Contains(name, "yaml") {
				parser = YAML
			}
			if name == "symlinked parent" {
				target = "p/shadow"
			}
			_, err := Plan(context.Background(), r, staging, []Target{{Path: target, Parser: parser, Create: true, Edits: set1("a", "2")}})
			var fe *FileError
			if err == nil || !errors.As(err, &fe) || fe.Path != target {
				t.Fatalf("err = %v", err)
			}
			if strings.Contains(err.Error(), "root:x") {
				t.Fatal("error leaks content")
			}
			if b, _ := os.ReadFile(host); string(b) != "root:x:0:0\n" { //nolint:gosec // test file
				t.Fatalf("host file changed: %q", b)
			}
		})
	}
}

// A symlink raced in after the plan is refused at publish time.
func TestPublishRefusesSymlinkRacedIn(t *testing.T) {
	r, dir, staging := volume(t)
	if err := os.WriteFile(filepath.Join(dir, "c"), []byte("a=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := Plan(context.Background(), r, staging, []Target{{Path: "c", Parser: Properties, Edits: set1("a", "2")}})
	if err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(t.TempDir(), "host")
	if err = os.WriteFile(host, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(dir, "c")); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(host, filepath.Join(dir, "c")); err != nil {
		t.Fatal(err)
	}
	if err = Publish(context.Background(), r, staging, plan, func(int) error { return nil }); err == nil {
		t.Fatal("published through a symlink")
	}
	if b, _ := os.ReadFile(host); string(b) != "x" { //nolint:gosec // test file
		t.Fatal("host file changed")
	}
}

func stat(t *testing.T, path string) (os.FileMode, int, int) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return info.Mode().Perm(), int(st.Uid), int(st.Gid)
}

// SPEC-0014 D46: with a warn callback, a refused ini, xml or toml file is
// left unchanged and reported with its key path; the other files are still
// planned. Without one (Plan) the refusal fails the plan as before.
func TestPlanWarnLeavesRefusedFilesUnchanged(t *testing.T) {
	r, dir, staging := volume(t)
	files := map[string]string{"server.properties": "level=a\n", "bad.toml": "a = 1\na = 2\n", "ok.ini": "[s]\nk=1\n", "bad.xml": "<a><b/></a>"}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	targets := append(mapping(),
		Target{Path: "bad.toml", Parser: TOML, Edits: []Edit{{Key: "b", Value: "1", Type: TypeAuto}}},
		Target{Path: "ok.ini", Parser: INI, Edits: []Edit{{Key: "s.k", Value: "2"}}},
		Target{Path: "bad.xml", Parser: XML, Edits: []Edit{{Key: "a", Value: "1"}}},
	)
	var warnings []Warning
	plan, err := PlanWarn(context.Background(), r, staging, targets, func(w Warning) { warnings = append(warnings, w) })
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 2 || plan[0].Path != "server.properties" || plan[1].Path != "ok.ini" {
		t.Fatalf("plan %+v", plan)
	}
	want := []Warning{{Path: "bad.toml", Key: "b", Code: CodeFailed}, {Path: "bad.xml", Key: "a", Code: CodeFailed}}
	if len(warnings) != len(want) || warnings[0] != want[0] || warnings[1] != want[1] {
		t.Fatalf("warnings %+v", warnings)
	}
	if err := Publish(context.Background(), r, staging, plan, func(int) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"bad.toml": files["bad.toml"], "bad.xml": files["bad.xml"], "ok.ini": "[s]\nk=2\n", "server.properties": "level=b\n"} {
		if got := content(t, dir, name); got != body {
			t.Errorf("%s = %q, want %q", name, got, body)
		}
	}
	if _, err := Plan(context.Background(), r, staging, targets); !errors.Is(err, ErrPatch) {
		t.Fatalf("Plan without warn: %v", err)
	}
}
