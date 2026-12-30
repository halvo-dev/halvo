package macvlan

import (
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
		}, 7)
		if alive != tt.want || calls != len(tt.answers) {
			t.Errorf("%s: alive %v after %d calls, want %v after %d", name, alive, calls, tt.want, len(tt.answers))
		}
	}
}
