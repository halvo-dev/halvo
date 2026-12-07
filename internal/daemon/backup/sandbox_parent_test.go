package backup

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

// The helper is a Go program, so runtime signals (async preemption) can
// interrupt its zero-timeout poll. EINTR is not evidence of parent death;
// treating it as such failed ordinary backups with backup_failed.
func TestSandboxParentCheckRetriesInterruptedPoll(t *testing.T) {
	results := []error{unix.EINTR, unix.EINTR, nil}
	calls := 0
	poll := func(fds []unix.PollFd, timeout int) (int, error) {
		if len(fds) != 1 || fds[0].Fd != 7 || fds[0].Events != unix.POLLIN || timeout != 0 {
			t.Fatalf("unexpected poll %+v %d", fds, timeout)
		}
		err := results[calls]
		calls++
		if err != nil {
			return -1, err
		}
		return 0, nil
	}
	if err := checkSandboxParent(poll, 7); err != nil {
		t.Fatalf("interrupted poll reported parent death: %v", err)
	}
	if calls != 3 {
		t.Fatalf("poll calls %d, want 3", calls)
	}
}

func TestSandboxParentCheckRefusesEndedOrUnknownParent(t *testing.T) {
	for name, poll := range map[string]func([]unix.PollFd, int) (int, error){
		"readable": func(fds []unix.PollFd, _ int) (int, error) { fds[0].Revents = unix.POLLIN; return 1, nil },
		"invalid":  func(fds []unix.PollFd, _ int) (int, error) { fds[0].Revents = unix.POLLNVAL; return 1, nil },
		"error":    func([]unix.PollFd, int) (int, error) { return -1, unix.EBADF },
		"signals":  func([]unix.PollFd, int) (int, error) { return -1, unix.EINTR },
	} {
		if err := checkSandboxParent(poll, 7); !errors.Is(err, errSandboxParentEnded) {
			t.Errorf("%s: got %v, want parent ended", name, err)
		}
	}
}
