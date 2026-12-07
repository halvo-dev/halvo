package datadir

import (
	"context"
	"testing"

	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/shared/ids"
)

// D78 refined for XFS (D86): the delalloc indirect reservation of an
// extent spanning a 256 MiB quota on 4 KiB blocks.
func TestQuotaSlack(t *testing.T) {
	if got := xfsWorstIndlen(65536, 4096); got != 271 {
		t.Fatalf("worst indlen %d", got)
	}
	if got := quotaSlack(xfsMagic, 4096, 256<<20, 2<<20); got != 272*4096 {
		t.Fatalf("XFS slack %d", got)
	}
	// Review minor 6: bounded by the longest XFS extent for large quotas.
	if got := quotaSlack(xfsMagic, 4096, 1<<40, 2<<20); got > 40<<20 || got < 32<<20 {
		t.Fatalf("XFS slack at 1 TiB %d", got)
	}
	if quotaSlack(xfsMagic, 4096, 1<<40, 2<<20) != quotaSlack(xfsMagic, 4096, 64<<40, 2<<20) {
		t.Fatal("XFS slack grows past the extent bound")
	}
	if got := quotaSlack(ext4Magic, 4096, 256<<20, 2<<20); got != 2<<20 {
		t.Fatalf("ext4 slack %d", got)
	}
	if got := quotaSlack(ext4Magic, 4096, 256<<20, 0); got != 4096 {
		t.Fatalf("ext4 slack without a folio size %d", got)
	}
	if got := quotaSlack(0x9123683E, 4096, 256<<20, 2<<20); got != 4096 {
		t.Fatalf("other slack %d", got)
	}
	if got := quotaSlack(xfsMagic, 0, 256<<20, 0); got <= 4096 {
		t.Fatalf("unknown block size %d", got)
	}
}

// The TASK-0036 E2E numbers: on XFS the project quota stopped the
// container's writes at 255.9 of 256 MiB (≈ 100 KB below the hard limit), on
// ext4 at 255 MiB (a 1 MiB chunk refused with 1 MiB − 4 KiB left: the
// delalloc reservation of its folio); both are exceeded. ext4 without a
// known folio size keeps the one-block rule.
func TestHardModeExceededPerFilesystem(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		magic int64
		folio int64
		used  int64
		want  DiskState
	}{
		{"xfs 255.9 MiB", xfsMagic, 2 << 20, 256<<20 - 100<<10, DiskExceeded},
		{"xfs at the limit", xfsMagic, 2 << 20, 256 << 20, DiskExceeded},
		{"xfs 254 MiB", xfsMagic, 2 << 20, 254 << 20, DiskWarning},
		{"xfs below 95 %", xfsMagic, 2 << 20, 200 << 20, DiskOK},
		{"ext4 255 MiB (1 MiB chunks)", ext4Magic, 2 << 20, 256<<20 - (1<<20 - 4096), DiskExceeded},
		{"ext4 2 MiB chunks", ext4Magic, 2 << 20, 256<<20 - (2<<20 - 4096), DiskExceeded},
		{"ext4 253 MiB", ext4Magic, 2 << 20, 253 << 20, DiskWarning},
		{"ext4 255 MiB, folio unknown", ext4Magic, 0, 256<<20 - (1<<20 - 4096), DiskWarning},
		{"ext4 one block below, folio unknown", ext4Magic, 0, 256<<20 - 4096, DiskExceeded},
	} {
		m, q, _ := fixture(quota.ModeProjectQuota, 10*gib, 10*gib, 0)
		m.cfg.Geometry = func(string) (int64, int64) { return tc.magic, 4096 }
		folio := tc.folio
		m.cfg.Folio = func() int64 { return folio }
		id := ids.New(ids.Server)
		if err := m.Create(ctx, id, 256<<20, ready); err != nil {
			t.Fatal(err)
		}
		q.used[id] = tc.used
		if got := m.Disk(ctx, id).State; got != tc.want {
			t.Errorf("%s: state %v, want %v", tc.name, got, tc.want)
		}
	}
}
