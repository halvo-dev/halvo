//go:build linux && halvo_root

package platform

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/resources"
	"golang.org/x/sys/unix"
)

// rmSystem runs rm and rmdir for real (the paths are in the test's tmpfs)
// and only records systemctl and dpkg.
type rmSystem struct{ recordSystem }

func (r *rmSystem) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "rm" || name == "rmdir" {
		r.calls = append(r.calls, name+" "+strings.Join(args, " "))
		return exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // fixed tools on test paths
	}
	return r.recordSystem.Run(ctx, name, args...)
}

func mountPoints(t *testing.T) []string {
	t.Helper()
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	table, err := resources.ParseMountinfo(f)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range table {
		out = append(out, m.MountPoint)
	}
	return out
}

func mustMount(t *testing.T, source, target, fstype string, flags uintptr) {
	t.Helper()
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(source, target, fstype, flags, ""); err != nil {
		t.Fatalf("mount %s: %v", target, err)
	}
}

// TASK-0257 AC-01: the per-server quota self bind mounts (quota.Ensure:
// MS_BIND of servers/<id> onto itself) used to survive --purge: rm
// --one-file-system emptied them but could not remove the mount points, so
// the servers directory stayed and a re-install found the stale mounts.
// With real mounts in a private tmpfs, --purge now unmounts every mount
// below the deleted paths and the staging directory (self binds, a stacked
// bind, a nested tmpfs, a staging bind), deletes the directories, and
// leaves the mount at the servers directory itself and a mount outside
// every prefix alone.
func TestUninstallPurgeUnmountsRealMounts(t *testing.T) {
	base := t.TempDir()
	mustMount(t, "tmpfs", base, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV)
	t.Cleanup(func() { _ = unix.Unmount(base, unix.MNT_DETACH) })
	if err := unix.Mount("", base, "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	dir := func(p string) string { return filepath.Join(base, p) }
	for _, d := range []string{"state", "servers", "backups", "logs", "volumes", "upd", "staging", "outside", "admin"} {
		if err := os.MkdirAll(dir(d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A mount at a configured directory itself (a dedicated disk for the
	// backups) stays mounted; rm then reports that it cannot remove the
	// mount point itself, which the exit code shows.
	mustMount(t, "tmpfs", dir("backups"), "tmpfs", unix.MS_NOSUID|unix.MS_NODEV)
	for _, s := range []string{"srv_a", "srv_b"} {
		if err := os.MkdirAll(dir("servers/"+s+"/data"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir("servers/"+s+"/data/world.dat"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		mustMount(t, dir("servers/"+s), dir("servers/"+s), "", unix.MS_BIND)
	}
	mustMount(t, dir("servers/srv_a"), dir("servers/srv_a"), "", unix.MS_BIND) // stacked
	mustMount(t, "tmpfs", dir("servers/srv_b/data/tmp"), "tmpfs", 0)           // nested
	mustMount(t, dir("admin"), dir("staging/srv_a/m1"), "", unix.MS_BIND)      // staging mount
	mustMount(t, dir("admin"), dir("outside/m"), "", unix.MS_BIND)             // outside every prefix
	if err := os.WriteFile(dir("admin/keep.txt"), []byte("admin data"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse([]string{"uninstall", "--purge", "--state-dir", dir("state"), "--servers-dir", dir("servers"), "--backups-dir", dir("backups"),
		"--install-log-dir", dir("logs"), "--volume-dir", dir("volumes"), "--update-dir", dir("upd"), "--mount-staging-dir", dir("staging")})
	if err != nil {
		t.Fatal(err)
	}
	run := func() (int, string) {
		var out bytes.Buffer
		o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: &rmSystem{}, Containers: &fakeContainers{}, PanelInstalled: noPanel,
			EnvFile: dir("missing.env"), TLSDir: dir("missing-tls"), InstallLog: dir("missing.log")}
		return Uninstall(t.Context(), o), out.String()
	}
	code, out := run()
	if code != 1 || !strings.Contains(out, "delete "+dir("backups")+" failed") {
		t.Fatalf("exit %d: %s", code, out)
	}
	var below []string
	for _, mp := range mountPoints(t) {
		if strings.HasPrefix(mp, dir("servers")+"/") || strings.HasPrefix(mp, dir("staging")+"/") {
			below = append(below, mp)
		}
	}
	if len(below) != 0 {
		t.Fatalf("still mounted after --purge: %q\n%s", below, out)
	}
	mps := mountPoints(t)
	for _, keep := range []string{dir("backups"), dir("outside/m"), base} {
		if !slices.Contains(mps, keep) {
			t.Fatalf("%s was unmounted:\n%s", keep, out)
		}
	}
	// The servers directory is gone; the admin source is not.
	if _, err := os.Lstat(dir("servers")); !os.IsNotExist(err) {
		t.Fatalf("servers directory still there (%v):\n%s", err, out)
	}
	if b, err := os.ReadFile(dir("admin/keep.txt")); err != nil || string(b) != "admin data" {
		t.Fatalf("admin data: %q %v", b, err)
	}
	// Idempotent: a second purge finds nothing to unmount (only the
	// backups mount point is left to report).
	if code, out = run(); code != 1 || strings.Contains(out, "unmounted ") || strings.Contains(out, "unmount failed") {
		t.Fatalf("second run: exit %d: %s", code, out)
	}
}
