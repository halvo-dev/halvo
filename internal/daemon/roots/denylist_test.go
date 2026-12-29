package roots

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0014 D36 (AC-06): every root of a server gets the server's denylist
// source, set from the spec the acquisition is based on; a re-open keeps
// it, a spec change swaps it, a list fs refuses keeps the previous one, and
// a server whose list was never set fails closed.
// AC: SPEC-0014 AC-06
func TestDenylistCompiledFromTheSpecAndHandedToFS(t *testing.T) {
	f := newFixture(t)
	lists := NewDenylists(nil)
	f.reg.cfg.Denylists = lists
	ctx := context.Background()
	id := ids.New(ids.Server)
	f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, DiskBytes: 64 << 20, Generation: 1, Denylist: []string{"secret.yml"}}
	if err := os.MkdirAll(filepath.Join(f.base, id, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.base, id, "data", "secret.yml"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.base, id, "data", "ok.yml"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(name string) error {
		root, release, err := f.reg.Acquire(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		r, err := root.Open(ctx, name, 1<<20)
		if err == nil {
			_ = r.Close()
		}
		return err
	}
	if err := read("secret.yml"); !errors.Is(err, fs.ErrDenied) {
		t.Fatal("denied file read", err)
	}
	if err := read("ok.yml"); err != nil {
		t.Fatal(err)
	}
	if f.opened[0].Denylist == nil || f.opened[0].Denylist != lists.Source(id) {
		t.Fatal("root opened without the server's source")
	}
	// A SyncServer pushes the new list (the manager's Options.Denylist);
	// an acquisition that read the older spec never reverts it.
	lists.Set(id, 2, nil)
	if err := read("secret.yml"); err != nil {
		t.Fatal("after the swap (stale acquisition of generation 1)", err)
	}
	f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, DiskBytes: 64 << 20, Generation: 2}
	if err := read("secret.yml"); err != nil {
		t.Fatal("after the swap", err)
	}
	// A list fs refuses keeps the previous one.
	src := lists.Source(id)
	lists.Set(id, 3, []string{"ok.yml"})
	lists.Set(id, 4, []string{"bad\x00"})
	if d, _ := src.Load(); d == nil || !d.Match("ok.yml", false) {
		t.Fatal("refused list replaced the previous one")
	}
	// Never set: pending, every tenant operation fails closed.
	pending := NewDenylists(nil).Source(ids.New(ids.Server))
	if _, loaded := pending.Load(); loaded {
		t.Fatal("new source not pending")
	}
}

// A panel that was restored gives a generation again, or a lower one. Its list
// counts then, for a new session and for one that is open, and until it comes the
// list from before stays in force.
//
// Task: TASK-0717 AC-02
func TestDenylistAfterARestoreOfThePanel(t *testing.T) {
	for name, generation := range map[string]uint64{"a lower generation": 5, "the same generation again": 7} {
		for _, held := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", a session is open", false: ", no session is open"}[held], func(t *testing.T) {
				f := newFixture(t)
				lists := NewDenylists(nil)
				f.reg.cfg.Denylists = lists
				ctx, id := t.Context(), ids.New(ids.Server)
				if err := os.MkdirAll(filepath.Join(f.base, id, "data"), 0o700); err != nil {
					t.Fatal(err)
				}
				for _, file := range []string{"later.yml", "secret.yml"} {
					if err := os.WriteFile(filepath.Join(f.base, id, "data", file), []byte("x"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				denies := func(when string, root *fs.Root, denied, open string) {
					t.Helper()
					if r, err := root.Open(ctx, denied, 1<<20); !errors.Is(err, fs.ErrDenied) {
						t.Errorf("%s: %s is not denied: %v", when, denied, err)
						if err == nil {
							_ = r.Close()
						}
					}
					r, err := root.Open(ctx, open, 1<<20)
					if err != nil {
						t.Errorf("%s: %s: %v", when, open, err)
						return
					}
					_ = r.Close()
				}
				acquire := func(generation uint64, list string) (*fs.Root, func()) {
					t.Helper()
					f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, DiskBytes: 64 << 20, Generation: generation, Denylist: []string{list}}
					root, release, err := f.reg.Acquire(ctx, id)
					if err != nil {
						t.Fatal(err)
					}
					return root, release
				}
				before, release := acquire(7, "later.yml")
				if held {
					defer release()
				} else {
					release()
				}

				lists.TakeNext(id)
				if held {
					denies("before the spec of the panel", before, "later.yml", "secret.yml")
				}
				lists.Set(id, generation, []string{"secret.yml"})
				root, release := acquire(generation, "secret.yml")
				defer release()
				denies("a new session", root, "secret.yml", "later.yml")
				if held {
					denies("the open session", before, "secret.yml", "later.yml")
				}
				lists.Set(id, generation-1, []string{"later.yml"})
				denies("after a late older list", root, "secret.yml", "later.yml")
			})
		}
	}
}
