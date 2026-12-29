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

// TestAttackDenylistSurvivesReopen (review H1): the list belongs to the
// server's DenylistSource, so a root re-opened for the server (idle close,
// generation retire, daemon restart) enforces it from its first operation.
func TestAttackDenylistSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	src := NewDenylistSource()
	d, err := CompileDenylist([]string{"secret.yml"})
	must(t, err)
	src.Set(d)
	cfg := Config{QuotaBytes: 8 << 20, Options: Options{MinFreeBytes: 1, Owner: testOwner()}, Denylist: src}
	first, err := New(ctx, dir, cfg)
	must(t, err)
	must(t, first.Create(BypassDenylist(ctx), "secret.yml", strings.NewReader("s"), 1, 0o600))
	_, err = first.Open(ctx, "secret.yml", 0)
	wantDenied(t, "first root", err)
	must(t, first.Close(ctx))
	second, err := New(ctx, dir, cfg)
	must(t, err)
	defer func() { must(t, second.Close(ctx)) }()
	_, err = second.Open(ctx, "secret.yml", 0)
	wantDenied(t, "re-opened root", err)
	if second.Denylist() != d {
		t.Fatal("the re-opened root does not see the server's list")
	}
	// A swap through the source reaches every root of the server.
	src.Set(nil)
	f, err := second.Open(ctx, "secret.yml", 0)
	must(t, err)
	must(t, f.Close())
}

// TestAttackDenylistPending: a root whose server source was never Set fails
// closed for every tenant operation (review H1); metadata, the bypass and
// trusted roots without a source are unaffected.
func TestAttackDenylistPending(t *testing.T) {
	ctx := context.Background()
	pending := NewDenylistSource()
	r, dir := fixture(t, Config{Denylist: pending})
	must(t, os.Mkdir(filepath.Join(dir, "d"), 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "d", "f"), []byte("x"), 0o600))
	src := func() io.Reader { return strings.NewReader("x") }
	_, openErr := r.Open(ctx, "d/f", 0)
	_, readDirErr := r.ReadDir(ctx, "d", 0, 10)
	_, openDirErr := r.OpenDir(ctx, "d")
	_, _, copyErr := r.CopyFile(ctx, "d/f")
	_, searchErr := r.Search(ctx, ".", SearchOptions{Query: "abc"})
	for name, err := range map[string]error{
		"open": openErr, "readdir": readDirErr, "opendir": openDirErr, "copy": copyErr, "search": searchErr,
		"create":    r.Create(ctx, "new", src(), 1, 0o600),
		"writefile": r.WriteFile(ctx, "d/f", src(), 1, 0o600),
		"mkdir":     r.Mkdir(ctx, "e", 0o700),
		"rename":    r.Rename(ctx, "d/f", "g"),
		"remove":    r.Remove(ctx, "d/f"),
		"removeall": r.RemoveAll(ctx, "d"),
		"chmod":     r.Chmod(ctx, "d/f", 0o644),
		"chtimes":   r.Chtimes(ctx, "d/f", time.Unix(1, 0), time.Unix(1, 0)),
		"check":     r.CheckDenied(ctx, "d/f", false),
	} {
		if !errors.Is(err, ErrDenylistPending) || !errors.Is(err, ErrDenied) {
			t.Fatalf("%s: %v, want ErrDenylistPending", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "d", "f")); err != nil {
		t.Fatal("a pending root changed a file:", err)
	}
	if _, err := r.Lstat(ctx, "d/f"); err != nil {
		t.Fatal("metadata refused while pending:", err)
	}
	f, err := r.Open(BypassDenylist(ctx), "d/f", 0)
	must(t, err)
	must(t, f.Close())
	// Loading ends the pending state.
	pending.Set(nil)
	f, err = r.Open(ctx, "d/f", 0)
	must(t, err)
	must(t, f.Close())
	// A trusted root without a source enforces nothing.
	trusted, err := New(ctx, t.TempDir(), Config{QuotaBytes: 8 << 20, Options: Options{MinFreeBytes: 1, Owner: testOwner()}})
	must(t, err)
	defer func() { must(t, trusted.Close(ctx)) }()
	must(t, trusted.Create(ctx, "x", src(), 1, 0o600))
	if trusted.Denylist() != nil {
		t.Fatal("a root without a source has a list")
	}
}

// TestAttackDenylistPublishStaging (review L2): PublishStaging itself refuses
// a denied destination or a denied entry under it, whatever its caller
// checked.
func TestAttackDenylistPublishStaging(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		patterns []string
		dest     string
		entry    string
	}{
		"denied entry":       {[]string{"evil.jar"}, "out", "plugins/evil.jar"},
		"anchored entry":     {[]string{"/out/plugins/"}, "out", "plugins/a.txt"},
		"denied destination": {[]string{"/out/"}, "out", "a.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			src := NewDenylistSource()
			r, _ := recoveryFixture(t, dir, newManifest(), Config{Denylist: src})
			src.Set(nil)
			rec, err := r.CreateStaging(ctx, "publish-deny")
			must(t, err)
			if i := strings.LastIndexByte(c.entry, '/'); i >= 0 {
				must(t, r.StagingMkdirAll(ctx, rec, c.entry[:i], 0))
			}
			must(t, r.StagingCreate(ctx, rec, c.entry, strings.NewReader("x"), 1, 0o600))
			d, err := CompileDenylist(c.patterns)
			must(t, err)
			src.Set(d)
			wantDenied(t, "publish", r.PublishStaging(ctx, rec, c.dest))
			if _, err := os.Lstat(filepath.Join(dir, c.dest)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a denied staging tree was published:", err)
			}
			src.Set(nil)
			must(t, r.PublishStaging(ctx, rec, c.dest))
			if _, err := os.Lstat(filepath.Join(dir, c.dest, c.entry)); err != nil {
				t.Fatal(err)
			}
		})
	}
}
