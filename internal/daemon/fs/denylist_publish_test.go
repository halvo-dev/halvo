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
)

// midway is a source that runs step between its two halves: the stream is open
// and holds no lock.
func midway(t *testing.T, step func()) io.Reader {
	t.Helper()
	return io.MultiReader(strings.NewReader("mi"), readerFunc(func([]byte) (int, error) {
		step()
		return 0, io.EOF
	}), strings.NewReader("ne"))
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// TestAttackDenylistAtPublication: a write publishes nothing when its folder is
// no longer at the path the denylist allowed (T-R02).
// Task: TASK-0694 AC-01
func TestAttackDenylistAtPublication(t *testing.T) {
	ctx := context.Background()
	for name, tt := range map[string]struct {
		list  []string // nil: the server has none
		admin bool     // the bypass of a dlb token
		step  func(*Root) error
		where string // the published file; "" = none
	}{
		"moved to a denied name": {[]string{"/cfg/a/f"}, false, func(r *Root) error { return r.Rename(ctx, "x", "cfg") }, ""},
		"moved to another name":  {[]string{"/cfg/a/f"}, false, func(r *Root) error { return r.Rename(ctx, "x/a", "x/b") }, ""},
		"another folder at the path": {[]string{"/cfg/a/f"}, false, func(r *Root) error {
			return errors.Join(r.Rename(ctx, "x", "cfg"), r.MkdirAll(ctx, "x/a", 0o755))
		}, ""},
		"moved and back": {[]string{"/cfg/a/f"}, false, func(r *Root) error {
			return errors.Join(r.Rename(ctx, "x", "cfg"), r.Rename(ctx, "cfg", "x"))
		}, "x/a/f"},
		"not moved":   {[]string{"/cfg/a/f"}, false, func(r *Root) error { return r.Rename(ctx, "y", "z") }, "x/a/f"},
		"no list":     {nil, false, func(r *Root) error { return r.Rename(ctx, "x", "cfg") }, "cfg/a/f"},
		"admin (dlb)": {[]string{"/cfg/a/f"}, true, func(r *Root) error { return r.Rename(ctx, "x", "cfg") }, "cfg/a/f"},
		"list set later on": {nil, false, func(r *Root) error {
			d, err := CompileDenylist([]string{"/x/a/f"}) // a running write keeps its list (D16)
			setDenylist(r, d)
			return err
		}, "x/a/f"},
	} {
		for op, write := range map[string]func(*Root, context.Context, io.Reader) error{
			"create": func(r *Root, ctx context.Context, src io.Reader) error {
				return r.Create(ctx, "x/a/f", src, SizeUnknown, 0o600)
			},
			"write": func(r *Root, ctx context.Context, src io.Reader) error {
				return r.WriteFile(ctx, "x/a/f", src, 4, 0o600)
			},
		} {
			t.Run(name+"/"+op, func(t *testing.T) {
				r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
				must(t, r.MkdirAll(ctx, "x/a", 0o755))
				must(t, r.Mkdir(ctx, "y", 0o755))
				if tt.list != nil {
					d, err := CompileDenylist(tt.list)
					must(t, err)
					setDenylist(r, d)
				}
				wctx := ctx
				if tt.admin {
					wctx = BypassDenylist(ctx)
				}
				err := write(r, wctx, midway(t, func() { must(t, tt.step(r)) }))
				if tt.where == "" && !errors.Is(err, ErrNotFound) || tt.where != "" && err != nil {
					t.Errorf("write: %v", err)
				}
				var files []string
				must(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
					if err == nil && !d.IsDir() {
						rel, _ := filepath.Rel(dir, p)
						files = append(files, rel)
					}
					return err
				}))
				if got := strings.Join(files, " "); got != tt.where {
					t.Errorf("files %q, want %q", got, tt.where)
				}
			})
		}
	}
}

// TestAttackCopyWhileItsFolderIsRenamed: a copy publishes nothing either.
// Task: TASK-0694 AC-02 (T-R02)
func TestAttackCopyWhileItsFolderIsRenamed(t *testing.T) {
	ctx := context.Background()
	r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
	must(t, r.Mkdir(ctx, "x", 0o755))
	must(t, r.Create(ctx, "x/f.txt", strings.NewReader("mine"), 4, 0o600))
	copied := CopyName("f.txt", 1)
	d, err := CompileDenylist([]string{"/cfg/" + strings.ReplaceAll(copied, " ", "\\ ")})
	must(t, err)
	setDenylist(r, d)
	if err := r.CheckDenied(ctx, "cfg/"+copied, false); !errors.Is(err, ErrDenied) {
		t.Fatal("the name is not denied", err)
	}
	write, renamed := writeContent, false
	defer func() { writeContent = write }()
	writeContent = func(f *os.File, p []byte) (int, error) {
		if !renamed {
			renamed = true
			must(t, r.Rename(ctx, "x", "cfg"))
		}
		return write(f, p)
	}
	if _, _, err := r.CopyFile(ctx, "x/f.txt"); !errors.Is(err, ErrNotFound) || !renamed {
		t.Errorf("copy: %v, renamed %v", err, renamed)
	}
	if _, err := os.Lstat(filepath.Join(dir, "cfg", copied)); !os.IsNotExist(err) {
		t.Errorf("denied file: %v", err)
	}
}
