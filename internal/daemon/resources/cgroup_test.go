package resources

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// FakeCgroup is a cgroupfs that enforces burst ≤ quota like the kernel.
type fakeCgroup struct {
	mu       sync.Mutex
	files    map[string]string
	noBurst  bool
	failFile string
}

func (f *fakeCgroup) Path(int, string) (string, error) { return "/sys/fs/cgroup/x", nil }
func (f *fakeCgroup) Read(_, file string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if file == "cpu.max.burst" && f.noBurst {
		return nil, ErrFileMissing
	}
	v, ok := f.files[file]
	if !ok {
		return nil, ErrFileMissing
	}
	return []byte(v + "\n"), nil
}
func (f *fakeCgroup) Write(_, file, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if file == f.failFile {
		return errors.New("EIO")
	}
	if file == "cpu.max.burst" {
		if f.noBurst {
			return ErrFileMissing
		}
		quota := strings.Fields(f.files["cpu.max"])[0]
		b, _ := strconv.ParseInt(value, 10, 64)
		if q, err := strconv.ParseInt(quota, 10, 64); err == nil && b > q {
			return errors.New("EINVAL: burst above quota")
		}
	}
	f.files[file] = value
	return nil
}

func newFake() *fakeCgroup {
	return &fakeCgroup{files: map[string]string{"cpu.weight": "100", "cpu.max": "400000 100000", "cpu.max.burst": "0"}}
}

// AC-16: weight and burst written and read back; burst optional (D67); a
// weight failure is an error; the reconciler rewrites deviations.
// AC: SPEC-0004 AC-16
func TestApplyCPU(t *testing.T) {
	f := newFake()
	state, err := ApplyCPU(f, "/sys/fs/cgroup/x", CPUValues{Weight: 400, BurstUs: 400000})
	if err != nil || state != BurstEnabled || f.files["cpu.weight"] != "400" || f.files["cpu.max.burst"] != "400000" {
		t.Fatal(state, err, f.files)
	}
	f = newFake()
	f.noBurst = true
	if state, err = ApplyCPU(f, "/sys/fs/cgroup/x", CPUValues{Weight: 400, BurstUs: 400000}); err != nil || state != BurstUnsupported {
		t.Fatal("missing burst", state, err)
	}
	f = newFake()
	f.failFile = "cpu.weight"
	if _, err = ApplyCPU(f, "/sys/fs/cgroup/x", CPUValues{Weight: 400}); err == nil {
		t.Fatal("weight failure accepted")
	}
	f = newFake()
	if state, err = ApplyCPU(f, "/sys/fs/cgroup/x", CPUValues{Weight: 400}); err != nil || state != BurstDisabled || f.files["cpu.max.burst"] != "0" {
		t.Fatal("--cpu-burst=false", state, err)
	}
	f.files["cpu.weight"], f.files["cpu.max.burst"] = "100", "7"
	changed, err := Reconcile(f, "/sys/fs/cgroup/x", CPUValues{Weight: 400})
	if err != nil || !changed || f.files["cpu.weight"] != "400" || f.files["cpu.max.burst"] != "0" {
		t.Fatal("reconcile", changed, err, f.files)
	}
	if changed, _ = Reconcile(f, "/sys/fs/cgroup/x", CPUValues{Weight: 400}); changed {
		t.Fatal("rewrote matching values")
	}
	if (HostCgroups{}).Write("/etc", "passwd", "x") == nil || (HostCgroups{}).Write("/sys/fs/cgroup/x", "cgroup.procs", "1") == nil {
		t.Fatal("write outside the allowlist")
	}
}

// D63: lowering the ceiling with the burst first and raising it with the
// quota first never fails on ordering against a kernel that enforces
// burst ≤ quota; the wrong order does.
func TestBurstOrder(t *testing.T) {
	f := newFake()
	f.files["cpu.max.burst"] = "400000"
	if _, err := SetBurst(f, "/sys/fs/cgroup/x", 0); err != nil {
		t.Fatal(err)
	}
	f.files["cpu.max"] = "200000 100000" // Docker update lowers the quota
	if _, err := SetBurst(f, "/sys/fs/cgroup/x", 200000); err != nil {
		t.Fatal(err)
	}
	// Raising: quota first, then the burst.
	if _, err := SetBurst(f, "/sys/fs/cgroup/x", 400000); err == nil {
		t.Fatal("burst raised above the quota before the quota")
	}
	f.files["cpu.max"] = "400000 100000"
	if _, err := SetBurst(f, "/sys/fs/cgroup/x", 400000); err != nil {
		t.Fatal(err)
	}
}
