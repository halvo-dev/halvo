package datadir

import (
	"context"
	"testing"

	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Audit follow-up of TASK-0032, F03 (audit overlay): unlimited → finite
// passes the allocation and physical admission.
func TestUnlimitedToLimitedRechecksAdmission(t *testing.T) {
	m, q, _ := fixture(quota.ModeProjectQuota, 10*gib, gib, 0)
	id := ids.New(ids.Server)
	m.Track(id, Unlimited)
	q.limits[id] = Unlimited
	if err := m.Admit(context.Background(), id, gib); err == nil {
		t.Fatal("fixture should refuse admission")
	}
	if err := m.SetLimit(context.Background(), id, gib); err == nil {
		t.Fatalf("unlimited to limited admitted 1 GiB headroom with free=reserve=1 GiB; applied=%d", m.Applied(id))
	}
}

// F03 in both modes: with too little free space the transition is refused,
// with room it is applied.
func TestUnlimitedToLimitedBothModes(t *testing.T) {
	for _, mode := range []quota.Mode{quota.ModeProjectQuota, quota.ModeMeasured} {
		m, q, _ := fixture(mode, 10*gib, gib, 0)
		id := ids.New(ids.Server)
		m.Track(id, Unlimited)
		q.limits[id] = Unlimited
		if err := m.SetLimit(context.Background(), id, gib); err == nil {
			t.Fatal(mode, "admitted without headroom")
		}
		if m.Applied(id) != Unlimited {
			t.Fatal(mode, "a refused transition changed the limit")
		}
		m2, q2, _ := fixture(mode, 10*gib, 8*gib, 0)
		q2.limits[id] = Unlimited
		m2.Track(id, Unlimited)
		if err := m2.SetLimit(context.Background(), id, gib); err != nil || m2.Applied(id) != gib {
			t.Fatal(mode, "transition with room", err, m2.Applied(id))
		}
	}
}

// Final review X3: at start the kernel's enforced limit wins over a
// journaled limit that a crash between the kernel effect and the journal
// commit left behind, also for the live policy; equal values up to the
// kernel's 1 KiB rounding keep the journaled one; measured mode and an
// unreadable kernel keep the journaled one.
func TestRestoreLimitPrefersTheKernel(t *testing.T) {
	ctx := context.Background()
	m, q, _ := fixture(quota.ModeProjectQuota, 10*gib, 8*gib, 0)
	id := ids.New(ids.Server)
	q.limits[id] = 2 * gib // the kernel already has the grow
	if err := m.Remount(ctx, id, gib); err != nil {
		t.Fatal(err)
	}
	if m.Applied(id) != 2*gib {
		t.Fatal("restored the stale journaled limit", m.Applied(id))
	}
	if bytes, _ := m.Identity(id, 2*gib).Policy.Get(); bytes != 2*gib {
		t.Fatal("live policy", bytes)
	}
	q.limits[id] = 1024
	if got := m.RestoreLimit(ctx, id, 1000); got != 1000 {
		t.Fatal("rounding treated as a drift", got)
	}
	q.limits[id] = Unlimited
	if got := m.RestoreLimit(ctx, id, gib); got != Unlimited {
		t.Fatal("kernel without a limit", got)
	}
	q.failUsage = true
	if got := m.RestoreLimit(ctx, id, gib); got != gib {
		t.Fatal("unreadable kernel", got)
	}
	mm, mq, _ := fixture(quota.ModeMeasured, 10*gib, 8*gib, 0)
	mq.limits[id] = 2 * gib
	if got := mm.RestoreLimit(ctx, id, gib); got != gib {
		t.Fatal("measured mode used a kernel value", got)
	}
}
