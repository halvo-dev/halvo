package platform

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"golang.org/x/sys/unix"
)

type fakeScratchDocker struct {
	support docker.ScratchSupport
	err     error
	hang    bool
	size    uint64
	probes  int
}

func (f *fakeScratchDocker) ProbeScratch(ctx context.Context, size uint64) (docker.ScratchSupport, error) {
	f.size = size
	f.probes++
	if f.hang {
		<-ctx.Done()
	}
	return f.support, f.err
}

func (f *fakeScratchDocker) ImageStore(context.Context) (docker.ImageStore, error) {
	return f.support.Store, f.err
}

func (*fakeScratchDocker) LayerBytes(context.Context, string) (uint64, error) { return 0, nil }

// D69, S-06: the budget of a writable installer is reserved on the filesystem
// that holds container layers, which with the containerd image store is not
// the one of Docker's data-root.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestAttackInstallerScratchDisks(t *testing.T) {
	c := config.Config{InstallerScratch: 4 << 30, DiskReserve: 1 << 30}
	free := func(bytes uint64) func(context.Context) (uint64, error) {
		return func(context.Context) (uint64, error) { return bytes, nil }
	}
	host := newContainerdHost(t)
	other, same := host.layers(), t.TempDir()
	graph, elsewhere := docker.ImageStore{Driver: "overlay2"}, docker.ImageStore{Driver: "elsewhere", Containerd: true}
	for name, tc := range map[string]struct {
		support  docker.ScratchSupport
		remapped bool
		dataRoot string
		paths    []string
		disks    int
		kernel   bool
		reason   string
	}{
		"kernel quota": {docker.ScratchSupport{Quota: true, Store: graph}, true, otherFilesystem, []string{otherFilesystem}, 1, true, ""},
		// Root in the container can take its files out of the quota (T-D08).
		"kernel quota that can be left": {docker.ScratchSupport{Quota: true, Store: graph}, false, otherFilesystem, []string{otherFilesystem}, 1, false, "userns-remap"},
		"no quota":                      {docker.ScratchSupport{Store: graph, Reason: "no quota"}, true, otherFilesystem, []string{otherFilesystem}, 1, false, "no quota"},
		"neither of them":               {docker.ScratchSupport{Store: graph, Reason: "no quota"}, false, otherFilesystem, []string{otherFilesystem}, 1, false, "no quota"},
		"image store elsewhere":         {docker.ScratchSupport{Store: containerd, Reason: "no quota"}, true, otherFilesystem, []string{otherFilesystem, other}, 2, false, "no quota"},
		"image store on the same one":   {docker.ScratchSupport{Store: containerd, Reason: "no quota"}, true, same, []string{same, other}, 1, false, "no quota"},
		"image store not found":         {docker.ScratchSupport{Store: elsewhere, Reason: "no quota"}, true, otherFilesystem, []string{otherFilesystem}, 1, false, "no quota"},
	} {
		t.Run(name, func(t *testing.T) {
			base := runtime.NewAdmission(free(100<<30), c.DiskReserve, 0)
			disks := newDiskAdmissions(base, tc.dataRoot, c.DiskReserve)
			fake := &fakeScratchDocker{support: tc.support}
			c.StateDir = t.TempDir()
			limit, err := newInstallerScratch(t.Context(), c, fake, tc.remapped, host.storage(fake, tc.dataRoot, nil), slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			s := limit.budget(disks)
			state, _ := limit.current(t.Context())
			if fake.size != c.InstallerScratch || s.Limit != c.InstallerScratch || s.Reserve != c.DiskReserve || s.LayerBytes == nil {
				t.Fatalf("%+v", s)
			}
			st, err := s.Storage(t.Context())
			if err != nil || st.Kernel != tc.kernel || len(st.Disks) != tc.disks {
				t.Fatalf("%+v, %v", st, err)
			}
			if state.Kernel != tc.kernel || state.LimitBytes != c.InstallerScratch || !strings.Contains(state.Reason, tc.reason) || (state.Reason == "") != tc.kernel || !slices.Equal(state.Paths, tc.paths) {
				t.Fatalf("%+v", state)
			}
			for i, d := range st.Disks {
				var stat unix.Statfs_t
				if err := unix.Statfs(state.Paths[i], &stat); err != nil {
					t.Fatal(err)
				}
				// Some filesystems derive the number of inodes from the free space, so
				// it can be another one a moment later.
				fixed := stat.Files != 0
				if got, err := d.Free(t.Context()); err != nil || i > 0 && (got.Bytes == 0 || fixed && got.Inodes == 0) || (got.TotalInodes != 0) != fixed || got.Inodes > got.TotalInodes {
					t.Errorf("disk %d: %+v, %v", i, got, err)
				}
			}
			if tc.disks == 2 {
				// The second filesystem has its own account, which refuses.
				disks.For(other).Free = free(c.DiskReserve + c.InstallerScratch - 1)
				if err := st.Disks[1].Admission.Hold(t.Context(), "scratch:x", c.InstallerScratch); !errors.Is(err, runtime.Failure("disk_reserve_exceeded")) {
					t.Errorf("image store without room: %v", err)
				}
				if err := st.Disks[0].Admission.Hold(t.Context(), "scratch:x", c.InstallerScratch); err != nil {
					t.Errorf("data-root: %v", err)
				}
			}
		})
	}
	down := errors.New("no answer")
	for name, storage := range map[string]*imageStorage{
		"no store": host.storage(&fakeScratchDocker{err: down}, same, nil),
		"no probe": host.storage(&fakeScratchDocker{support: docker.ScratchSupport{Store: graph}}, same, nil),
	} {
		c.StateDir = t.TempDir()
		if _, err := newInstallerScratch(t.Context(), c, &fakeScratchDocker{err: down}, true, storage, slog.New(slog.DiscardHandler)); !errors.Is(err, down) {
			t.Errorf("%s: the daemon starts without knowing its storage: %v", name, err)
		}
		if left, err := os.ReadDir(c.StateDir); err != nil || len(left) != 0 {
			t.Errorf("%s: recorded without an answer: %v, %v", name, left, err)
		}
	}
}

