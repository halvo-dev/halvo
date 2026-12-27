package runtime

// SetHeadroom changes the reservation per container (SPEC-0017 D9: the panel
// changed the log limits of containers). An existing container keeps the log
// limits it was created with, so its reservation only grows here. That happens
// without admission, like after a restart: a full disk then refuses new
// reservations instead of over-admitting (S-06).
func (a *Admission) SetHeadroom(bytes uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.Headroom = bytes
	if a.ledger == nil {
		return
	}
	for key, r := range a.res {
		if len(key) > 10 && key[:10] == "container:" && r.Bytes() < toInt64(bytes) {
			r.Release()
			a.res[key] = a.ledger.Restore(a.dir, toInt64(bytes))
		}
	}
}

// containerHeadroom is the reservation of a container that exists: at least
// that of a new one, and more if it was created with larger log limits.
func (a *Admission) containerHeadroom(c Container) uint64 {
	return max(a.Headroom, ContainerHeadroom(c.LogBytes))
}
