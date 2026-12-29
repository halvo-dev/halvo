//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// denyFixture is a root with config/secret.yml (denied), config/ok.yml,
// keys/ (a denied directory) and data/inner/token.txt (denied anywhere).
func denyFixture(t *testing.T) (*Root, string) {
	t.Helper()
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	for _, d := range []string{"config", "keys", "data", "data/inner"} {
		must(t, r.Mkdir(ctx, d, 0o700))
	}
	for name, body := range map[string]string{
		"config/secret.yml":    "secret",
		"config/ok.yml":        "ok",
		"keys/id":              "key",
		"data/inner/token.txt": "token",
		"data/plain.txt":       "plain",
	} {
		must(t, r.Create(ctx, name, strings.NewReader(body), int64(len(body)), 0o600))
	}
	d, err := CompileDenylist([]string{"config/secret.yml", "keys/", "token.txt"})
	must(t, err)
	setDenylist(r, d)
	return r, dir
}

// setDenylist installs d in the fixture root's server source.
func setDenylist(r *Root, d *Denylist) { r.cfg.Denylist.Set(d) }

func wantDenied(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("%s: got %v, want ErrDenied", what, err)
	}
}

// TestAttackDenylistOperations: every tenant operation refuses a denied path
// (SPEC-0014 D15, AC-03; T-R02), and nothing changed on disk.
// AC: SPEC-0014 AC-03
func TestAttackDenylistOperations(t *testing.T) {
	r, dir := denyFixture(t)
	ctx := context.Background()
	src := func() io.Reader { return strings.NewReader("x") }
	_, err := r.Open(ctx, "config/secret.yml", 0)
	wantDenied(t, "open", err)
	_, err = r.Open(ctx, "keys/id", 0)
	wantDenied(t, "open below a denied directory", err)
	_, err = r.ReadDir(ctx, "keys", 0, 10)
	wantDenied(t, "readdir", err)
	_, err = r.OpenDir(ctx, "keys")
	wantDenied(t, "opendir", err)
	wantDenied(t, "writefile", r.WriteFile(ctx, "config/secret.yml", src(), 1, 0o600))
	wantDenied(t, "create", r.Create(ctx, "data/token.txt", src(), 1, 0o600))
	wantDenied(t, "create below a denied directory", r.Create(ctx, "keys/new", src(), 1, 0o600))
	wantDenied(t, "mkdir", r.Mkdir(ctx, "keys/sub", 0o700))
	wantDenied(t, "mkdirall a denied name", r.MkdirAll(ctx, "x/keys", 0o700))
	wantDenied(t, "rename source", r.Rename(ctx, "config/secret.yml", "config/moved.yml"))
	wantDenied(t, "rename target", r.Rename(ctx, "config/ok.yml", "data/token.txt"))
	wantDenied(t, "rename a directory holding a denied file", r.Rename(ctx, "config", "settings"))
	wantDenied(t, "rename a directory with a denied descendant", r.Rename(ctx, "data", "archive"))
	wantDenied(t, "rename a denied directory", r.Rename(ctx, "keys", "public"))
	wantDenied(t, "remove", r.Remove(ctx, "config/secret.yml"))
	wantDenied(t, "removeall with a denied descendant", r.RemoveAll(ctx, "data"))
	wantDenied(t, "removeall a denied directory", r.RemoveAll(ctx, "keys"))
	wantDenied(t, "chmod", r.Chmod(ctx, "config/secret.yml", 0o644))
	wantDenied(t, "chmod a denied directory", r.Chmod(ctx, "keys", 0o755))
	wantDenied(t, "chtimes", r.Chtimes(ctx, "config/secret.yml", time.Unix(1, 0), time.Unix(1, 0)))
	wantDenied(t, "chtimes a denied directory", r.Chtimes(ctx, "keys", time.Unix(1, 0), time.Unix(1, 0)))
	_, _, err = r.CopyFile(ctx, "config/secret.yml")
	wantDenied(t, "copy source", err)
	wantDenied(t, "check", r.CheckDenied(ctx, "keys", true))
	// Nothing changed on disk.
	for _, name := range []string{"config/secret.yml", "keys/id", "data/inner/token.txt", "data/plain.txt"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Fatal(name, err)
		}
	}
	for _, name := range []string{"config/moved.yml", "settings", "archive", "public", "data/token.txt", "keys/new", "x"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(name, "exists:", err)
		}
	}
	// Metadata stays visible (the UI shows the entry), contents do not.
	if _, err := r.Lstat(ctx, "config/secret.yml"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stat(ctx, "keys"); err != nil {
		t.Fatal(err)
	}
	// Allowed neighbors work.
	if got := read(t, r, "config/ok.yml"); got != "ok" {
		t.Fatal(got)
	}
	must(t, r.Rename(ctx, "config/ok.yml", "config/fine.yml"))
	must(t, r.Remove(ctx, "data/plain.txt"))
}

// TestAttackDenylistRenameInto: a tree moved under the list must not place
// a denied file there (T-R02: upload elsewhere, then rename into place).
func TestAttackDenylistRenameInto(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.Mkdir(ctx, "upload", 0o700))
	must(t, r.Create(ctx, "upload/evil.jar", strings.NewReader("x"), 1, 0o600))
	d, err := CompileDenylist([]string{"/plugins/*.jar"})
	must(t, err)
	setDenylist(r, d)
	wantDenied(t, "move a directory so a descendant becomes denied", r.Rename(ctx, "upload", "plugins"))
	if _, err := os.Lstat(filepath.Join(dir, "plugins")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	must(t, r.Mkdir(ctx, "plugins", 0o700))
	wantDenied(t, "move a file into a denied name", r.Rename(ctx, "upload/evil.jar", "plugins/evil.jar"))
	must(t, r.Remove(ctx, "plugins"))
	// A directory holding only allowed names moves.
	must(t, r.Create(ctx, "upload/readme.txt", strings.NewReader("x"), 1, 0o600))
	must(t, r.Remove(ctx, "upload/evil.jar"))
	must(t, r.Rename(ctx, "upload", "plugins"))
}

