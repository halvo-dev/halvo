package console

import "sync/atomic"

// Console output limits of NodeSettings fields 23 and 24 (TASK-0560). The
// panel validates the ranges; the daemon clamps them again as its own bound.
const (
	DefaultLinesPerSecond = 2000
	MaxLinesPerSecond     = 20000
	DefaultBacklogLines   = 500
	MaxBacklogLines       = 5000
	// MaxBacklogBytes caps the backlog at every line limit.
	MaxBacklogBytes = 1 << 20
)

type limitValues struct{ perSecond, backlog int }

// Limits are the node's console limits, shared by every pipeline of the
// daemon. A pipeline reads them on each use, so a changed setting reaches a
// running server without a restart. The zero value and nil are the defaults.
type Limits struct{ values atomic.Pointer[limitValues] }

// Set replaces the limits. Zero means the default. Nil does nothing.
func (l *Limits) Set(linesPerSecond, backlogLines uint32) {
	if l == nil {
		return
	}
	l.values.Store(&limitValues{
		perSecond: limit(linesPerSecond, DefaultLinesPerSecond, MaxLinesPerSecond),
		backlog:   limit(backlogLines, DefaultBacklogLines, MaxBacklogLines),
	})
}

func limit(value uint32, def, most int) int {
	if value == 0 {
		return def
	}
	return int(min(value, uint32(most))) //nolint:gosec // most is one of the small constants above
}

func (l *Limits) load() limitValues {
	if l != nil {
		if v := l.values.Load(); v != nil {
			return *v
		}
	}
	return limitValues{perSecond: DefaultLinesPerSecond, backlog: DefaultBacklogLines}
}
