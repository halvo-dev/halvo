//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AC: SPEC-0003 AC-51
func FuzzPathResolution(f *testing.F) {
	for _, seed := range []string{"file", "../outside", "/etc/passwd", "a/../../outside", "\x00", "inside", "loop", "é", "e\u0301", "．．/outside", strings.Repeat("x", 4097), "/f.txt", "../f.txt", "sub/../../f.txt", "/", "loop/x", "/inside", "../inside", "/loop/x"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if len(name) > 8192 {
			return
		}
		r, dir := fixture(t, Config{})
		outside := outsideTree(t)
		before := snapshot(t, outside)
		must(t, os.Symlink(filepath.Join(outside, "marker"), filepath.Join(dir, "inside")))
		must(t, os.Symlink("loop", filepath.Join(dir, "loop")))
		_, err := r.DiskUsage(context.Background())
		must(t, err)
		err = r.WriteFile(context.Background(), name, strings.NewReader("payload"), 7, 0600)
		if err == nil && validate(name, false, r.cfg.Limits) != nil {
			t.Fatal("invalid path accepted", name)
		}
		reader, e := r.Open(context.Background(), name, 32)
		if e == nil {
			b, e := io.ReadAll(reader)
			must(t, e)
			must(t, reader.Close())
			if string(b) != "payload" {
				t.Fatalf("unexpected data: %q", b)
			}
		}
		_ = r.Chmod(context.Background(), name, 0600)
		_ = r.Remove(context.Background(), name)
		// The name as the target of a link (SPEC-0003 D56).
		must(t, os.Mkdir(filepath.Join(dir, "\x01dir"), 0o700))
		must(t, os.WriteFile(filepath.Join(dir, "f.txt"), nil, 0o600))
		if r.Symlink(context.Background(), name, "\x01dir/l") == nil {
			if _, err = os.Stat(filepath.Join(dir, "\x01dir/l")); err != nil {
				t.Fatalf("a link to %q reaches nothing: %v", name, err)
			}
			text, err := r.Readlink(context.Background(), "\x01dir/l")
			if err != nil || text == "" {
				t.Fatal(text, err)
			}
			at := dir
			for part := range strings.SplitSeq(path.Join("\x01dir", text), "/") {
				at = filepath.Join(at, part)
				if info, err := os.Lstat(at); err != nil || info.Mode()&os.ModeSymlink != 0 {
					t.Fatalf("a link to %q stores %q, which goes through a link: %v", name, text, err)
				}
			}
		}
		checkLinks(t, dir, "inside", "loop")
		assertSnapshot(t, outside, before)
	})
}

func FuzzOperations(f *testing.F) {
	f.Add("file", []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add("../outside", []byte{0, 3, 5, 7})
	f.Add("link", []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add("dir/file", []byte{0, 2, 4, 6, 8})
	f.Add("live/marker", []byte{128, 4, 5, 6, 3, 0, 7, 9})
	f.Add("live/moved", []byte{128, 5, 4, 6, 3})
	f.Fuzz(func(t *testing.T, name string, ops []byte) {
		if len(name) > 8192 || len(ops) > 32 {
			return
		}
		r, dir := fixture(t, Config{QuotaBytes: 256 << 10, Limits: Limits{WalkEntries: 128, RemoveEntries: 64}})
		outside := outsideTree(t)
		before := snapshot(t, outside)
		must(t, os.Symlink(filepath.Join(outside, "marker"), filepath.Join(dir, "link")))
		must(t, r.Mkdir(context.Background(), "dir", 0700))
		racing := len(ops) > 0 && ops[0]&128 != 0
		if racing {
			must(t, r.Mkdir(context.Background(), "live", 0700))
			must(t, r.Create(context.Background(), "live/marker", strings.NewReader("inside"), 6, 0600))
		}
		_, err := r.DiskUsage(context.Background())
		must(t, err)
		stop := func() {}
		if racing {
			stop = swapDirectory(t, r, dir, outside)
		}
		ctx := context.Background()
		targets := []string{"live/marker", "live/created", "live/moved", "live/sub", "live/renamed"}
		for _, raw := range ops {
			op := raw & 127
			target, renamed := name, "renamed"
			if racing {
				target = targets[int(op/10)%len(targets)]
				for _, candidate := range targets {
					if name == candidate {
						target = name
					}
				}
				renamed = "live/renamed"
			}
			switch op % 10 {
			case 0:
				_ = r.WriteFile(ctx, target, strings.NewReader("data"), 4, 0600)
			case 1:
				_ = r.Create(ctx, target, strings.NewReader("data"), 4, 0600)
			case 2:
				_ = r.MkdirAll(ctx, target, 0700)
			case 3:
				_ = r.Rename(ctx, target, renamed)
			case 4:
				_ = r.Chmod(ctx, target, 0600)
				_ = r.Chtimes(ctx, target, time.Unix(int64(raw), 0), time.Unix(int64(raw), 0))
			case 5:
				_ = r.Remove(ctx, target)
			case 6:
				_ = r.RemoveAll(ctx, target)
			case 7:
				reader, err := r.Open(ctx, target, 32)
				if err == nil {
					b, e := io.ReadAll(reader)
					must(t, e)
					must(t, reader.Close())
					if strings.Contains(string(b), "outside-") {
						t.Fatal("outside read")
					}
				}
			case 8:
				_, _ = r.ReadDir(ctx, target, 0, 8)
			case 9:
				_, _ = r.Stat(ctx, target)
				_ = r.Symlink(ctx, "/"+target, "made")
				_ = r.Symlink(ctx, "/dir", target)
				_, _ = r.Readlink(ctx, target)
			}
		}
		stop()
		checkLinks(t, dir, "link", "park", "live")
		usage, err := r.DiskUsage(ctx)
		if err != nil && !errors.Is(err, ErrLimitExceeded) {
			t.Fatal(err)
		}
		if err == nil && !racing && usage > r.cfg.QuotaBytes {
			t.Fatal("quota bypass", usage)
		}
		assertSnapshot(t, outside, before)
	})
}
