//go:build linux && halvo_root

package server

import (
	"context"
	iofs "io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// Task: TASK-0621 AC-01
// Task: TASK-0621 AC-04
// Files and directories another UID created in the server root keep that
// owner through a start with chown_on_start off (only the config file the
// egg patch rewrites carries the container user's IDs); the next start with
// chown_on_start on hands the whole root, the root directory included, to
// the container user's mapped host IDs before the container starts.
func TestRootChownOnStart(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		owner := fs.Owner{UID: 4242, GID: 4243}
		e.o.Egg.Roots = func(ctx context.Context, id string, quota int64) (*fs.Root, error) {
			return fs.New(ctx, e.volumes.Mountpoint(id), fs.Config{QuotaBytes: quota, Options: fs.Options{Owner: owner, MinFreeBytes: 1}})
		}
		e.restart(t)
		e.installed(t)
		dir := e.volumes.Mountpoint(e.spec.GetServerId())
		for _, name := range []string{"server.properties", "server.jar", "world/level.dat", "world/region/r.0.0.mca", "private/secret"} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte("level=a\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err = iofs.WalkDir(root.FS(), ".", func(name string, _ iofs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return root.Lchown(name, 1234, 1235)
		}); err != nil {
			t.Fatal(err)
		}
		if err = root.Close(); err != nil {
			t.Fatal(err)
		}
		c := e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("start without chown: %+v", got)
		}
		patched := filepath.Join(dir, "server.properties")
		for name, ids := range owners(t, dir) {
			want := [2]int{1234, 1235}
			if name == patched {
				want = [2]int{owner.UID, owner.GID}
			}
			if ids != want {
				t.Errorf("chown_on_start off: %s owned by %v, want %v", name, ids, want)
			}
		}
		if err := e.s.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{SettingsRevision: 1, ChownOnStart: true}); err != nil {
			t.Fatal(err)
		}
		e.send(t, "stop")
		synctest.Wait()
		c = e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("start with chown: %+v", got)
		}
		for name, ids := range owners(t, dir) {
			if ids != [2]int{owner.UID, owner.GID} {
				t.Errorf("chown_on_start on: %s owned by %v", name, ids)
			}
		}
	})
}
