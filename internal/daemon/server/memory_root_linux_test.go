//go:build linux && halvo_root

package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/testfs"
)

// Reading a large file fills the page cache of a cgroup. The kernel counts it
// in memory.current, the memory of the server does not contain it. Memory the
// kernel cannot drop still counts: a file in a tmpfs, like the heap.
// Task: TASK-0709 AC-02
func TestRootMemoryIsWithoutThePageCache(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	const size, slack = 64 << 20, 8 << 20
	dir := testfs.Cgroup(t)
	// The cgroup has a memory.current once its parent hands the controller on.
	if err := os.WriteFile(filepath.Join(testfs.SliceRoot, "cgroup.subtree_control"), []byte("+memory"), 0); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(testfs.Filesystem(t, testfs.Ext4, 256<<20), "world.bin")
	uncachedFile(t, file, size)

	before, _ := memoryOf(t, dir)
	inCgroup(t, dir, "cat "+file+" >/dev/null")
	after, raw := memoryOf(t, dir)
	if raw < size {
		t.Fatalf("memory.current %d after reading %d bytes: the cache is not in this cgroup", raw, size)
	}
	if after > before+slack {
		t.Errorf("memory %d -> %d after reading %d bytes, memory.current %d", before, after, size, raw)
	}

	const used = 32 << 20
	inCgroup(t, dir, "head -c "+strconv.Itoa(used)+" /dev/zero >"+filepath.Join(testfs.Filesystem(t, testfs.Tmpfs, 0), "used"))
	if got, _ := memoryOf(t, dir); got < after+used-slack || got > after+used+slack {
		t.Errorf("memory %d -> %d after using %d bytes", after, got, used)
	}
}

// memoryOf is the memory of a sample and memory.current of a cgroup.
func memoryOf(t *testing.T, dir string) (memory, current uint64) {
	t.Helper()
	s, ok := readSample(resources.HostCgroups{}, dir, time.Now())
	if !ok {
		t.Fatal("no sample")
	}
	b, err := os.ReadFile(filepath.Join(dir, "memory.current")) //nolint:gosec // the cgroup of the test
	if err != nil {
		t.Fatal(err)
	}
	if current, err = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); err != nil {
		t.Fatal(err)
	}
	return s.memory, current
}

// inCgroup runs a shell command in a cgroup and waits for its end; what it
// put into the page cache stays counted there.
func inCgroup(t *testing.T, dir, script string) {
	t.Helper()
	f, err := os.Open(dir) //nolint:gosec // the cgroup of the test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", script) //nolint:gosec // a fixed command on paths of the test
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(f.Fd())}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", script, err, out)
	}
}

// uncachedFile writes a file and drops it from the page cache, so the next
// reader is the one who pays for it.
func uncachedFile(t *testing.T, name string, size int) {
	t.Helper()
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err = f.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	if err = f.Sync(); err != nil {
		t.Fatal(err)
	}
	if err = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED); err != nil {
		t.Fatal(err)
	}
}
