package app_test

import (
	"log/slog"
	"testing"

	"github.com/halvo/halvo/internal/panel/app"
)

// SPEC-0014 D6 (TASK-0135): --log-level is the base; app.debug only lowers
// the threshold to debug and never raises a debug base.
func TestLevelFor(t *testing.T) {
	for _, c := range []struct {
		debug      bool
		base, want slog.Level
	}{
		{false, slog.LevelInfo, slog.LevelInfo},
		{true, slog.LevelInfo, slog.LevelDebug},
		{false, slog.LevelWarn, slog.LevelWarn},
		{true, slog.LevelError, slog.LevelDebug},
		{false, slog.LevelDebug, slog.LevelDebug},
		{true, slog.LevelDebug, slog.LevelDebug},
	} {
		if got := app.LevelFor(c.debug, c.base); got != c.want {
			t.Errorf("LevelFor(%v, %v) = %v, want %v", c.debug, c.base, got, c.want)
		}
	}
}
