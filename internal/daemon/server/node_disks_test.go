package server

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
)

// The disks of the node are part of a report that has room for them, with
// the epoch the link adds. Otherwise they are left out; they never displace
// a server.
//
// Task: TASK-0580 AC-01
func TestReportLeavesDisksOutAbove64KiB(t *testing.T) {
	now := time.Now()
	disks := make([]*daemonv1.NodeDisk, 32)
	for i := range disks {
		disks[i] = &daemonv1.NodeDisk{MountPoint: "/" + strings.Repeat("m", 252) + strconv.Itoa(10+i), TotalBytes: 1 << 40, UsedBytes: 1 << 39, Purposes: []daemonv1.NodeDiskPurpose{1, 2, 3}}
	}
	report := func(idLength int) *daemonv1.ResourceReport {
		mo := (&Manager{}).NewMonitor()
		mo.Now = func() time.Time { return now }
		for i := range MaxReported {
			id := "c" + strconv.Itoa(i)
			mo.samples[id] = []sample{{at: now.Add(-30 * time.Second)}, {at: now, memory: 1 << 30, limit: 2 << 30}}
			mo.server[id] = strings.Repeat("s", idLength-3) + strconv.Itoa(100+i)
		}
		return mo.Report(t.Context(), nil, func(context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus) {
			return &daemonv1.NodeResources{MemoryTotalBytes: 4096, Disks: disks}, nil
		})
	}
	if r := report(30); len(r.GetServers()) != MaxReported || len(r.GetNode().GetDisks()) != len(disks) {
		t.Errorf("a report of %d bytes has %d servers and %d disks", proto.Size(r), len(r.GetServers()), len(r.GetNode().GetDisks()))
	}
	with, without := 0, 0
	for length := 540; length <= 600; length++ {
		r := report(length)
		if len(r.GetServers()) != MaxReported || r.GetNode().GetMemoryTotalBytes() != 4096 {
			t.Fatalf("ID length %d: %d servers", length, len(r.GetServers()))
		}
		r.Epoch = 1<<64 - 1
		if size := proto.Size(r); size > 64<<10 {
			t.Fatalf("ID length %d: the link would drop the report of %d bytes with %d disks", length, size, len(r.GetNode().GetDisks()))
		}
		switch len(r.GetNode().GetDisks()) {
		case len(disks):
			with++
		case 0:
			without++
		default:
			t.Fatalf("ID length %d: %d disks", length, len(r.GetNode().GetDisks()))
		}
	}
	if with == 0 || without == 0 {
		t.Fatalf("the limit is not in the tested range: %d with and %d without disks", with, without)
	}
}
