//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type snapshotEntry struct {
	Mode    iofs.FileMode
	ModTime int64
	Data    string
}

func outsideTree(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	anchor, err := os.OpenRoot(dir)
	must(t, err)
	defer func() { must(t, anchor.Close()) }()
	for _, name := range []string{"marker", "created", "moved"} {
		must(t, anchor.WriteFile(name, []byte("outside-"+name), 0600))
		must(t, anchor.Chmod(name, 0640)) // distinct from every mutation's 0600
	}
	must(t, anchor.Mkdir("sub", 0700))
	must(t, anchor.WriteFile("sub/keep", []byte("outside-sub"), 0600))
	must(t, anchor.Chmod("sub/keep", 0640))
	return dir
}

func snapshot(t testing.TB, dir string) map[string]snapshotEntry {
	t.Helper()
	root, err := os.OpenRoot(dir)
	must(t, err)
	defer func() { must(t, root.Close()) }()
	result := make(map[string]snapshotEntry)
	must(t, iofs.WalkDir(root.FS(), ".", func(name string, e iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		record := snapshotEntry{Mode: info.Mode(), ModTime: info.ModTime().UnixNano()}
		if info.Mode().IsRegular() {
			b, err := root.ReadFile(name)
			if err != nil {
				return err
			}
			record.Data = string(b)
		}
		result[name] = record
		return nil
	}))
	return result
}

func assertSnapshot(t testing.TB, dir string, before map[string]snapshotEntry) {
	t.Helper()
	if after := snapshot(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatalf("outside tree changed: before=%v after=%v", before, after)
	}
}

// The first symlink phase is held until a definite refusal is observed. Later
// phases race freely with operations, bounded by the caller's sequence/stop.
func swapDirectory(t testing.TB, r *Root, dir, outside string) func() {
	t.Helper()
	ready, ack, stop, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	errorsCh := make(chan error, 1)
	live, park := filepath.Join(dir, "live"), filepath.Join(dir, "park")
	must(t, os.Symlink(outside, park))
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := exchangeEntries(live, park); err != nil {
				errorsCh <- err
				return
			}
			if i == 0 {
				close(ready)
				select {
				case <-ack:
				case <-stop:
				}
			}
			if err := exchangeEntries(live, park); err != nil {
				errorsCh <- err
				return
			}
		}
	}()
	var once sync.Once
	finish := func() {
		once.Do(func() {
			close(stop)
			<-done
			select {
			case err := <-errorsCh:
				t.Error(err)
			default:
			}
		})
	}
	t.Cleanup(finish)
	select {
	case <-ready:
	case err := <-errorsCh:
		t.Fatal(err)
	}
	_, err := r.Stat(context.Background(), "live/marker")
	wantError(t, err, ErrSymlinkRefused)
	close(ack)
	return finish
}

func TestAttackDirectorySwap(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 32 << 20})
	outside := outsideTree(t)
	before := snapshot(t, outside)
	must(t, r.Mkdir(context.Background(), "live", 0700))
	must(t, r.WriteFile(context.Background(), "live/marker", strings.NewReader("inside"), 6, 0600))
	stop := swapDirectory(t, r, dir, outside)
	refusals := 1 // the helper proves a real symlink phase before the free race
	observe := func(err error) {
		if errors.Is(err, ErrSymlinkRefused) {
			refusals++
		}
	}
	for i := 0; i < 1000; i++ {
		ctx := context.Background()
		reader, err := r.Open(ctx, "live/marker", 0)
		observe(err)
		if err == nil {
			b, e := io.ReadAll(reader)
			must(t, e)
			must(t, reader.Close())
			if string(b) != "inside" {
				t.Fatalf("escaped read: %q", b)
			}
		}
		observe(r.Chmod(ctx, "live/marker", 0600))
		observe(r.Chtimes(ctx, "live/marker", time.Unix(1, 0), time.Unix(1, 0)))
		observe(r.Chtimes(ctx, "live", time.Unix(1, 0), time.Unix(1, 0))) // the swapped name itself
		observe(r.WriteFile(ctx, "live/created", strings.NewReader("inside"), 6, 0600))
		observe(r.WriteFile(ctx, "live/moved", strings.NewReader("inside"), 6, 0600))
		observe(r.Mkdir(ctx, "live/sub", 0700))
		observe(r.Rename(ctx, "live/created", "live/renamed"))
		observe(r.Remove(ctx, "live/moved"))
		observe(r.Remove(ctx, "live/renamed"))
		observe(r.RemoveAll(ctx, "live/sub"))
	}
	stop()
	if refusals < 1 {
		t.Fatal("did not observe the symlink race")
	}
	t.Logf("observed %d no-follow refusals", refusals)
	assertSnapshot(t, outside, before)
}
