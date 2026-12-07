package resources

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeSys builds a sysfs with disk 8:0 (sda), its partition 8:1 (sda1) and
// a loop device 7:0, each with the given scheduler line.
func fakeSys(t *testing.T, sda, loop string) string {
	t.Helper()
	root := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	disk := filepath.Join(root, "devices", "pci", "block", "sda")
	write(filepath.Join(disk, "dev"), "8:0\n")
	write(filepath.Join(disk, "queue", "scheduler"), sda)
	write(filepath.Join(disk, "sda1", "dev"), "8:1\n")
	write(filepath.Join(disk, "sda1", "partition"), "1\n")
	loopDir := filepath.Join(root, "devices", "virtual", "block", "loop0")
	write(filepath.Join(loopDir, "dev"), "7:0\n")
	write(filepath.Join(loopDir, "queue", "scheduler"), loop)
	if err := os.MkdirAll(filepath.Join(root, "dev", "block"), 0o750); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"8:0": disk, "8:1": filepath.Join(disk, "sda1"), "7:0": loopDir} {
		if err := os.Symlink(target, filepath.Join(root, "dev", "block", link)); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// SPEC-0014 D49: BFQ or iocost on the data device's disk is supported,
// everything else (mq-deadline, none, iocost for another disk, no block
// device) is not.
func TestProbeIOWeight(t *testing.T) {
	sys := fakeSys(t, "[mq-deadline] none\n", "none [bfq] mq-deadline\n")
	cgroup := t.TempDir()
	if p := ProbeIOWeight(sys, cgroup, 8, 1); p.Supported || p.Device != "8:0" || p.Detail == "" {
		t.Fatalf("mq-deadline partition: %+v", p)
	}
	if p := ProbeIOWeight(sys, cgroup, 7, 0); !p.Supported || p.Mode != IOWeightBFQ || p.Device != "7:0" {
		t.Fatalf("bfq loop: %+v", p)
	}
	if err := os.WriteFile(filepath.Join(cgroup, "io.cost.qos"), []byte("7:0 enable=1 ctrl=auto\n8:0 enable=0 ctrl=auto\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p := ProbeIOWeight(sys, cgroup, 8, 1); p.Supported {
		t.Fatalf("iocost disabled for 8:0: %+v", p)
	}
	if err := os.WriteFile(filepath.Join(cgroup, "io.cost.qos"), []byte("8:0 enable=1 ctrl=user rpct=95.00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p := ProbeIOWeight(sys, cgroup, 8, 1); !p.Supported || p.Mode != IOWeightIOCost {
		t.Fatalf("iocost for the partition's disk: %+v", p)
	}
	if p := ProbeIOWeight(sys, cgroup, 0, 42); p.Supported || p.Device != "" {
		t.Fatalf("no block device: %+v", p)
	}
	if p := ProbeIOWeight(sys, cgroup, 9, 9); p.Supported {
		t.Fatalf("unknown device: %+v", p)
	}
	for in, want := range map[string]string{"[bfq] mq-deadline": "bfq", "none": "none", "mq-deadline [none]": "none", "": "unknown"} {
		if got := activeScheduler(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if EffectiveIOWeight(0) != 500 || EffectiveIOWeight(10) != 10 {
		t.Error("EffectiveIOWeight")
	}
}
