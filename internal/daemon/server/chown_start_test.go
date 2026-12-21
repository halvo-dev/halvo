package server

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// owners maps every entry below dir, dir included, to its lstat IDs.
func owners(t *testing.T, dir string) map[string][2]int {
	t.Helper()
	out := map[string][2]int{}
	err := filepath.WalkDir(dir, func(name string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(name)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			t.Fatal("no stat_t")
		}
		out[name] = [2]int{int(st.Uid), int(st.Gid)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Task: TASK-0621 AC-04
// With chown_on_start off (the contract default) a start runs no ownership
// pass and changes no owner. Turned on, every start runs the pass in the
// configuring step, even for a server without config files, logs its
// outcome once with the server ID, and a pass that cannot change an entry
// (an unprivileged test cannot chown) never fails the start.
func TestChownOnStartFollowsNodeSetting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		var logs syncBuffer
		e.o.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		foreign := fs.Owner{UID: fsOwner().UID + 1, GID: fsOwner().GID + 1}
		e.o.Egg.Roots = func(ctx context.Context, id string, quota int64) (*fs.Root, error) {
			return fs.New(ctx, e.volumes.Mountpoint(id), fs.Config{QuotaBytes: quota, Options: fs.Options{Owner: foreign, MinFreeBytes: 1}})
		}
		e.spec.ConfigFiles = nil
		e.restart(t)
		e.installed(t)
		dir := e.volumes.Mountpoint(e.spec.GetServerId())
		for _, name := range []string{"server.jar", "world/level.dat"} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		before := owners(t, dir)
		c := e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" || !got.ConfigDeadline.IsZero() {
			t.Fatalf("start without chown: %+v", got)
		}
		if out := logs.String(); strings.Contains(out, "chown on start") {
			t.Fatalf("an ownership pass ran with chown_on_start off: %s", out)
		}
		after := owners(t, dir)
		for name, ids := range before {
			if after[name] != ids {
				t.Fatalf("%s changed owner with chown_on_start off: %v -> %v", name, ids, after[name])
			}
		}
		if err := e.s.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{SettingsRevision: 1, ChownOnStart: true}); err != nil {
			t.Fatal(err)
		}
		e.send(t, "stop")
		synctest.Wait()
		c = e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" || got.ConfigDeadline.IsZero() {
			t.Fatalf("start with chown: %+v", got)
		}
		out := logs.String()
		if strings.Count(out, `"msg":"chown on start`) != 1 || !strings.Contains(out, `"server_id":"`+e.spec.GetServerId()+`"`) || !strings.Contains(out, `"entries":3`) {
			t.Fatalf("no chown on start record naming the server: %s", out)
		}
	})
}
