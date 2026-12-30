//go:build linux && halvo_root

package quota

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

const (
	imageStepEnv = "HALVO_TEST_QUOTA_STEP"
	imageDirEnv  = "HALVO_TEST_QUOTA_DIR"
	imageIDEnv   = "HALVO_TEST_QUOTA_SERVER"
)

// inImage runs a step of TestQuotaInTheImage in a mount namespace of its own, as
// halvod in its Docker image. The process of the test is Docker's.
func inImage(t *testing.T, step, servers, id string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/proc/self/exe", "-test.run=^TestQuotaInTheImage$", "-test.v")
	cmd.Env = append(os.Environ(), imageStepEnv+"="+step, imageDirEnv+"="+servers, imageIDEnv+"="+id)
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", step, err, out)
	}
}

// TestQuotaInTheImage is the process of inImage, not a test of its own.
func TestQuotaInTheImage(t *testing.T) {
	step, servers, id := os.Getenv(imageStepEnv), os.Getenv(imageDirEnv), os.Getenv(imageIDEnv)
	if step == "" {
		return
	}
	if step == "not-shared" {
		if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
			t.Fatal(err)
		}
	}
	c := rootConfig(t, t.TempDir())
	c.ServersDir, c.DockerPID = servers, os.Getppid()
	m := detectRoot(t, c)
	err := m.Provision(t.Context(), id, 8<<20)
	if step == "not-shared" {
		for range 3 {
			if err == nil || !strings.Contains(err.Error(), "must be shared with the host") {
				t.Fatal(err)
			}
			err = m.Provision(t.Context(), id, 8<<20)
		}
		if n := mountCount(t, m.Dir(id)); n != 1 {
			t.Fatalf("%d mounts after refused attempts", n)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	before := mountCount(t, m.Dir(id))
	for range 3 {
		if err = m.Repair(t.Context(), id, 8<<20, fs.NewRepairGate(), fs.ScanBudget{}); err != nil {
			t.Fatal(err)
		}
	}
	if after := mountCount(t, m.Dir(id)); after != before {
		t.Fatalf("%d mounts, %d after repairs", before, after)
	}
	if s, err := m.Verify(t.Context(), id, 8<<20); err != nil || !s.OK {
		t.Fatal(s, err)
	}
	if step != "remove" {
		return
	}
	for retry := 0; ; retry++ { // XFS frees the project's inodes later
		if err = m.Deprovision(t.Context(), id); !errors.Is(err, ErrReleasePending) || retry == 1000 {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

// topOptions are the options of the last mount at target in this process'
// namespace, which is the one a path leads to.
func topOptions(t *testing.T, target string) []string {
	t.Helper()
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.SplitSeq(string(b), "\n") {
		if fields := strings.Fields(line); len(fields) > 5 && fields[4] == target {
			out = strings.Split(fields[5], ",")
		}
	}
	return out
}

// In the Docker image halvod has a mount namespace of its own, and Docker takes
// the data directory of a server from the host's. The mount there needs
// nosuid,nodev as well (T-C08): a mount that is attached first and gets its flags
// afterwards has them only for halvod.
//
// Task: TASK-0584 AC-01
// SPEC-0017 D14
func TestAttackDataDirectoryKeepsItsFlagsForDocker(t *testing.T) {
	for _, kind := range []string{"xfs", "ext4"} {
		t.Run(kind, func(t *testing.T) {
			mount := filesystem(t, kind)
			// The disk of the servers without the flags, on a shared mount.
			if err := errors.Join(unix.Mount("", mount, "", unix.MS_REMOUNT|unix.MS_BIND, ""), unix.Mount("", mount, "", unix.MS_SHARED, "")); err != nil {
				t.Fatal(err)
			}
			servers := filepath.Join(mount, "servers")
			if err := os.Mkdir(servers, 0o700); err != nil {
				t.Fatal(err)
			}
			flagged := func(id string) {
				t.Helper()
				if options := topOptions(t, filepath.Join(servers, id)); !slices.Contains(options, "nosuid") || !slices.Contains(options, "nodev") {
					t.Fatalf("Docker sees a mount with %v", options)
				}
			}
			id := ids.New(ids.Server)
			inImage(t, "provision", servers, id)
			flagged(id)
			if n := mountCount(t, filepath.Join(servers, id)); n != 1 {
				t.Fatalf("Docker sees %d mounts", n)
			}

			// A mount that was left without the flags is covered by a complete one.
			leave := func() string {
				t.Helper()
				id := ids.New(ids.Server)
				target := filepath.Join(servers, id)
				if err := errors.Join(os.Mkdir(target, 0o700), unix.Mount(target, target, "", unix.MS_BIND, "")); err != nil {
					t.Fatal(err)
				}
				if options := topOptions(t, target); slices.Contains(options, "nosuid") {
					t.Fatalf("the mount has the flags already: %v", options)
				}
				return id
			}
			left := leave()
			inImage(t, "provision", servers, left)
			flagged(left)

			// A deletion removes all of them for Docker, too.
			for _, gone := range []string{ids.New(ids.Server), leave()} {
				inImage(t, "remove", servers, gone)
				if n := mountCount(t, filepath.Join(servers, gone)); n != 0 {
					t.Fatalf("%d mounts after the deletion", n)
				}
			}

			// Without a shared directory there is no data directory at all.
			private := ids.New(ids.Server)
			inImage(t, "not-shared", servers, private)
			if n := mountCount(t, filepath.Join(servers, private)); n != 0 {
				t.Fatalf("%d mounts reached the host", n)
			}
			for _, name := range []string{id, left} {
				for mountCount(t, filepath.Join(servers, name)) > 0 {
					if err := unix.Unmount(filepath.Join(servers, name), unix.MNT_DETACH); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}
