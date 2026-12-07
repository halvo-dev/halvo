package roots

import "context"

// FenceWrites checks the durable restore fence. The shared fs gate is drained
// and owned by the restore service; this early registry check also refuses
// stale files.write tokens without acquiring a root. Store errors fail closed.
func (r *Registry) FenceWrites(ctx context.Context, serverID string) bool {
	return r.cfg.WriteFenced != nil && r.cfg.WriteFenced(ctx, serverID)
}
