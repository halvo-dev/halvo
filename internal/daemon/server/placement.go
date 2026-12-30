package server

import (
	"context"
	"slices"
	"sync"

	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// Placement is the node-wide CPU placement lock of SPEC-0004 D62 with the
// shared pool of § 8: computing a cpuset and creating or starting every
// container (shared server, dedicated server, installer, fixup) and every
// live cpuset update run under it. Lock order: server actor → placement
// lock, never the reverse.
type Placement struct {
	mu sync.Mutex
	// Topology returns the node's physical cores (nil = unknown).
	Topology func() []resources.Core
	Runtime  runtime.Runtime
	Tasks    runtime.Tasks
	Updater  runtime.Updater
	// Hook pauses or fails a step in tests ("pool", "narrowed:<id>").
	Hook func(step string) error
}

func (p *Placement) hook(step string) error {
	if p != nil && p.Hook != nil {
		return p.Hook(step)
	}
	return nil
}

// Lock takes the placement lock; the returned function releases it.
func (p *Placement) Lock() func() {
	if p == nil {
		return func() {}
	}
	p.mu.Lock()
	return p.mu.Unlock
}

func (p *Placement) all() []uint32 {
	if p == nil || p.Topology == nil {
		return nil
	}
	var out []uint32
	for _, c := range p.Topology() {
		out = append(out, c.Logical...)
	}
	slices.Sort(out)
	return out
}

// dedicatedHeld returns the CPUs held by running dedicated containers other
// than except (their running cpusets, D73).
func (p *Placement) dedicatedHeld(ctx context.Context, except string) (map[uint32]string, error) {
	held := map[uint32]string{}
	if p == nil || p.Runtime == nil {
		return held, nil
	}
	containers, err := p.Runtime.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range containers {
		if !c.Running || !c.Dedicated || c.ServerID == except {
			continue
		}
		cpus, err := resources.ParseCPUList(c.Cpuset)
		if err != nil {
			return nil, err
		}
		for _, cpu := range cpus {
			held[cpu] = c.ServerID
		}
	}
	return held, nil
}

// pool is the shared pool: every logical CPU not held by a running
// dedicated container; nil when the topology is unknown.
func (p *Placement) pool(held map[uint32]string) []uint32 {
	var out []uint32
	for _, cpu := range p.all() {
		if _, ok := held[cpu]; !ok {
			out = append(out, cpu)
		}
	}
	return out
}

// SharedLocked is the cpuset of a new shared container (the placement lock
// is held): "" (all CPUs) while no dedicated container runs, else the pool.
func (p *Placement) SharedLocked(ctx context.Context, self string) (string, int, error) {
	held, err := p.dedicatedHeld(ctx, self)
	if err != nil {
		return "", 0, err
	}
	if len(held) == 0 {
		return "", len(p.all()), nil
	}
	pool := p.pool(held)
	if len(pool) == 0 {
		return "", 0, resources.ErrCoresUnavailable
	}
	return resources.FormatCPUList(pool), len(pool), nil
}

// DedicatedLocked validates a dedicated placement (D14) and narrows every
// shared container to the new pool before the dedicated container is
// created: the CPUs must exist, form whole cores, not intersect another
// running dedicated server, and leave the pool non-empty; an empty list is
// the stale allocation. It returns the container's cpuset.
func (p *Placement) DedicatedLocked(ctx context.Context, self string, cpus []uint32) (string, error) {
	if p == nil || len(cpus) == 0 {
		return "", resources.ErrCoresUnavailable
	}
	cores := []resources.Core(nil)
	if p.Topology != nil {
		cores = p.Topology()
	}
	if len(cores) == 0 {
		return "", resources.ErrCoresUnavailable
	}
	want := map[uint32]bool{}
	for _, c := range cpus {
		want[c] = true
	}
	covered := 0
	for _, core := range cores {
		in := 0
		for _, l := range core.Logical {
			if want[l] {
				in++
			}
		}
		if in != 0 && in != len(core.Logical) {
			return "", resources.ErrCoresUnavailable // a partial core
		}
		covered += in
	}
	if covered != len(want) {
		return "", resources.ErrCoresUnavailable // a CPU the topology lacks
	}
	held, err := p.dedicatedHeld(ctx, self)
	if err != nil {
		return "", err
	}
	for c := range want {
		if _, taken := held[c]; taken {
			return "", resources.ErrCoresUnavailable
		}
		held[c] = self
	}
	pool := p.pool(held)
	if len(pool) == 0 {
		return "", resources.ErrCoresUnavailable
	}
	if err = p.hook("pool"); err != nil {
		return "", err
	}
	if err = p.narrowLocked(ctx, self, resources.FormatCPUList(pool), false); err != nil {
		return "", err
	}
	return resources.FormatCPUList(cpus), nil
}

// narrowLocked sets the cpuset of every shared server container and every
// installer and fixup container (any state) to pool.
// With all (no dedicated container runs) a container on all CPUs ("") is
// already right.
func (p *Placement) narrowLocked(ctx context.Context, self, pool string, all bool) error {
	if p.Updater == nil {
		return nil
	}
	containers, err := p.Runtime.List(ctx)
	if err != nil {
		return err
	}
	for _, c := range containers {
		if c.Dedicated || c.ServerID == self || c.ObservationFailed {
			continue
		}
		if c.Cpuset == pool || (all && c.Cpuset == "") {
			continue
		}
		if err = p.Updater.Update(ctx, c.ID, runtime.Resources{Cpuset: pool}, true); err != nil {
			return err
		}
		if err = p.hook("narrowed:" + c.ServerID); err != nil {
			return err
		}
	}
	if p.Tasks == nil {
		return nil
	}
	tasks, err := p.Tasks.ListTasks(ctx)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Status == runtime.TaskExited || t.Status == runtime.TaskDead || t.Labels["halvo.role"] == runtime.RoleLook {
			continue // never runs again, or never at all
		}
		if err = p.Updater.Update(ctx, t.ID, runtime.Resources{Cpuset: pool}, true); err != nil {
			return err
		}
	}
	return nil
}

// Widen is the reconciler part of § 8 (every 10 s, under the lock): shared
// containers follow the current pool, so a pool that grew after a
// dedicated server stopped, or a crash between narrowing steps, is repaired.
func (p *Placement) Widen(ctx context.Context) error {
	if p == nil || p.Updater == nil || p.Runtime == nil {
		return nil
	}
	unlock := p.Lock()
	defer unlock()
	held, err := p.dedicatedHeld(ctx, "")
	if err != nil {
		return err
	}
	pool := p.pool(held)
	if len(pool) == 0 {
		return nil // unknown topology: nothing was narrowed
	}
	return p.narrowLocked(ctx, "", resources.FormatCPUList(pool), len(held) == 0)
}
