package runtime

// SetHeadroom changes the reservation per container (SPEC-0017 D9: the panel
// changed the log limits of containers). An existing container keeps the log
// limits it was created with, so its reservation never shrinks here. A growing
// one is raised without admission, like after a restart: a full disk then
// refuses new reservations instead of over-admitting (S-06).
func (a *Admission) SetHeadroom(bytes uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	grows := bytes > a.Headroom
	a.Headroom = bytes
	if a.ledger == nil || !grows {
		return
	}
	for key, r := range a.res {
		if len(key) > 10 && key[:10] == "container:" {
			r.Release()
			a.res[key] = a.ledger.Restore(a.dir, toInt64(bytes))
		}
	}
}
