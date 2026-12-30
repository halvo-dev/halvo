//go:build linux

package macvlan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"

	"golang.org/x/sys/unix"
)

// HostNamespaces is the Linux Namespaces: pidfd_open, fstat of the nsfs
// file, setns on a locked OS thread and nsenter for nft. Only daemon
// values reach the commands (S-12).
type HostNamespaces struct{}

// pidfdAlive reports that the process has not exited.
func pidfdAlive(pidfd int) bool { return pollAlive(unix.Poll, pidfd, 0) }

// pollAlive waits up to timeout milliseconds for the exit. It asks again when a
// signal, such as those of the Go runtime, interrupts the call: that is no
// answer. Any other error counts as an exit.
func pollAlive(poll func([]unix.PollFd, int) (int, error), pidfd, timeout int) bool {
	for {
		n, err := poll([]unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}, timeout) //nolint:gosec // an fd fits int32
		if !errors.Is(err, unix.EINTR) {
			// A pidfd becomes readable when the process exits.
			return err == nil && n == 0
		}
	}
}

// exits reports that the process ends within about a second. A process that is
// ending loses its namespaces a moment before its pidfd reports the exit; one
// whose first thread ended while others run has none to show either, but stays.
func exits(pidfd int) bool {
	for range 100 {
		if !pollAlive(unix.Poll, pidfd, 10) {
			return true
		}
	}
	return false
}

func nsPath(pid int) string { return fmt.Sprintf("/proc/%d/ns/net", pid) }

func (HostNamespaces) Open(pid int, owned func() error) (Netns, error) {
	if pid <= 1 {
		return nil, ErrGuardFailed
	}
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: pidfd_open: %w", ErrGuardFailed, err)
	}
	fail := func(f *os.File, err error) (Netns, error) {
		if f != nil {
			_ = f.Close()
		}
		_ = unix.Close(pidfd)
		return nil, fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	if err = owned(); err != nil {
		return fail(nil, err)
	}
	f, err := os.OpenFile(nsPath(pid), os.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fail(nil, err)
	}
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err != nil { //nolint:gosec,nolintlint // an fd fits int
		return fail(f, err)
	}
	// D27(4): the PID could have exited and been reused between pidfd_open
	// and the open; the owner and then the pidfd are checked again
	// afterwards (an exit during the owner check is caught by the pidfd).
	if err = owned(); err != nil {
		return fail(f, err)
	}
	if !pidfdAlive(pidfd) {
		return fail(f, errors.New("the sandbox process exited while its netns was opened"))
	}
	return &hostNetns{pidfd: pidfd, file: f, id: NSID{Dev: st.Dev, Ino: st.Ino}}, nil
}

func (HostNamespaces) Identity(pid int) (NSID, error) {
	if pid <= 1 {
		return NSID{}, ErrGuardFailed
	}
	pidfd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return NSID{}, fmt.Errorf("%w: %w", ErrGuardFailed, ErrProcessGone)
	}
	if err != nil {
		return NSID{}, fmt.Errorf("%w: pidfd_open: %w", ErrGuardFailed, err)
	}
	defer func() { _ = unix.Close(pidfd) }()
	var st unix.Stat_t
	err = unix.Stat(nsPath(pid), &st)
	if !pidfdAlive(pidfd) || err != nil && exits(pidfd) {
		return NSID{}, fmt.Errorf("%w: %w", ErrGuardFailed, ErrProcessGone)
	}
	if err != nil {
		return NSID{}, fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	return NSID{Dev: st.Dev, Ino: st.Ino}, nil
}

func (HostNamespaces) PathIdentity(path string) (NSID, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return NSID{}, fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	return NSID{Dev: st.Dev, Ino: st.Ino}, nil
}

type hostNetns struct {
	pidfd int
	file  *os.File
	id    NSID
}

func (n *hostNetns) ID() NSID    { return n.id }
func (n *hostNetns) Alive() bool { return pidfdAlive(n.pidfd) }

func (n *hostNetns) Close() error {
	err := n.file.Close()
	_ = unix.Close(n.pidfd)
	return err
}

// NFT enters the namespace through the held fd, never through a PID path
// that could have been reused (D22).
func (n *hostNetns) NFT(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	argv := append([]string{"--net=/proc/self/fd/3", "nft"}, args...)
	cmd := exec.CommandContext(ctx, "nsenter", argv...) //nolint:gosec // fixed program and arguments; the script is daemon-generated (S-12)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.ExtraFiles = []*os.File{n.file}
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("macvlan: nft in the sandbox netns failed: %s", strings.TrimSpace(firstLine(errOut.String())))
	}
	if out.Len() > 4<<20 {
		return nil, errors.New("macvlan: nft output too large")
	}
	return out.Bytes(), nil
}

// inNetns runs fn on a locked OS thread that joined the namespace; the
// thread is never returned to the Go scheduler.
func (n *hostNetns) inNetns(fn func() error) error {
	result := make(chan error, 1)
	go n.enter(fn, result)
	return <-result
}

func (n *hostNetns) enter(fn func() error, result chan<- error) {
	goruntime.LockOSThread()
	if unix.Gettid() == unix.Getpid() {
		// Go parks the main thread instead of ending it, and /proc/self shows
		// its namespaces as those of the daemon. It stays here, occupied by
		// this goroutine, while another thread does the work.
		defer goruntime.UnlockOSThread()
		other := make(chan error, 1)
		go n.enter(fn, other)
		result <- <-other
		return
	}
	// No UnlockOSThread: the thread is in another netns and terminates with
	// this goroutine.
	if err := unix.Setns(int(n.file.Fd()), unix.CLONE_NEWNET); err != nil {
		result <- fmt.Errorf("setns: %w", err)
		return
	}
	result <- fn()
}

// Isolate clears IFF_UP on every non-loopback interface of the namespace
// (SIOCSIFFLAGS from a socket of that namespace).
func (n *hostNetns) Isolate() error {
	return n.inNetns(func() error {
		ifaces, err := net.Interfaces()
		if err != nil {
			return err
		}
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			return err
		}
		defer func() { _ = unix.Close(fd) }()
		var errs []error
		for _, i := range ifaces {
			if i.Flags&net.FlagLoopback != 0 {
				continue
			}
			ifr, err := unix.NewIfreq(i.Name)
			if err == nil {
				err = unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr)
			}
			if err == nil {
				ifr.SetUint16(ifr.Uint16() &^ unix.IFF_UP)
				err = unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", i.Name, err))
			}
		}
		return errors.Join(errs...)
	})
}

// IPv6Disabled reads every interface's disable_ipv6 from a locked OS
// thread that joined the namespace; the thread is never returned to the Go
// scheduler (it exits with the goroutine).
func (n *hostNetns) IPv6Disabled() error {
	if err := n.inNetns(func() error { return checkIPv6Disabled("/proc/sys/net/ipv6/conf") }); err != nil {
		return fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	return nil
}

func checkIPv6Disabled(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil // a kernel without IPv6
	}
	if err != nil {
		return err
	}
	seen := 0
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), "disable_ipv6")) //nolint:gosec // kernel interface names under /proc/sys/net/ipv6/conf
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(b)) != "1" {
			return fmt.Errorf("IPv6 is enabled on %q in the sandbox netns", e.Name())
		}
		seen++
	}
	if seen == 0 {
		return errors.New("no IPv6 configuration found in the sandbox netns")
	}
	return nil
}
