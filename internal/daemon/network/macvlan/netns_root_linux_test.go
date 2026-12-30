//go:build linux && halvo_root

package macvlan

import (
	"errors"
	"os"
	goruntime "runtime"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// newNetns is an empty network namespace, made on a thread that ends with it.
func newNetns(t *testing.T) *hostNetns {
	t.Helper()
	type made struct {
		f   *os.File
		err error
	}
	result := make(chan made)
	go onOtherThread(func() {
		if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
			result <- made{err: err}
			return
		}
		f, err := os.Open("/proc/thread-self/ns/net")
		result <- made{f, err}
	})
	m := <-result
	if m.err != nil {
		t.Fatalf("this test needs root: %v", m.err)
	}
	t.Cleanup(func() { _ = m.f.Close() })
	var st unix.Stat_t
	if err := unix.Fstat(int(m.f.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	return &hostNetns{file: m.f, id: NSID{Dev: st.Dev, Ino: st.Ino}}
}

// onOtherThread runs fn on a thread that is not the main one and ends.
func onOtherThread(fn func()) {
	goruntime.LockOSThread()
	if unix.Gettid() == unix.Getpid() {
		defer goruntime.UnlockOSThread()
		done := make(chan struct{})
		go func() { defer close(done); onOtherThread(fn) }()
		<-done
		return
	}
	fn()
}

// onMainThread runs fn on the main thread. Every goroutine that waits here
// holds a thread, so one of them gets the main thread. Go may have it wait for
// the next timer meanwhile, and then no goroutine gets it: a timer that is due
// ends that wait.
func onMainThread(t *testing.T, fn func()) {
	t.Helper()
	var waiting sync.WaitGroup
	found, stop := make(chan struct{}), make(chan struct{})
	defer func() { close(stop); waiting.Wait() }()
	for range 1000 {
		time.AfterFunc(0, func() {})
		tried := make(chan bool)
		waiting.Go(func() {
			goruntime.LockOSThread()
			defer goruntime.UnlockOSThread()
			if unix.Gettid() == unix.Getpid() {
				tried <- true
				fn()
				close(found)
				return
			}
			tried <- false
			<-stop
		})
		if <-tried {
			<-found
			return
		}
	}
	t.Fatal("no goroutine got the main thread; an earlier one never gave it back")
}

func netnsOf(t *testing.T, path string) NSID {
	t.Helper()
	id, err := HostNamespaces{}.PathIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// The main thread stays in the network namespace of the daemon, which
// /proc/self shows, also when Go starts the work on it.
//
// Task: TASK-0700 AC-01, AC-02
func TestRootMainThreadKeepsItsNetns(t *testing.T) {
	n := newNetns(t)
	before := netnsOf(t, "/proc/self/ns/net")
	if before == n.id {
		t.Fatal("the namespace of the test is the one of the daemon")
	}
	failure := errors.New("the error of fn")
	onMainThread(t, func() {
		calls, result := 0, make(chan error, 1)
		n.enter(func() error {
			calls++
			if in, err := (HostNamespaces{}).PathIdentity("/proc/thread-self/ns/net"); err != nil || in != n.id {
				t.Errorf("fn ran in %+v, %v; want %+v", in, err, n.id)
			}
			return failure
		}, result)
		if err := <-result; !errors.Is(err, failure) || calls != 1 {
			t.Errorf("%d calls, %v", calls, err)
		}
	})
	if after := netnsOf(t, "/proc/self/ns/net"); after != before {
		t.Fatalf("the daemon is in %+v, it started in %+v", after, before)
	}
}

// As the daemon calls it, on whatever thread Go picks: the main thread stays,
// and no thread that goes back to the scheduler is in another namespace.
//
// Task: TASK-0700 AC-01, AC-02
func TestRootNoThreadComesBackFromANetns(t *testing.T) {
	n := newNetns(t)
	before := netnsOf(t, "/proc/self/ns/net")
	var calls sync.WaitGroup
	for range 400 {
		calls.Go(func() {
			if err := n.inNetns(func() error { return nil }); err != nil {
				t.Error(err)
			}
		})
	}
	calls.Wait()
	if after := netnsOf(t, "/proc/self/ns/net"); after != before {
		t.Fatalf("the daemon is in %+v, it started in %+v", after, before)
	}
	// Every thread that Go still gives out, each held until all were seen.
	var held sync.WaitGroup
	stop := make(chan struct{})
	for range 200 {
		seen := make(chan struct{})
		held.Go(func() {
			goruntime.LockOSThread()
			defer goruntime.UnlockOSThread()
			if in, err := (HostNamespaces{}).PathIdentity("/proc/thread-self/ns/net"); err != nil || in != before {
				t.Errorf("a thread of the scheduler is in %+v, %v", in, err)
			}
			close(seen)
			<-stop
		})
		<-seen
	}
	close(stop)
	held.Wait()
	// The namespace that cannot be joined is an error, not a call.
	closed := newNetns(t)
	_ = closed.file.Close()
	if err := closed.inNetns(func() error { t.Error("fn ran without the namespace"); return nil }); err == nil {
		t.Error("a closed namespace was joined")
	}
}
