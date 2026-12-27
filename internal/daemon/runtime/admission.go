package runtime

import (
	"context"
	"sync"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// Admission serializes all disk reservations across all server actors on one
// filesystem. Reserving the full headroom even when some log bytes already
// exist is conservative. Holds are transient reservations (a volume being
// allocated, a pull, config staging, installer headroom) released when the
// effect ends; every Admission of the daemon shares one lock (the daemon-wide
// admission lock, SPEC-0001 D21, SPEC-0002 D23, D33).
type Admission struct {
	mu       *sync.Mutex
	Free     func(context.Context) (uint64, error)
	Reserve  uint64
	Headroom uint64
	held     map[string]bool
	holds    map[string]uint64

	// Ledger mode (SPEC-0003 D5, S1): every reservation is a commitment on
	// the node's shared fs.Ledger for the filesystem of dir, so container
	// headroom, volume images, installer scratch and server roots on one
	// filesystem admit against one account. Restored commitments are
	// re-registered without admission (Recount, Restore).
	ledger *fs.Ledger
	dir    string
	res    map[string]*fs.Reservation
}

// NewLedgerAdmission is an Admission on the shared ledger for the filesystem
// of dir (an operator-selected host directory). headroom is the per-container
// reservation (0 for a filesystem that only takes holds).
func NewLedgerAdmission(mu *sync.Mutex, ledger *fs.Ledger, dir string, reserve, headroom uint64) *Admission {
	a := NewSharedAdmission(mu, nil, reserve, headroom)
	a.ledger, a.dir, a.res = ledger, dir, map[string]*fs.Reservation{}
	return a
}

// ContainerHeadroom is the per-container reservation of NewAdmission.
func ContainerHeadroom(logBytes uint64) uint64 { return logBytes + (64 << 20) + (16 << 20) }

func toInt64(n uint64) int64 {
	if n > 1<<62 {
		return 1 << 62
	}
	return int64(n)
}

func containerKey(id string) string { return "container:" + id }
func holdKey(key string) string     { return "hold:" + key }

func NewAdmission(free func(context.Context) (uint64, error), reserve, logBytes uint64) *Admission {
	return NewSharedAdmission(&sync.Mutex{}, free, reserve, logBytes+(64<<20)+(16<<20))
}

// NewSharedAdmission builds an Admission for another filesystem that shares
// the daemon-wide lock. headroom is the per-container reservation (0 for a
// filesystem that only takes holds).
func NewSharedAdmission(mu *sync.Mutex, free func(context.Context) (uint64, error), reserve, headroom uint64) *Admission {
	return &Admission{mu: mu, Free: free, Reserve: reserve, Headroom: headroom, held: map[string]bool{}, holds: map[string]uint64{}}
}

// Lock is the daemon-wide admission lock, for further filesystems.
func (a *Admission) Lock() *sync.Mutex { return a.mu }

func (a *Admission) Recount(containers []Container) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ledger != nil {
		// Existing containers keep their headroom after a restart: restored
		// without admission, so a low-disk restart refuses new reservations
		// instead of over-admitting (S1).
		for key, r := range a.res {
			if len(key) > 10 && key[:10] == "container:" {
				r.Release()
				delete(a.res, key)
			}
		}
		for _, c := range containers {
			if a.res[containerKey(c.ServerID)] == nil {
				a.res[containerKey(c.ServerID)] = a.ledger.Restore(a.dir, toInt64(a.containerHeadroom(c)))
			}
		}
		return
	}
	a.held = map[string]bool{}
	for _, c := range containers {
		a.held[c.ServerID] = true
	}
}

// committed is the reserved total; the caller holds the lock.
func (a *Admission) committed(n int) (uint64, bool) {
	count := uint64(max(n, 0))
	total := count * a.Headroom
	if a.Headroom != 0 && total/a.Headroom != count {
		return 0, false
	}
	for _, h := range a.holds {
		if total+h < total {
			return 0, false
		}
		total += h
	}
	return total, true
}

// Acquire returns whether a new reservation was made; failed effects release
// only their new reservation. Existing containers retain their unused headroom.
func (a *Admission) Acquire(ctx context.Context, id string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ledger != nil {
		if a.res[containerKey(id)] != nil {
			return false, nil
		}
		if a.Headroom == 0 {
			return false, Failure("disk_reserve_exceeded")
		}
		r, err := a.ledger.Reserve(ctx, a.dir, toInt64(a.Reserve), toInt64(a.Headroom))
		if err != nil {
			return false, Failure("disk_reserve_exceeded")
		}
		a.res[containerKey(id)] = r
		return true, nil
	}
	free, err := a.Free(ctx)
	if err != nil {
		return false, err
	}
	n := len(a.held)
	fresh := !a.held[id]
	if fresh {
		n++
	}
	total, ok := a.committed(n)
	if a.Headroom == 0 || !ok || free < a.Reserve || total > free-a.Reserve {
		return false, Failure("disk_reserve_exceeded")
	}
	a.held[id] = true
	return fresh, nil
}

func (a *Admission) Release(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r := a.res[containerKey(id)]; r != nil {
		r.Release()
		delete(a.res, containerKey(id))
	}
	delete(a.held, id)
}

// Hold reserves bytes under key from free space − reserve, together with all
// container headroom and other holds; an existing hold of key is replaced.
func (a *Admission) Hold(ctx context.Context, key string, bytes uint64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ledger != nil {
		if r := a.res[holdKey(key)]; r != nil {
			if err := r.Resize(ctx, toInt64(bytes)); err != nil {
				return Failure("disk_reserve_exceeded")
			}
			return nil
		}
		r, err := a.ledger.Reserve(ctx, a.dir, toInt64(a.Reserve), toInt64(bytes))
		if err != nil {
			return Failure("disk_reserve_exceeded")
		}
		a.res[holdKey(key)] = r
		return nil
	}
	free, err := a.Free(ctx)
	if err != nil {
		return err
	}
	old := a.holds[key]
	delete(a.holds, key)
	total, ok := a.committed(len(a.held))
	if !ok || total+bytes < total || free < a.Reserve || total+bytes > free-a.Reserve {
		if old != 0 {
			a.holds[key] = old
		}
		return Failure("disk_reserve_exceeded")
	}
	a.holds[key] = bytes
	return nil
}

// Unhold releases a hold.
func (a *Admission) Unhold(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r := a.res[holdKey(key)]; r != nil {
		r.Release()
		delete(a.res, holdKey(key))
	}
	delete(a.holds, key)
}

// Restore re-registers a hold that existed before a restart without an
// admission check (ledger mode; § Setup order). A later Hold of the same key
// resizes it.
func (a *Admission) Restore(key string, bytes uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ledger == nil {
		a.holds[key] = bytes
		return
	}
	if r := a.res[holdKey(key)]; r != nil {
		r.Release()
	}
	a.res[holdKey(key)] = a.ledger.Restore(a.dir, toInt64(bytes))
}
