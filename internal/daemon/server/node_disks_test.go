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
	// report has MaxReported servers; the IDs set its size to the byte.
	report := func(idBytes int) *daemonv1.ResourceReport {
		mo := (&Manager{}).NewMonitor()
		mo.Now = func() time.Time { return now }
		for i := range MaxReported {
			id := "c" + strconv.Itoa(i)
			mo.samples[id] = []sample{{at: now.Add(-30 * time.Second)}, {at: now, memory: 1 << 30, limit: 2 << 30}}
			length := idBytes / MaxReported
			if i < idBytes%MaxReported {
				length++
			}
			mo.server[id] = strings.Repeat("s", length-3) + strconv.Itoa(100+i)
		}
		return mo.Report(t.Context(), nil, func(context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus) {
			return &daemonv1.NodeResources{MemoryTotalBytes: 4096, Disks: disks}, nil
		})
	}
	small := report(30 * MaxReported)
	if len(small.GetServers()) != MaxReported || len(small.GetNode().GetDisks()) != len(disks) {
		t.Fatalf("a report of %d bytes has %d servers and %d disks", proto.Size(small), len(small.GetServers()), len(small.GetNode().GetDisks()))
	}
	// Every size around the limit: the link adds the epoch and drops a report
	// above 64 KiB.
	with, without := 0, 0
	room := 64<<10 - proto.Size(report(500*MaxReported))
	for idBytes := 500*MaxReported + room - 60; idBytes < 500*MaxReported+room+20; idBytes++ {
		r := report(idBytes)
		if len(r.GetServers()) != MaxReported || r.GetNode().GetMemoryTotalBytes() != 4096 {
			t.Fatalf("%d ID bytes: %d servers", idBytes, len(r.GetServers()))
		}
		r.Epoch = 1<<64 - 1
		if size := proto.Size(r); size > 64<<10 {
			t.Fatalf("the link would drop the report of %d bytes with %d disks", size, len(r.GetNode().GetDisks()))
		}
		switch len(r.GetNode().GetDisks()) {
		case len(disks):
			with++
		case 0:
			without++
		default:
			t.Fatalf("%d ID bytes: %d disks", idBytes, len(r.GetNode().GetDisks()))
		}
	}
	if with == 0 || without == 0 {
		t.Fatalf("the limit is not in the tested range: %d reports with and %d without disks", with, without)
	}
}
