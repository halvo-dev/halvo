//go:build linux && halvo_root

package datadir

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

type rootNode struct {
	m       *Manager
	q       *quota.Manager
	db      *store.Store
	ledger  *fs.Ledger
	servers string
	owner   idmap.IDs
}

func newRootNode(t *testing.T, kind string, remap bool) *rootNode {
	t.Helper()
	mount := testfs.Filesystem(t, kind, 2<<30)
	servers := filepath.Join(mount, "servers")
	if err := os.Mkdir(servers, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	owner := idmap.IDs{UID: 100988, GID: 100988}
	q, _, err := quota.Detect(t.Context(), quota.Config{ServersDir: servers, FirstID: 1000000, LastID: 1000999, Owner: owner, UsernsRemap: remap, Store: db, ProjidPath: filepath.Join(t.TempDir(), "projid"), MinFreeBytes: 64 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	ledger := fs.NewLedger()
	m := New(Config{Quota: q, Ledger: ledger, ServersDir: servers, Reserve: 64 << 20, Store: db})
	ledger.SetCommitments(servers, m.Provider)
	t.Cleanup(func() {
		entries, _ := os.ReadDir(servers)
		for _, e := range entries {
			_ = unix.Unmount(filepath.Join(servers, e.Name()), unix.MNT_DETACH)
		}
	})
	return &rootNode{m: m, q: q, db: db, ledger: ledger, servers: servers, owner: owner}
}

func mountOptions(t *testing.T, path string) (resources.Mount, bool) {
	t.Helper()
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	mounts, err := resources.ParseMountinfo(f)
	if err != nil {
		t.Fatal(err)
	}
	return resources.Top(mounts, path)
}

// AC-08: on XFS and ext4 with project quotas a created data directory has
// the owner, mode 0750, a nosuid,nodev self bind mount, a project with
// PROJINHERIT and the hard limit; after a simulated reboot Verify reports
// mount_missing (the server becomes quota_repair_pending) and the next
// start repairs it. On ext4 without project the mode is measured.
// AC: SPEC-0004 AC-08
func TestDataDirectoryRoot(t *testing.T) {
	for _, kind := range []string{testfs.XFS, testfs.Ext4, testfs.Ext4NoProject} {
		t.Run(kind, func(t *testing.T) {
			n := newRootNode(t, kind, true)
			wantMode := quota.ModeProjectQuota
			if kind == testfs.Ext4NoProject {
				wantMode = quota.ModeMeasured
			}
			if n.m.Mode() != wantMode {
				t.Fatal("mode", n.m.Mode())
			}
			ctx := context.Background()
			id := ids.New(ids.Server)
			if err := n.m.Create(ctx, id, 256<<20, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(n.servers, id)
			var st unix.Stat_t
			if err := unix.Stat(dir, &st); err != nil || st.Uid != 100988 || st.Mode&0o777 != 0o750 {
				t.Fatalf("owner/mode %+v %v", st, err)
			}
			mt, ok := mountOptions(t, dir)
			if !ok || !resources.HasOption(mt.Options, "nosuid") || !resources.HasOption(mt.Options, "nodev") {
				t.Fatal("self bind mount", mt)
			}
			if wantMode != quota.ModeMeasured {
				used, limit, err := n.q.Usage(ctx, id)
				if err != nil || limit != 256<<20 || used < 0 {
					t.Fatal("limit", used, limit, err)
				}
				root, err := fs.New(ctx, dir, fs.Config{QuotaBytes: 1 << 40, Options: fs.Options{Owner: fs.Owner{UID: 100988, GID: 100988}, MinFreeBytes: 1}})
				if err != nil {
					t.Fatal(err)
				}
				if p, err := root.ProjectID(); err != nil || p == 0 {
					t.Fatal("project", p, err)
				}
				_ = root.Close(ctx)
			}
			// Reboot simulation: the self bind mount is gone.
			if err := unix.Unmount(dir, unix.MNT_DETACH); err != nil {
				t.Fatal(err)
			}
			if err := n.m.Remount(ctx, id, 256<<20); err != nil || !n.m.RepairPending(id) {
				t.Fatal("mount_missing not pending", err)
			}
			if _, ok := mountOptions(t, dir); ok {
				t.Fatal("Verify mounted something")
			}
			if err := n.m.Prepare(ctx, id, 256<<20); err != nil || n.m.RepairPending(id) {
				t.Fatal("not repaired at start", err)
			}
			if _, ok := mountOptions(t, dir); !ok {
				t.Fatal("start did not remount")
			}
		})
	}
}

// AC-10 (root): parallel creates against a budget that fits exactly k
// quotas admit exactly k; after a restart the same budget holds without
// restored state.
// AC: SPEC-0004 AC-10
func TestAdmissionRoot(t *testing.T) {
	n := newRootNode(t, testfs.XFS, true)
	ctx := context.Background()
	capacity, free, err := statfs(n.servers)
	if err != nil {
		t.Fatal(err)
	}
	_ = capacity
	size := int64(128 << 20)
	k := int((free - (64 << 20)) / size)
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted := 0
	for range k + 4 {
		wg.Go(func() {
			if n.m.Create(ctx, ids.New(ids.Server), size, func() error { return nil }) == nil {
				mu.Lock()
				admitted++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if admitted != k {
		t.Fatalf("admitted %d, want %d", admitted, k)
	}
	// Restart: a new manager tracks the same servers from the store.
	ledger2 := fs.NewLedger()
	m2 := New(Config{Quota: n.q, Ledger: ledger2, ServersDir: n.servers, Reserve: 64 << 20, Store: n.db})
	ledger2.SetCommitments(n.servers, m2.Provider)
	projects, _ := n.db.Projects(ctx)
	for id := range projects {
		if ids.Valid(ids.Server, id) {
			m2.Track(id, size)
		}
	}
	if err = m2.Admit(ctx, ids.New(ids.Server), size); err == nil {
		t.Fatal("budget not held after a restart")
	}
	if err = m2.Admit(ctx, ids.New(ids.Server), size); !errors.Is(err, ErrReserveExceeded) {
		t.Fatal("unexpected admission error", err)
	}
}
