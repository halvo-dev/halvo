//go:build linux && halvo_root

package docker

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

// A server that a halvod in its Docker image starts has the same flags on its
// data directory as one of a native halvod (T-C08). The test runs itself again in
// a mount namespace of its own, which is the one of that halvod; Docker stays in
// the namespace of the test. The disk of the servers is mounted without the
// flags, as an ordinary disk of a host.
//
// Task: TASK-0584 AC-01
// SPEC-0017 D14
func TestAttackDataDirectoryFlagsInTheServer(t *testing.T) {
	const inImage = "HALVO_TEST_DATA_DIRECTORY_IN_IMAGE"
	if os.Getenv(inImage) == "" {
		cmd := exec.CommandContext(t.Context(), "/proc/self/exe", "-test.run=^TestAttackDataDirectoryFlagsInTheServer$", "-test.v")
		cmd.Env = append(os.Environ(), inImage+"=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	n := newEggNodeOf(t, os.Getppid(), func(disk string) {
		if err := unix.Mount("", disk, "", unix.MS_REMOUNT|unix.MS_BIND, ""); err != nil {
			t.Fatal(err)
		}
	})
	spec := plainSpec(256)
	id := spec.GetServerId()
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatalf("create %+v", got)
	}
	if got := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("start %+v", got)
	}
	inspect, err := n.r.client.ContainerInspect(t.Context(), "halvo-"+id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wantOptions(t, inspect.Container.State.Pid, "/home/container", []string{"rw", "nosuid", "nodev"}, nil)
	if got := n.wait(n.submit(spec, cmd("stop", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("stop %+v", got)
	}
}
