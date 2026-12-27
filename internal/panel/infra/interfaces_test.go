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

// The bounds of the interface addresses and the swap accounting (S-07): only
// what is outside of them is left out, and the report still counts. A list
// without a valid address is "not reported", never "no address".
//
// Task: TASK-0580 AC-01
func TestHostFactsOutOfBoundsAreLeftOut(t *testing.T) {
	type facts struct {
		addresses string
		swap      string
		leftOut   string
	}
	const good = `{"interface":"eth0","address":"198.51.100.7"}`
	mixed := func(pairs ...string) *daemonv1.NodeRuntimeReport {
		return addressReport(append(pairs, "eth0", "198.51.100.7")...)
	}
	var first64 []string
	for i := range 64 {
		first64 = append(first64, fmt.Sprintf(`{"interface":"eth0","address":"10.0.0.%d"}`, i))
	}
	all := "[" + strings.Join(first64, ",") + "]"
	one := "infra: 1 of 2 interface addresses left out"
	unknown := addressReport("eth0", "198.51.100.7")
	unknown.SwapAccounting = 3
	tests := map[string]struct {
		report *daemonv1.NodeRuntimeReport
		want   facts
	}{
		"older node":          {&daemonv1.NodeRuntimeReport{}, facts{}},
		"no address":          {addressReport(), facts{"[]", "supported", ""}},
		"addresses":           {mixed("abcdefghijklmno", "2001:db8::7"), facts{`[{"interface":"abcdefghijklmno","address":"2001:db8::7"},` + good + `]`, "supported", ""}},
		"64 addresses":        {manyAddresses(64), facts{all, "", ""}},
		"65 addresses":        {manyAddresses(65), facts{all, "", "infra: 1 of 65 interface addresses left out"}},
		"unknown accounting":  {unknown, facts{"[" + good + "]", "", "infra: unknown swap accounting left out"}},
		"only accounting bad": {&daemonv1.NodeRuntimeReport{SwapAccounting: 3}, facts{"", "", "infra: unknown swap accounting left out"}},
		"no valid address":    {addressReport("eth0", "127.0.0.1"), facts{"", "supported", "infra: 1 of 1 interface addresses left out"}},
		"no interface":        {mixed("", "10.0.0.1"), facts{"[" + good + "]", "supported", one}},
		"long interface":      {mixed("abcdefghijklmnop", "10.0.0.1"), facts{"[" + good + "]", "supported", one}},
		"control character":   {mixed("eth\x1b", "10.0.0.1"), facts{"[" + good + "]", "supported", one}},
		"interface not ASCII": {mixed("ethü", "10.0.0.1"), facts{"[" + good + "]", "supported", one}},
	}
	for _, a := range []string{"", "example.test", "10.0.0.1/24", "010.0.0.1", "2001:DB8::7", "2001:db8:0::7", "::ffff:10.0.0.1", "fd00::1%eth0", "[fd00::1]",
		"127.0.0.1", "::1", "169.254.1.1", "fe80::1", "0.0.0.0", "::", "224.0.0.1", "ff02::1", strings.Repeat("1", 5000)} {
		tests["address "+a[:min(len(a), 20)]] = struct {
			report *daemonv1.NodeRuntimeReport
			want   facts
		}{mixed("eth0", a), facts{"[" + good + "]", "supported", one}}
	}
	for name, tt := range tests {
		if err := ValidateNodeRuntime(tt.report); err != nil {
			t.Errorf("%s refuses the whole report: %v", name, err)
		}
		addresses, swap, err := hostFactsOf(tt.report)
		if err != nil {
			t.Fatal(err)
		}
		got := facts{addresses: string(addresses)}
		if swap != nil {
			got.swap = *swap
		}
		if err := CheckHostFacts(tt.report); err != nil {
			got.leftOut = err.Error()
		}
		if got != tt.want {
			t.Errorf("%s: %+v, want %+v", name, got, tt.want)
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

// The bounds of the load, the swap and the disks (S-07): only what is
// outside of them is left out.
//
// Task: TASK-0580 AC-01
func TestNodeUseOutOfBoundsIsLeftOut(t *testing.T) {
	// use reports a good load and swap, the disk /mnt/000 and a second one.
	use := func(change func(*daemonv1.NodeDisk)) *daemonv1.NodeResources {
		list := nodeDisks(2)
		change(list[1])
		return &daemonv1.NodeResources{LoadAvg1Permille: proto.Uint32(7), SwapTotalBytes: proto.Uint64(4), SwapUsedBytes: proto.Uint64(3), Disks: list}
	}
	type sample struct {
		load, total, used int64 // -1 is absent
		mounts            string
		leftOut           string
	}
	check := func(name string, n *daemonv1.NodeResources, want sample) {
		t.Helper()
		var s StatsSample
		got := sample{load: -1, total: -1, used: -1}
		if err := s.AddNodeUse(n); err != nil {
			got.leftOut = err.Error()
		}
		if s.LoadAvg1Permille != nil {
			got.load = int64(*s.LoadAvg1Permille)
		}
		if s.SwapTotalBytes != nil {
			got.total = *s.SwapTotalBytes
		}
		if s.SwapUsedBytes != nil {
			got.used = *s.SwapUsedBytes
		}
		var mounts []string
		for _, d := range s.Disks {
			mounts = append(mounts, d.MountPoint)
		}
		if got.mounts = strings.Join(mounts, " "); got != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
	var mounts32 []string
	for _, d := range nodeDisks(32) {
		mounts32 = append(mounts32, d.GetMountPoint())
	}
	all := strings.Join(mounts32, " ")
	long := "/z" + strings.Repeat("m", 253)
	check("older node", &daemonv1.NodeResources{}, sample{load: -1, total: -1, used: -1})
	check("no swap", &daemonv1.NodeResources{SwapTotalBytes: proto.Uint64(0), SwapUsedBytes: proto.Uint64(0)}, sample{load: -1})
	check("full", &daemonv1.NodeResources{LoadAvg1Permille: proto.Uint32(math.MaxUint32), SwapTotalBytes: proto.Uint64(1 << 62), SwapUsedBytes: proto.Uint64(1 << 62), Disks: nodeDisks(32)},
		sample{load: math.MaxUint32, total: 1 << 62, used: 1 << 62, mounts: all})
	check("33 disks", &daemonv1.NodeResources{Disks: nodeDisks(33)}, sample{load: -1, total: -1, used: -1, mounts: all, leftOut: "infra: 1 of 33 disks left out"})
	check("all purposes", use(func(d *daemonv1.NodeDisk) { d.Purposes = []daemonv1.NodeDiskPurpose{7, 6, 5, 4, 3, 2, 1} }), sample{7, 4, 3, "/mnt/000 /mnt/001", ""})
	check("255 bytes", use(func(d *daemonv1.NodeDisk) { d.MountPoint = long }), sample{7, 4, 3, "/mnt/000 " + long, ""})
	check("not sorted", use(func(d *daemonv1.NodeDisk) { d.MountPoint = "/" }), sample{7, 4, 3, "/ /mnt/000", ""})
	for name, n := range map[string]*daemonv1.NodeResources{
		"swap above 2^62":      {SwapTotalBytes: proto.Uint64(1<<62 + 1), SwapUsedBytes: proto.Uint64(1)},
		"more swap used":       {SwapTotalBytes: proto.Uint64(1), SwapUsedBytes: proto.Uint64(2)},
		"used without a total": {SwapUsedBytes: proto.Uint64(2)},
	} {
		n.LoadAvg1Permille, n.Disks = proto.Uint32(7), nodeDisks(1)
		check(name, n, sample{7, -1, -1, "/mnt/000", "infra: swap use outside its bounds left out"})
	}
	for name, change := range map[string]func(*daemonv1.NodeDisk){
		"relative mount":      func(d *daemonv1.NodeDisk) { d.MountPoint = "z" },
		"no mount":            func(d *daemonv1.NodeDisk) { d.MountPoint = "" },
		"256 bytes":           func(d *daemonv1.NodeDisk) { d.MountPoint = long + "m" },
		"control character":   func(d *daemonv1.NodeDisk) { d.MountPoint = "/z\n" },
		"the same mount":      func(d *daemonv1.NodeDisk) { d.MountPoint = "/mnt/000" },
		"disk above 2^62":     func(d *daemonv1.NodeDisk) { d.TotalBytes = 1<<62 + 1 },
		"more used":           func(d *daemonv1.NodeDisk) { d.UsedBytes = 11 },
		"no purpose":          func(d *daemonv1.NodeDisk) { d.Purposes = nil },
		"unspecified purpose": func(d *daemonv1.NodeDisk) { d.Purposes = []daemonv1.NodeDiskPurpose{0} },
		"unknown purpose":     func(d *daemonv1.NodeDisk) { d.Purposes = []daemonv1.NodeDiskPurpose{8} },
		"the same purpose":    func(d *daemonv1.NodeDisk) { d.Purposes = []daemonv1.NodeDiskPurpose{1, 2, 1} },
		"eight purposes":      func(d *daemonv1.NodeDisk) { d.Purposes = []daemonv1.NodeDiskPurpose{1, 2, 3, 4, 5, 6, 7, 1} },
	} {
		check(name, use(change), sample{7, 4, 3, "/mnt/000", "infra: 1 of 2 disks left out"})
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
		if err := s.AddNodeUse(&daemonv1.NodeResources{LoadAvg1Permille: proto.Uint32(uint32(i)), Disks: nodeDisks(i + 1)}); err != nil {
			t.Fatal(err)
		}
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
