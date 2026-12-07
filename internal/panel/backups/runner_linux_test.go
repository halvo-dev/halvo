package backups

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func TestParentBoundCommandDiesWithPanel(t *testing.T) {
	if os.Getenv("HALVO_TEST_PDEATH") == "1" {
		unpin := pinRunnerThread()
		defer unpin()
		child := parentBoundCommand(context.Background(), "/bin/sleep", "60")
		if child.Start() != nil {
			os.Exit(2)
		}
		fmt.Println(child.Process.Pid)
		_ = child.Wait()
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// #nosec G204 -- the executable is this test binary; the helper selector is constant.
	parent := exec.CommandContext(t.Context(), executable, "-test.run=^TestParentBoundCommandDiesWithPanel$")
	parent.Env = append(os.Environ(), "HALVO_TEST_PDEATH=1")
	out, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if parent.Start() != nil {
		t.Fatal("helper start")
	}
	t.Cleanup(func() { _ = parent.Process.Kill(); _ = parent.Wait() })
	scan := bufio.NewScanner(out)
	if !scan.Scan() {
		t.Fatal("missing child identity")
	}
	pid, err := strconv.Atoi(scan.Text())
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	if fd < 0 || fd > math.MaxInt32 {
		t.Fatal("pidfd outside poll descriptor range")
		return
	}
	if parent.Process.Kill() != nil {
		t.Fatal("stop own helper")
	}
	_ = parent.Wait()
	n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 3000)
	if err != nil || n != 1 {
		t.Fatal("restic-like child survived panel death")
	}
}
