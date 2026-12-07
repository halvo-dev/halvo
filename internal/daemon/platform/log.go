package platform

import (
	"io"
	"log/slog"
)

// NewLogger is the daemon's process logger: JSON records at info level and
// above, written to w (standard error in halvod, which the installer's unit
// and the E2E harness capture). Every attribute passes the shared credential
// redaction (S-13, GA-16).
func NewLogger(w io.Writer) *slog.Logger {
	return newLevelLogger(w, slog.LevelInfo)
}