// D69, D72: the panel hears of the budget from NodeLink v1.13 on.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
// AC: SPEC-0002 AC-63
func TestReportedScratch(t *testing.T) {
	s := doctor.ScratchState{LimitBytes: 4 << 30}
	for contract, want := range map[string]bool{"v1.10": false, "v1.12": false, "v1.13": true, "v1.14": true, "v2.0": true, "v0.13": false, "": false, "v1": false} {
		if got := reportedScratch(contract, s); (got != nil) != want {
			t.Errorf("%q: %v", contract, got)
		}
	}
	if got := reportedScratch("v1.13", s); got.GetMode() != daemonv1.InstallerScratchMode_INSTALLER_SCRATCH_MODE_MEASURED || got.GetLimitBytes() != 4<<30 {
		t.Errorf("%v", got)
	}
	s.Kernel = true
	if got := reportedScratch("v1.13", s); got.GetMode() != daemonv1.InstallerScratchMode_INSTALLER_SCRATCH_MODE_KERNEL {
		t.Errorf("%v", got)
	}
}

// D69: `halvod doctor` reads what the running daemon recorded and writes
// nothing itself.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestDoctorReadsTheScratchRecord(t *testing.T) {
	dir := t.TempDir()
	check := func() doctor.Check {
		t.Helper()
		return doctorChecks(t, "--state-dir", dir)["installer_scratch"]
	}
	if c := check(); c.Status != doctor.OK || c.Detail == "" {
		t.Fatalf("before the first start: %+v", c)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the doctor wrote %v, %v", entries, err)
	}
	record := func(s doctor.ScratchState) {
		t.Helper()
		if err := persistStateFile(dir, doctor.ScratchStateFile, s.Record()); err != nil {
			t.Fatal(err)
		}
	}
	record(doctor.ScratchState{LimitBytes: 4 << 30, Reason: "no quota", Paths: []string{"/var/lib/docker"}})
	if c := check(); c.Status != doctor.Warning || !strings.Contains(c.Fix, "pquota") {
		t.Fatalf("measured: %+v", c)
	}
	record(doctor.ScratchState{Kernel: true, LimitBytes: 4 << 30, Paths: []string{"/var/lib/docker"}})
	if c := check(); c.Status != doctor.OK {
		t.Fatalf("kernel: %+v", c)
	}
	if err := os.Remove(filepath.Join(dir, doctor.ScratchStateFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, doctor.ScratchStateFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if c := check(); c.Status != doctor.Warning {
		t.Fatalf("unreadable: %+v", c)
	}
}

// halvod uninstall --purge deletes the record. The state directory goes only
// when nothing is left in it, so a file it does not know would keep it.
//
// Task: TASK-0555 AC-04
func TestPurgeDeletesTheScratchRecord(t *testing.T) {
	c := config.Config{StateDir: t.TempDir(), UpdateDir: "/nonexistent/update"}
	path := filepath.Join(c.StateDir, doctor.ScratchStateFile)
	if err := persistStateFile(c.StateDir, doctor.ScratchStateFile, doctor.ScratchState{LimitBytes: 4 << 30}.Record()); err != nil {
		t.Fatal(err)
	}
	c.ServersDir, c.BackupsDir, c.InstallLogDir, c.VolumeDir = "/nonexistent/servers", "/nonexistent/backups", "/nonexistent/logs", "/nonexistent/volumes"
	targets, err := purgeTargets(c, "/nonexistent/env", "/nonexistent/tls", "/nonexistent/log")
	if err != nil || !slices.Equal(targets, []string{path}) {
		t.Fatalf("targets %q, %v", targets, err)
	}
}
