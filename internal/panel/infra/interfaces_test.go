package infra

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

func addressReport(pairs ...string) *daemonv1.NodeRuntimeReport {
	r := &daemonv1.NodeRuntimeReport{SwapAccounting: daemonv1.SwapAccounting_SWAP_ACCOUNTING_SUPPORTED}
	for pair := range slices.Chunk(pairs, 2) {
		r.InterfaceAddresses = append(r.InterfaceAddresses, &daemonv1.InterfaceAddress{Interface: pair[0], Address: pair[1]})
	}
	return r
}

func manyAddresses(n int) *daemonv1.NodeRuntimeReport {
	r := &daemonv1.NodeRuntimeReport{}
	for i := range n {
		r.InterfaceAddresses = append(r.InterfaceAddresses, &daemonv1.InterfaceAddress{Interface: "eth0", Address: fmt.Sprintf("10.0.0.%d", i)})
	}
	return r
}

// The bounds of the interface addresses and the swap accounting (S-07).
//
// Task: TASK-0580 AC-01
func TestValidateHostFacts(t *testing.T) {
	for name, r := range map[string]*daemonv1.NodeRuntimeReport{
		"older node":   {},
		"no address":   addressReport(),
		"addresses":    addressReport("eth0", "198.51.100.7", "eth0", "2001:db8::7", "abcdefghijklmno", "10.0.0.1"),
		"64 addresses": manyAddresses(64),
	} {
		if err := ValidateNodeRuntime(r); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := map[string]*daemonv1.NodeRuntimeReport{
		"65 addresses":        manyAddresses(65),
		"unknown accounting":  {SwapAccounting: 3},
		"no interface":        addressReport("", "10.0.0.1"),
		"long interface":      addressReport("abcdefghijklmnop", "10.0.0.1"),
		"control character":   addressReport("eth\x1b", "10.0.0.1"),
		"interface not ASCII": addressReport("ethü", "10.0.0.1"),
	}
	for _, a := range []string{"", "example.test", "10.0.0.1/24", "010.0.0.1", "2001:DB8::7", "2001:db8:0::7", "::ffff:10.0.0.1", "fd00::1%eth0", "[fd00::1]",
		"127.0.0.1", "::1", "169.254.1.1", "fe80::1", "0.0.0.0", "::", "224.0.0.1", "ff02::1", strings.Repeat("1", 5000)} {
		bad["address "+a[:min(len(a), 20)]] = addressReport("eth0", a)
	}
	for name, r := range bad {
		if ValidateNodeRuntime(r) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

func nodeDisks(n int) []*daemonv1.NodeDisk {
	out := make([]*daemonv1.NodeDisk, n)
	for i := range out {
		out[i] = &daemonv1.NodeDisk{MountPoint: fmt.Sprintf("/mnt/%03d", i), TotalBytes: 10, UsedBytes: 10, Purposes: []daemonv1.NodeDiskPurpose{1}}
	}
	return out
}

// The bounds of the load, the swap and the disks (S-07).
//
// Task: TASK-0580 AC-01
func TestValidateNodeUse(t *testing.T) {
	disk := func(change func(*daemonv1.NodeDisk)) *daemonv1.NodeResources {
		list := nodeDisks(2)
		change(list[1])
		return &daemonv1.NodeResources{Disks: list}
	}
	for name, n := range map[string]*daemonv1.NodeResources{
		"no node part": nil,
		"older node":   {},
		"no swap":      {SwapTotalBytes: proto.Uint64(0), SwapUsedBytes: proto.Uint64(0)},
		"full":         {LoadAvg1Permille: proto.Uint32(math.MaxUint32), SwapTotalBytes: proto.Uint64(1 << 62), SwapUsedBytes: proto.Uint64(1 << 62), Disks: nodeDisks(32)},
		"all purposes": disk(func(d *daemonv1.NodeDisk) { d.Purposes = []daemonv1.NodeDiskPurpose{7, 6, 5, 4, 3, 2, 1} }),
		"255 bytes":    disk(func(d *daemonv1.NodeDisk) { d.MountPoint = "/z" + strings.Repeat("m", 253) }),
	} {
		if err := ValidateNodeUse(n); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, n := range map[string]*daemonv1.NodeResources{
		"swap above 2^62":      {SwapTotalBytes: proto.Uint64(1<<62 + 1)},
		"more swap used":       {SwapTotalBytes: proto.Uint64(1), SwapUsedBytes: proto.Uint64(2)},
		"used without a total": {SwapUsedBytes: proto.Uint64(2)},
		"33 disks":             {Disks: nodeDisks(33)},
		"relative mount":       disk(func(d *daemonv1.NodeDisk) { d.MountPoint = "z" }),
		"no mount":             disk(func(d *daemonv1.NodeDisk) { d.MountPoint = "" }),
		"256 bytes":            disk(func(d *daemonv1.NodeDisk) { d.MountPoint = "/z" + strings.Repeat("m", 254) }),
		"control character":    disk(func(d *daemonv1.NodeDisk) { d.MountPoint = "/z\n" }),
		"the same mount":       disk(func(d *daemonv1.NodeDisk) { d.MountPoint = "/mnt/000" }),
		"not sorted":           disk(func(d *daemonv1.NodeDisk) { d.MountPoint = "/" }),
		"disk above 2^62":      disk(func(d *daemonv1.NodeDisk) { d.TotalBytes = 1<<62 + 1 }),
		"more used":            disk(func(d *daemonv1.NodeDisk) { d.UsedBytes = 11 }),
		"no purpose":           disk(func(d *daemonv1.NodeDisk) { d.Purposes = nil }),
		"unspecified purpose":  disk(func(d *daemonv1.NodeDisk) { d.Purposes = []daemonv1.NodeDiskPurpose{0} }),
		"unknown purpose":      disk(func(d *daemonv1.NodeDisk) { d.Purposes = []daemonv1.NodeDiskPurpose{8} }),
		"the same purpose":     disk(func(d *daemonv1.NodeDisk) { d.Purposes = []daemonv1.NodeDiskPurpose{1, 2, 1} }),
		"eight purposes":       disk(func(d *daemonv1.NodeDisk) { d.Purposes = []daemonv1.NodeDiskPurpose{1, 2, 3, 4, 5, 6, 7, 1} }),
	} {
		if ValidateNodeUse(n) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

// Every purpose of the contract has a name, and every accounting a value.
//
// Task: TASK-0580 AC-01
func TestHostFactNamesAreComplete(t *testing.T) {
	for n, name := range daemonv1.NodeDiskPurpose_name {
		if _, ok := diskPurposes[daemonv1.NodeDiskPurpose(n)]; ok == (n == 0) {
			t.Errorf("%s has a name: %t", name, ok)
		}
	}
	for n, name := range daemonv1.SwapAccounting_name {
		if v, ok := swapAccountings[daemonv1.SwapAccounting(n)]; !ok || (v == "") != (n == 0) {
			t.Errorf("%s is %q", name, v)
		}
	}
}

// Task: TASK-0580 AC-01
func TestCanonicalAdvertisedIPs(t *testing.T) {
	got, bad := canonicalAdvertisedIPs([]string{"203.0.113.7", "2001:DB8:0::7", "10.0.0.1"})
	if want := []string{"203.0.113.7", "2001:db8::7", "10.0.0.1"}; !slices.Equal(got, want) || bad != nil {
		t.Fatalf("%q, %v, want %q", got, bad, want)
	}
	if got, bad := canonicalAdvertisedIPs(nil); got == nil || len(got) != 0 || bad != nil {
		t.Fatalf("an empty list is %v, %v", got, bad)
	}
	for _, ip := range []string{"", "node.example.test", "203.0.113.0/24", "0.0.0.0", "::", "127.0.0.1", "127.9.9.9", "::1", "169.254.1.1", "fe80::1", "fe80::1%eth0",
		"fd00::1%eth0", "224.0.0.1", "ff02::1", "255.255.255.255", "0.1.2.3", "::ffff:203.0.113.7", "203.0.113.7", "2001:DB8::7"} {
		_, bad := canonicalAdvertisedIPs([]string{"203.0.113.7", "2001:db8::7", ip})
		if len(bad) != 1 || bad[0].Pointer != "/advertised_ips/2" {
			t.Errorf("%q: %v, want an error for /advertised_ips/2", ip, bad)
		}
	}
	if _, bad := canonicalAdvertisedIPs(make([]string, 33)); len(bad) != 1 || bad[0].Pointer != "/advertised_ips" {
		t.Errorf("33 addresses: %v", bad)
	}
}

// Only the latest sample keeps its disks, and the disks leave with it.
//
// Task: TASK-0580 AC-01
func TestStatsKeepOnlyTheLatestDisks(t *testing.T) {
	st, start := NewStats(), time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	for i := range 3 {
		var s StatsSample
		s.AddNodeUse(&daemonv1.NodeResources{LoadAvg1Permille: proto.Uint32(uint32(i)), Disks: nodeDisks(i + 1)})
		s.SampledAt = start.Add(ReportInterval * time.Duration(i))
		st.Record("a", s, s.SampledAt)
	}
	got := st.Samples("a", start.Add(3*ReportInterval))
	var kept []int
	for i, s := range got {
		kept = append(kept, len(s.Disks))
		if s.LoadAvg1Permille == nil || *s.LoadAvg1Permille != i || s.LoadAvg5Permille != nil || s.SwapTotalBytes != nil {
			t.Errorf("sample %d: %+v", i, s)
		}
	}
	if !slices.Equal(kept, []int{0, 0, 3}) {
		t.Fatalf("disks per sample %v, want only the latest", kept)
	}
	if want := (NodeDisk{MountPoint: "/mnt/002", TotalBytes: 10, UsedBytes: 10, Purposes: []string{"root"}}); !reflect.DeepEqual(got[2].Disks[2], want) {
		t.Errorf("disk %+v, want %+v", got[2].Disks[2], want)
	}
	if got := st.Samples("a", start.Add(StatsWindow+3*ReportInterval)); len(got) != 0 {
		t.Fatalf("%d samples after the window", len(got))
	}
}
