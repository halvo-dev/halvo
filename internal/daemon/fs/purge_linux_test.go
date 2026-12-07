//go:build linux

package fs

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// TestAttackPurgeNeverOpensSpecialFiles: FIFOs (with and without a waiting
// writer side), sockets and every outside link target are unlinked or left
// alone without ever being opened (inotify IN_OPEN), and outside content is
// never modified.
func TestAttackPurgeNeverOpensSpecialFiles(t *testing.T) {
	e := newPurgeEnv(t)
	hostileTree(t, e)
	watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	must(t, err)
	defer func() { must(t, unix.Close(watch)) }()
	for _, p := range []string{filepath.Join(e.root, "fifo"), filepath.Join(e.root, "world", "fifo"), filepath.Join(e.outside, "target"), filepath.Join(e.outside, "dir"), filepath.Join(e.outside, "dir", "keep")} {
		_, err = unix.InotifyAddWatch(watch, p, unix.IN_OPEN|unix.IN_MODIFY)
		must(t, err)
	}
	purgeSteps(t, e, PurgeCursor{}, PurgeBudget{Entries: 100}, PurgeOptions{})
	if mask := inotifyMask(t, watch); mask&(unix.IN_OPEN|unix.IN_MODIFY) != 0 {
		t.Fatalf("special file or outside target opened or modified, inotify mask %#x", mask)
	}
	e.checkPurged(t, false)
}

// inotifyMask drains watch and returns the union of the event masks
// (IN_IGNORED appears when a watched entry is deleted).
func inotifyMask(t testing.TB, watch int) uint32 {
	t.Helper()
	var mask uint32
	buffer := make([]byte, 64<<10)
	for {
		n, err := unix.Read(watch, buffer)
		if errors.Is(err, unix.EAGAIN) {
			return mask
		}
		must(t, err)
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			mask |= binary.NativeEndian.Uint32(buffer[off+4:])
			off += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(buffer[off+12:]))
		}
	}
}

// TestPurgeDescriptorsProcSelfFD repeats the descriptor bound of the depth
// test through /proc/self/fd explicitly (AC-54).
// AC: SPEC-0005 AC-54
func TestPurgeDescriptorsProcSelfFD(t *testing.T) {
	e := newPurgeEnv(t)
	deep := e.root
	for range 300 {
		deep = filepath.Join(deep, "d")
	}
	mkTree(t, deep, map[string]string{"f": "x"})
	count := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		must(t, err)
		return len(entries)
	}
	base, peak := count(), 0
	purgeSteps(t, e, PurgeCursor{}, PurgeBudget{}, PurgeOptions{hook: func(string) error { peak = max(peak, count()); return nil }})
	e.checkPurged(t, false)
	if peak-base > purgeMaxDepth+3 {
		t.Fatal("descriptors not bounded:", base, peak)
	}
}
