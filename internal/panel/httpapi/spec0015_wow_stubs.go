package httpapi

import "log/slog"

// wowStubs keeps the router's existing embedding compatible after W2 and W4
// moved all SPEC-0015 wow operations into their modules.
type wowStubs struct {
	logger *slog.Logger
}
