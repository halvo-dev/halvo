package fileops

import "context"

// DrainRestore cancels and awaits all current operations. Unlike deletion it
// installs no permanent in-memory tombstone: the durable fence refuses new
// work, and disappears only after restore completion or server deletion.
func (m *Manager) DrainRestore(ctx context.Context, serverID string) error {
	m.mu.Lock()
	m.init()
	var ids []string
	for id, l := range m.ops {
		if l.serverID == serverID {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.closeOp(id, errCanceled)
	}
	stop := context.AfterFunc(ctx, func() { m.mu.Lock(); m.cond.Broadcast(); m.mu.Unlock() })
	defer stop()
	m.mu.Lock()
	defer m.mu.Unlock()
	for m.holding[serverID] > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		m.cond.Wait()
	}
	return nil
}
