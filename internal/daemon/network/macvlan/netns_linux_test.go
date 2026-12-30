package macvlan

import (
	"errors"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

// An interrupted poll is asked again. Only an answer without an event means
// that the process lives.
//
// Task: TASK-0769 AC-01
func TestPidfdAliveAsksAgainAfterASignal(t *testing.T) {
	type answer struct {
		n   int
		err error
	}
	interrupted := answer{-1, unix.EINTR}
	for name, tt := range map[string]struct {
		answers []answer
		want    bool
	}{
		"no event":                  {[]answer{{0, nil}}, true},
		"interrupted, no event":     {[]answer{interrupted, interrupted, {0, nil}}, true},
		"exited":                    {[]answer{{1, nil}}, false},
		"interrupted, exited":       {[]answer{interrupted, {1, nil}}, false},
		"another error":             {[]answer{{-1, unix.ENOMEM}}, false},
		"interrupted, then another": {[]answer{interrupted, {-1, unix.ENOMEM}}, false},
	} {
		calls := 0
		alive := pollAlive(func(fds []unix.PollFd, timeout int) (int, error) {
			if len(fds) != 1 || fds[0] != (unix.PollFd{Fd: 7, Events: unix.POLLIN}) || timeout != 0 {
				t.Fatalf("%s: poll %+v with the timeout %d", name, fds, timeout)
			}
			a := tt.answers[calls]
			calls++
			return a.n, a.err
		}, 7, 0)
		if alive != tt.want || calls != len(tt.answers) {
			t.Errorf("%s: alive %v after %d calls, want %v after %d", name, alive, calls, tt.want, len(tt.answers))
		}
	}
}

// A process that ended is told apart from one that cannot be checked, also
// while nobody has waited for it.
func TestIdentityOfAnEndedProcess(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "600")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	own, err := HostNamespaces{}.PathIdentity(nsPath(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	if id, err := (HostNamespaces{}).Identity(pid); err != nil || id != own {
		t.Errorf("running: %v, %v, want %v", id, err, own)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if _, err := (HostNamespaces{}).Identity(pid); err != nil && !errors.Is(err, ErrProcessGone) {
		t.Errorf("just killed: %v", err)
	}
	var info unix.Siginfo
	if err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := (HostNamespaces{}).Identity(pid); !errors.Is(err, ErrProcessGone) || !errors.Is(err, ErrGuardFailed) {
		t.Errorf("ended: %v", err)
	}
	_ = cmd.Wait()
	if _, err := (HostNamespaces{}).Identity(pid); !errors.Is(err, ErrProcessGone) || !errors.Is(err, ErrGuardFailed) {
		t.Errorf("ended and waited for: %v", err)
	}
	if _, err := (HostNamespaces{}).Identity(1); err == nil || errors.Is(err, ErrProcessGone) {
		t.Errorf("refused: %v", err)
	}
}