// TestAttackDenylistAliases: a link or a second name never reaches a
// denied file (no follow mode, D45).
func TestAttackDenylistAliases(t *testing.T) {
	r, dir := denyFixture(t)
	ctx := context.Background()
	must(t, os.Symlink("config/secret.yml", filepath.Join(dir, "alias")))
	must(t, os.Symlink("keys", filepath.Join(dir, "keylink")))
	must(t, os.Link(filepath.Join(dir, "config/secret.yml"), filepath.Join(dir, "hard")))
	if _, err := r.Open(ctx, "alias", 0); !errors.Is(err, ErrSymlinkRefused) {
		t.Fatal("symlink alias:", err)
	}
	if _, err := r.Open(ctx, "keylink/id", 0); err == nil {
		t.Fatal("a path through a directory link opened")
	}
	if _, err := r.ReadDir(ctx, "keylink", 0, 10); err == nil {
		t.Fatal("a directory link listed")
	}
	if _, err := r.Open(ctx, "hard", 0); !errors.Is(err, ErrHardlinkRefused) {
		t.Fatal("hardlink alias:", err)
	}
	if _, _, err := r.CopyFile(ctx, "hard"); !errors.Is(err, ErrHardlinkRefused) {
		t.Fatal("copy of a hardlink alias:", err)
	}
	// Removing the alias name is allowed: it is not the denied path, and
	// unlinking a symlink never touches its target.
	must(t, r.Remove(ctx, "alias"))
	if _, err := os.Lstat(filepath.Join(dir, "config/secret.yml")); err != nil {
		t.Fatal(err)
	}
}

// TestDenylistBypass: only an explicit BypassDenylist context skips the
// list; EnforceDenylist (SFTP) restores it.
func TestDenylistBypass(t *testing.T) {
	r, _ := denyFixture(t)
	bypass := BypassDenylist(context.Background())
	if !DenylistBypassed(bypass) || DenylistBypassed(context.Background()) {
		t.Fatal("bypass flag")
	}
	f, err := r.Open(bypass, "config/secret.yml", 0)
	must(t, err)
	b, _ := io.ReadAll(f)
	must(t, f.Close())
	if string(b) != "secret" {
		t.Fatal(string(b))
	}
	must(t, r.CheckDenied(bypass, "keys", true))
	must(t, r.Chmod(bypass, "keys", 0o700))
	_, _, err = r.CopyFile(bypass, "config/secret.yml")
	must(t, err)
	enforced := EnforceDenylist(bypass)
	if DenylistBypassed(enforced) {
		t.Fatal("EnforceDenylist kept the bypass")
	}
	_, err = r.Open(enforced, "config/secret.yml", 0)
	wantDenied(t, "enforced after a bypass", err)
	must(t, r.RemoveAll(bypass, "keys"))
}

// TestDenylistLiveSwap: SetDenylist swaps atomically; a running operation
// keeps the list it started with, the next one sees the new list (D16).
func TestDenylistLiveSwap(t *testing.T) {
	r, _ := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.Create(ctx, "a.txt", strings.NewReader("hello"), 5, 0o600))
	f, err := r.Open(ctx, "a.txt", 0)
	must(t, err)
	d, err := CompileDenylist([]string{"*.txt"})
	must(t, err)
	setDenylist(r, d)
	if r.Denylist() != d {
		t.Fatal("Denylist")
	}
	b, err := io.ReadAll(f) // opened before the swap: keeps reading
	must(t, err)
	must(t, f.Close())
	if string(b) != "hello" {
		t.Fatal(string(b))
	}
	_, err = r.Open(ctx, "a.txt", 0)
	wantDenied(t, "after the swap", err)
	// A write that started before the swap publishes.
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	setDenylist(r, nil)
	go func() { done <- r.Create(ctx, "b.txt", pr, 2, 0o600) }()
	_, _ = pw.Write([]byte("h")) // the write is past its denylist check
	setDenylist(r, d)
	_, _ = pw.Write([]byte("i"))
	must(t, pw.Close())
	must(t, <-done)
	empty, err := CompileDenylist(nil)
	must(t, err)
	setDenylist(r, empty)
	if r.Denylist() != nil {
		t.Fatal("an empty list is stored as none")
	}
	if got := read(t, r, "b.txt"); got != "hi" {
		t.Fatal(got)
	}
}

// TestDenylistTreeBound: with an active list, a subtree too large to check
// is refused rather than moved or removed unchecked.
func TestDenylistTreeBound(t *testing.T) {
	cfg := Config{}
	cfg.Limits = DefaultLimits()
	cfg.Limits.WalkEntries = 3
	r, _ := fixture(t, cfg)
	ctx := context.Background()
	must(t, r.Mkdir(ctx, "big", 0o700))
	for _, n := range []string{"1", "2", "3", "4"} {
		must(t, r.Create(ctx, "big/"+n, strings.NewReader("x"), 1, 0o600))
	}
	d, err := CompileDenylist([]string{"never-present"})
	must(t, err)
	setDenylist(r, d)
	wantError(t, r.Rename(ctx, "big", "moved"), ErrLimitExceeded)
	wantError(t, r.RemoveAll(ctx, "big"), ErrLimitExceeded)
	setDenylist(r, nil)
	must(t, r.Rename(ctx, "big", "moved"))
}
