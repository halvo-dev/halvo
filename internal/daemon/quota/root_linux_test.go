//go:build linux && halvo_root

package quota

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

func rootCommand(t *testing.T, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
	defer cancel()
	var command *exec.Cmd
	switch name {
	case "mkfs.xfs":
		command = exec.CommandContext(ctx, "mkfs.xfs", args...) // #nosec G204 -- root test only, constant executable and task-owned temporary image after --.
	case "mkfs.ext4":
		command = exec.CommandContext(ctx, "mkfs.ext4", args...) // #nosec G204 -- root test only, constant executable and task-owned temporary image after --.
	case "losetup":
		command = exec.CommandContext(ctx, "losetup", args...) // #nosec G204 -- root test only, task-owned image or loop device returned by this test's allocation.
	default:
		t.Fatalf("unexpected test executable: %s", name)
	}
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}
func filesystem(t *testing.T, kind string) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	dir := t.TempDir()
	mount := filepath.Join(dir, "mount")
	if err := os.Mkdir(mount, 0700); err != nil {
		t.Fatal(err)
	}
	if kind == "tmpfs" {
		if err := unix.Mount("tmpfs", mount, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "size=256m,mode=0700"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := unix.Unmount(mount, unix.MNT_DETACH); err != nil {
				t.Error(err)
			}
		})
		return mount
	}
	image, err := os.CreateTemp(dir, "disk-")
	if err != nil {
		t.Fatal(err)
	}
	size := int64(2 << 30)
	if kind == "xfs-small" {
		size = 512 << 20
	}
	if err = image.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err = image.Close(); err != nil {
		t.Fatal(err)
	}
	fsType, opts := "ext4", "prjquota"
	switch kind {
	case "xfs", "xfs-small":
		fsType = "xfs"
		rootCommand(t, "mkfs.xfs", "-f", "--", image.Name())
	case "ext4":
		rootCommand(t, "mkfs.ext4", "-F", "-O", "project,quota", "--", image.Name())
	case "ext4-no-project":
		rootCommand(t, "mkfs.ext4", "-F", "-O", "^project", "--", image.Name())
		opts = ""
	default:
		t.Fatal(kind)
	}
	loop := rootCommand(t, "losetup", "--find", "--show", "--", image.Name())
	t.Cleanup(func() { rootCommand(t, "losetup", "--detach", loop) })
	if err = unix.Mount(loop, mount, fsType, unix.MS_NOSUID|unix.MS_NODEV, opts); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Unmount(mount, unix.MNT_DETACH); err != nil {
			t.Error(err)
		}
	})
	return mount
}
func rootConfig(t *testing.T, mount string) Config {
	t.Helper()
	servers := filepath.Join(mount, "servers")
	if err := os.Mkdir(servers, 0700); err != nil {
		t.Fatal(err)
	}
	return Config{ServersDir: servers, FirstID: 1000000, LastID: 1000099, Owner: idmap.IDs{UID: 1000, GID: 1000}, Store: &memoryStore{rows: map[string]uint32{}}, UsernsRemap: true, ProjidPath: filepath.Join(t.TempDir(), "projid")}
}
func detectRoot(t *testing.T, c Config) *Manager {
	t.Helper()
	m, r, err := Detect(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	if r.Mode != ModeProjectQuota || r.ProbeError != "" {
		t.Fatalf("probe: %+v", r)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	return m
}
func actualProjidHash(t *testing.T) [32]byte {
	t.Helper()
	data, err := os.ReadFile("/etc/projid")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

// AC: SPEC-0004 AC-06
func TestKernelQuotaFilesystems(t *testing.T) {
	before := actualProjidHash(t)
	for _, kind := range []string{"xfs", "ext4", "ext4-no-project", "tmpfs"} {
		t.Run(kind, func(t *testing.T) {
			mount := filesystem(t, kind)
			c := rootConfig(t, mount)
			m, report, err := Detect(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := m.Close(); err != nil {
					t.Error(err)
				}
			}()
			if kind == "ext4-no-project" || kind == "tmpfs" {
				if m.Mode() != ModeMeasured {
					t.Fatal(report)
				}
				id := ids.New(ids.Server)
				if err = m.Provision(t.Context(), id, 1<<20); err != nil {
					t.Fatal(err)
				}
				s, err := m.Verify(t.Context(), id, 1<<20)
				if err != nil || !s.OK {
					t.Fatal(s, err)
				}
				return
			}
			if m.Mode() != ModeProjectQuota || report.ProbeError != "" {
				t.Fatal(report)
			}
			if id, ok, err := c.Store.Project(t.Context(), storedProbeKey(t, c.Store, c.LastID)); err != nil || !ok || id != c.LastID {
				t.Fatal(id, ok, err)
			}
			id := ids.New(ids.Server)
			if err = m.Provision(t.Context(), id, 4<<20); err != nil {
				t.Fatal(err)
			}
			if err = m.Provision(t.Context(), id, 4<<20); err != nil {
				t.Fatal(err)
			}
			status, err := m.Verify(t.Context(), id, 4<<20)
			if err != nil || !status.OK {
				t.Fatal(status, err)
			}
			used, limit, err := m.Usage(t.Context(), id)
			if err != nil || limit != 4<<20 || used < 0 {
				t.Fatal(used, limit, err)
			}
			for _, n := range []int64{8 << 20, 2 << 20} {
				if err = m.SetLimit(t.Context(), id, n); err != nil {
					t.Fatal(err)
				}
			}
			file, err := os.Create(filepath.Join(m.Dir(id), "payload"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = file.Write(make([]byte, 1<<20)); err != nil {
				t.Fatal(err)
			}
			if err = file.Sync(); err != nil {
				t.Fatal(err)
			}
			if err = file.Close(); err != nil {
				t.Fatal(err)
			}
			used, old, err := m.Usage(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if err = m.SetLimit(t.Context(), id, 1024); !errors.Is(err, ErrUsageAboveLimit) {
				t.Fatal(err)
			}
			_, limit, err = m.Usage(t.Context(), id)
			if err != nil || limit != old {
				t.Fatal(limit, old, err)
			}
			h, err := m.Committed(t.Context(), map[string]int64{id: old, ids.New(ids.Server): Unlimited}, "")
			if err != nil || h != max(int64(0), old-used) {
				t.Fatal(h, err)
			}
			if err = m.SetLimit(t.Context(), id, Unlimited); err != nil {
				t.Fatal(err)
			}
			_, limit, err = m.Usage(t.Context(), id)
			if err != nil || limit != 0 {
				t.Fatal(limit, err)
			}
			if _, _, err = m.Usage(t.Context(), ids.New(ids.Server)); !errors.Is(err, ErrNoProject) {
				t.Fatal(err)
			}
			// Root is not a valid enforcement probe on ext4 (CAP_SYS_RESOURCE).
			if kind == "ext4" {
				if err = m.SetLimit(t.Context(), id, used+4096); err != nil {
					t.Fatal(err)
				}
				f, e := os.Create(filepath.Join(m.Dir(id), "root-exempt"))
				if e != nil {
					t.Fatal(e)
				}
				_, e = f.Write(make([]byte, 2<<20))
				_ = f.Close()
				if e != nil {
					t.Fatalf("root writer unexpectedly limited: %v", e)
				}
			}
		})
	}
	if after := actualProjidHash(t); after != before {
		t.Fatal("/etc/projid changed")
	}
}

func TestKernelCrashTableAndReadOnlyVerify(t *testing.T) {
	for _, kind := range []string{"xfs", "ext4"} {
		t.Run(kind, func(t *testing.T) {
			mount := filesystem(t, kind)
			c := rootConfig(t, mount)
			m := detectRoot(t, c)
			for _, step := range []string{"directory", "bind", "mount", "row", "attribute", "limit"} {
				t.Run(step, func(t *testing.T) {
					id := ids.New(ids.Server)
					crash := errors.New("crash")
					m.cfg.Hook = func(s string) error {
						if s == step {
							return crash
						}
						return nil
					}
					if err := m.Provision(t.Context(), id, 8<<20); !errors.Is(err, crash) {
						t.Fatalf("hook %s: %v", step, err)
					}
					if step == "row" {
						f, e := m.open(id)
						if e != nil {
							t.Fatal(e)
						}
						a, e := m.k.attr(f)
						_ = f.Close()
						if e != nil || a.ID != 0 {
							t.Fatal("attribute preceded durable row", a, e)
						}
					}
					m.cfg.Hook = nil
					if err := m.Provision(t.Context(), id, 8<<20); err != nil {
						t.Fatal(err)
					}
					s, err := m.Verify(t.Context(), id, 8<<20)
					if err != nil || !s.OK {
						t.Fatal(s, err)
					}
					if n := mountCount(t, m.Dir(id)); n != 1 {
						t.Fatalf("hook %s: %d mounts at the data directory, want exactly one", step, n)
					}
				})
			}
			id := ids.New(ids.Server)
			if err := os.Mkdir(m.Dir(id), 0750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(m.Dir(id), "operator-copy"), []byte("copy"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := m.Provision(t.Context(), id, 8<<20); !errors.Is(err, ErrForeignProject) {
				t.Fatal("nonempty unowned directory adopted", err)
			}
			if err := m.Repair(t.Context(), id, 8<<20, fs.NewRepairGate(), fs.ScanBudget{}); err != nil {
				t.Fatal(err)
			}
			// Drift is reported by Verify without rewriting mount/attribute/limit.
			f, e := m.open(id)
			if e != nil {
				t.Fatal(e)
			}
			if e = m.k.assign(f, 1000080); e != nil {
				t.Fatal(e)
			}
			_ = f.Close()
			before := snapshot(t, m, id)
			s, err := m.Verify(t.Context(), id, 16<<20)
			after := snapshot(t, m, id)
			if err != nil || s.OK || !slices.Contains(s.Deviations, "attribute_differs") || before != after {
				t.Fatal(s, err, before, after)
			}
			if err = m.Repair(t.Context(), id, 16<<20, fs.NewRepairGate(), fs.ScanBudget{}); err != nil {
				t.Fatal(err)
			}
			// Repair recovers a reboot's missing self mount.
			if err = unix.Unmount(m.Dir(id), 0); err != nil {
				t.Fatal(err)
			}
			if err = m.Repair(t.Context(), id, 16<<20, fs.NewRepairGate(), fs.ScanBudget{}); err != nil {
				t.Fatal(err)
			}
			foreign := ids.New(ids.Server)
			if err = os.Mkdir(m.Dir(foreign), 0750); err != nil {
				t.Fatal(err)
			}
			f, e = m.open(foreign)
			if e != nil {
				t.Fatal(e)
			}
			e = m.k.assign(f, 1000081)
			_ = f.Close()
			if e != nil {
				t.Fatal(e)
			}
			if err = m.Repair(t.Context(), foreign, 8<<20, fs.NewRepairGate(), fs.ScanBudget{}); !errors.Is(err, ErrForeignProject) {
				t.Fatal(err)
			}
			stageID := ids.New(ids.Server)
			stage, err := m.Stage(t.Context(), stageID, 8<<20)
			if err != nil {
				t.Fatal(err)
			}
			var st unix.Stat_t
			if err = unix.Stat(stage, &st); err != nil || st.Uid != 0 || st.Gid != 0 || st.Mode&07777 != 0700 {
				t.Fatal(st, err)
			}
			if _, err = os.Stat(m.Dir(stageID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("Stage touched data directory", err)
			}
		})
	}
}
func snapshot(t *testing.T, m *Manager, id string) string {
	t.Helper()
	f, e := m.open(id)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = f.Close() }()
	a, e := m.k.attr(f)
	if e != nil {
		t.Fatal(e)
	}
	p, _, e := m.cfg.Store.Project(t.Context(), id)
	if e != nil {
		t.Fatal(e)
	}
	q, e := m.k.get(p)
	if e != nil {
		t.Fatal(e)
	}
	var st unix.Stat_t
	if e = unix.Fstat(int(f.Fd()), &st); e != nil {
		t.Fatal(e)
	}
	return fmt.Sprintf("%+v %+v %d:%d:%o:%v", a, q, st.Uid, st.Gid, st.Mode, st.Mtim)
}

// unmountBound is how long another process may keep the projid file busy. Such a
// use took at most a few milliseconds in the measurements (TASK-0732).
const unmountBound = 10 * time.Second

// unmountProjid unmounts the projid file. It fails at once if this process still
// has the file open, because that is a fault of the code under test. Any other
// process of the host that looks at the file or at all mounts, like df, makes the
// unmount busy for a moment, also from another mount namespace, so EBUSY is tried
// again until the bound is over.
func unmountProjid(t *testing.T, target string) {
	t.Helper()
	if open := openIn("self", target); len(open) > 0 {
		t.Fatalf("%s is still open in this process: %v", target, open)
	}
	bound := time.After(unmountBound)
	again := time.NewTicker(time.Millisecond)
	defer again.Stop()
	for {
		err := unix.Unmount(target, 0)
		if err == nil {
			return
		}
		if !errors.Is(err, unix.EBUSY) {
			t.Fatal(err)
		}
		select {
		case <-again.C:
		case <-bound:
			t.Fatalf("%s: %v for %v; held by %v", target, err, unmountBound, holders(target))
		}
	}
}

// openIn lists the descriptors and mappings that the process has of the file.
func openIn(pid, target string) []string {
	var open, links []string
	for _, dir := range []string{"fd", "map_files"} {
		entries, _ := os.ReadDir(filepath.Join("/proc", pid, dir)) // a process may have ended
		for _, e := range entries {
			links = append(links, filepath.Join("/proc", pid, dir, e.Name()))
		}
	}
	for _, link := range links {
		if name, err := os.Readlink(link); err == nil && name == target {
			open = append(open, link)
		}
	}
	return open
}

// holders names the processes that have the file open, and one process of every
// other mount namespace that has a copy of the mount.
func holders(target string) []string {
	var found []string
	own, _ := os.Readlink("/proc/self/ns/mnt")
	seen := map[string]bool{own: true}
	proc, err := os.OpenRoot("/proc")
	if err != nil {
		return []string{err.Error()}
	}
	defer func() { _ = proc.Close() }()
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid := e.Name()
		if _, err := strconv.Atoi(pid); err != nil {
			continue
		}
		command, _ := proc.ReadFile(filepath.Join(pid, "comm"))
		name := strings.TrimSpace(string(command)) + "(" + pid + ")"
		for _, link := range openIn(pid, target) {
			found = append(found, name+" "+link)
		}
		namespace, err := os.Readlink(filepath.Join("/proc", pid, "ns/mnt"))
		if err != nil || seen[namespace] {
			continue
		}
		seen[namespace] = true
		if mounts, _ := proc.ReadFile(filepath.Join(pid, "mountinfo")); strings.Contains(string(mounts), " "+target+" ") {
			found = append(found, "mount namespace of "+name)
		}
	}
	return found
}

func TestKernelProbeConflictAndReadOnlyProjid(t *testing.T) {
	for _, kind := range []string{"xfs", "ext4"} {
		t.Run(kind, func(t *testing.T) {
			mount := filesystem(t, kind)
			c := rootConfig(t, mount)
			for _, body := range []string{"operator:" + strconv.FormatUint(uint64(c.LastID), 10) + "\n", "malformed", strings.Repeat("x", 2<<20)} {
				if err := os.WriteFile(c.ProjidPath, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				if err := unix.Mount(c.ProjidPath, c.ProjidPath, "", unix.MS_BIND, ""); err != nil {
					t.Fatal(err)
				}
				if err := unix.Mount("", c.ProjidPath, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
					t.Fatal(err)
				}
				m, r, err := Detect(t.Context(), c)
				if err != nil {
					t.Fatal(err)
				}
				if r.Mode != ModeMeasured || r.ProbeError == "" {
					t.Fatal(r)
				}
				_ = m.Close()
				data, err := os.ReadFile(c.ProjidPath)
				if err != nil || string(data) != body {
					t.Fatal("projid changed", err)
				}
				unmountProjid(t, c.ProjidPath)
			}
			if err := os.WriteFile(c.ProjidPath, nil, 0600); err != nil {
				t.Fatal(err)
			}
			m := detectRoot(t, c)
			k := m.k.(*linuxKernel)
			leftover := filepath.Join(c.ServersDir, storedProbeKey(t, c.Store, c.LastID))
			if err := os.Mkdir(leftover, 0700); err != nil {
				t.Fatal(err)
			}
			folder, err := os.OpenRoot(leftover)
			if err != nil {
				t.Fatal(err)
			}
			pin, err := folder.Open(".")
			if err != nil {
				t.Fatal(err)
			}
			if err = k.assign(pin, c.LastID); err != nil {
				t.Fatal(err)
			}
			_ = pin.Close()
			file, err := folder.Create("probe")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = file.Write([]byte("interrupted probe")); err != nil {
				t.Fatal(err)
			}
			_ = file.Close()
			_ = folder.Close()
			if err = k.set(c.LastID, 1<<20); err != nil {
				t.Fatal(err)
			}
			recovered, r, err := Detect(t.Context(), c)
			if err != nil || r.Mode != ModeProjectQuota {
				t.Fatal(r, err)
			}
			_ = recovered.Close()
			if _, err = os.Stat(leftover); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("probe cleanup was not retried", err)
			}
			if err := k.set(c.LastID, 2<<20); err != nil {
				t.Fatal(err)
			}
			other, r, err := Detect(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			_ = other.Close()
			if r.Mode != ModeMeasured || r.ProbeError != ErrProbeIDConflict.Error() {
				t.Fatal(r)
			}
			q, err := k.get(c.LastID)
			if err != nil || q.Limit != 2<<20 {
				t.Fatal("foreign probe project changed", q, err)
			}
			previous := c.LastID
			c.LastID++
			_ = detectRoot(t, c)
			q, err = k.get(previous)
			if err != nil || q.Limit != 2<<20 {
				t.Fatal("range change altered the old reservation", q, err)
			}
		})
	}
}

// AC: SPEC-0004 AC-55
func TestKernelProjectBoundary(t *testing.T) {
	for _, kind := range []string{"xfs", "ext4"} {
		t.Run(kind, func(t *testing.T) {
			mount := filesystem(t, kind)
			m := detectRoot(t, rootConfig(t, mount))
			a, b := ids.New(ids.Server), ids.New(ids.Server)
			for _, id := range []string{a, b} {
				if err := m.Provision(t.Context(), id, 8<<20); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(m.Dir(id), "file"), []byte("data"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chown(filepath.Join(m.Dir(id), "file"), 1000, 1000); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(m.Dir(id), "dir"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chown(filepath.Join(m.Dir(id), "dir"), 1000, 1000); err != nil {
					t.Fatal(err)
				}
			}
			beforeA, _, e := m.Usage(t.Context(), a)
			if e != nil {
				t.Fatal(e)
			}
			beforeB, _, e := m.Usage(t.Context(), b)
			if e != nil {
				t.Fatal(e)
			}
			for _, pair := range [][2]string{{a, b}, {b, a}} {
				x, e := m.open(pair[0])
				if e != nil {
					t.Fatal(e)
				}
				y, e := m.open(pair[1])
				if e != nil {
					t.Fatal(e)
				}
				boundary(t, int(x.Fd()), int(y.Fd()))
				exe, e := os.Executable()
				if e != nil {
					t.Fatal(e)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				cmd := exec.CommandContext(ctx, "/proc/self/fd/5", "-test.run=^TestQuotaBoundaryHelper$")
				cmd.Env = append(os.Environ(), "HALVO_QUOTA_BOUNDARY=1")
				selfFD, e := unix.Open(exe, unix.O_RDONLY|unix.O_CLOEXEC, 0)
				if e != nil {
					t.Fatal(e)
				}
				self := os.NewFile(uintptr(selfFD), "boundary-executable")
				cmd.Path = "/proc/self/fd/5"
				cmd.ExtraFiles = []*os.File{x, y, self}
				cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1000, Gid: 1000}}
				out, e := cmd.CombinedOutput()
				_ = self.Close()
				cancel()
				_ = x.Close()
				_ = y.Close()
				if e != nil {
					t.Fatalf("container-user boundary: %v %s", e, out)
				}
			}
			afterA, _, e := m.Usage(t.Context(), a)
			if e != nil {
				t.Fatal(e)
			}
			afterB, _, e := m.Usage(t.Context(), b)
			if e != nil {
				t.Fatal(e)
			}
			if beforeA != afterA || beforeB != afterB {
				t.Fatal("boundary changed usage")
			}
		})
	}
}
func boundary(t *testing.T, a, b int) {
	t.Helper()
	for _, err := range []error{unix.Linkat(a, "file", b, "linked", 0), unix.Renameat(a, "file", b, "moved-file"), unix.Renameat(a, "dir", b, "moved-dir")} {
		if !errors.Is(err, unix.EXDEV) {
			t.Fatalf("cross-project operation: %v; want EXDEV", err)
		}
	}
}
func TestQuotaBoundaryHelper(t *testing.T) {
	if os.Getenv("HALVO_QUOTA_BOUNDARY") != "1" {
		return
	}
	if os.Geteuid() == 0 {
		t.Fatal("helper is root")
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	boundary(t, 3, 4)
}

func storedProbeKey(t *testing.T, store Store, id uint32) string {
	t.Helper()
	rows, err := store.Projects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for key, project := range rows {
		if project == id && validProbeKey(key) {
			return key
		}
	}
	t.Fatal("missing durable probe reservation")
	return ""
}

// mountCount counts mountinfo entries rooted at target (test helper; the
// daemon decides from statx/fstatfs of the top mount).
func mountCount(t *testing.T, target string) int {
	t.Helper()
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) > 4 && fields[4] == target {
			n++
		}
	}
	return n
}

// M1 of the TASK-0031 review: a crash between MS_BIND and the nosuid,nodev
// remount leaves a flagless bind. Verify reports it, Ensure only remounts it
// and never stacks another bind, however often it runs.
func TestKernelCrashAfterBindRepairsWithOneMount(t *testing.T) {
	for _, kind := range []string{"xfs", "ext4"} {
		t.Run(kind, func(t *testing.T) {
			mount := filesystem(t, kind)
			m := detectRoot(t, rootConfig(t, mount))
			// A bind inherits its parent's per-mount flags; clear nosuid,nodev on
			// the parent so the crashed bind really lacks them.
			if err := unix.Mount("", mount, "", unix.MS_REMOUNT|unix.MS_BIND, ""); err != nil {
				t.Fatal(err)
			}
			id := ids.New(ids.Server)
			crash := errors.New("crash")
			m.cfg.Hook = func(s string) error {
				if s == "bind" {
					return crash
				}
				return nil
			}
			if err := m.Provision(t.Context(), id, 8<<20); !errors.Is(err, crash) {
				t.Fatal(err)
			}
			m.cfg.Hook = nil
			if n := mountCount(t, m.Dir(id)); n != 1 {
				t.Fatalf("%d mounts after the crashed bind", n)
			}
			s, err := m.Verify(t.Context(), id, 8<<20)
			if err != nil || s.OK || !slices.Contains(s.Deviations, "mount_missing") {
				t.Fatal("flagless bind not reported", s, err)
			}
			if err = m.Provision(t.Context(), id, 8<<20); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				if err = m.Repair(t.Context(), id, 8<<20, fs.NewRepairGate(), fs.ScanBudget{}); err != nil {
					t.Fatal(err)
				}
			}
			if n := mountCount(t, m.Dir(id)); n != 1 {
				t.Fatalf("%d mounts after repair, want exactly one", n)
			}
			if s, err = m.Verify(t.Context(), id, 8<<20); err != nil || !s.OK {
				t.Fatal(s, err)
			}
		})
	}
}

// Minor 6 of the review: the self mount keeps the parent's per-mount atime
// and nosymfollow flags.
func TestSelfMountKeepsParentMountFlags(t *testing.T) {
	mount := filesystem(t, "xfs")
	m := detectRoot(t, rootConfig(t, mount))
	if err := unix.Mount("", mount, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOATIME|unix.MS_NOSYMFOLLOW, ""); err != nil {
		t.Fatal(err)
	}
	id := ids.New(ids.Server)
	if err := m.Provision(t.Context(), id, 8<<20); err != nil {
		t.Fatal(err)
	}
	var st unix.Statfs_t
	if err := unix.Statfs(m.Dir(id), &st); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []int64{unix.ST_NOSUID, unix.ST_NODEV, unix.ST_NOATIME, stNoSymfollow} {
		if st.Flags&flag == 0 {
			t.Fatalf("self mount flags %#x lack %#x", st.Flags, flag)
		}
	}
}
