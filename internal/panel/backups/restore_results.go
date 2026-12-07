package backups

import (
	"context"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// restoreSkips keeps the uint32 count even when its untrusted display sample
// is rejected. No sample value is logged or used as a filesystem input.
func (s *Service) restoreSkips(ctx context.Context, id string, outcome *daemonv1.RestoreOutcome) (*int64, []string) {
	count := int64(outcome.GetSkippedAbsoluteSymlinks())
	sample := outcome.GetSkippedSample()
	// Proto3 scalar/repeated fields have no presence: a zero/empty outcome
	// is indistinguishable from an older daemon and must not assert no skips.
	if count == 0 && len(sample) == 0 {
		return nil, nil
	}
	valid := len(sample) <= 16 && int64(len(sample)) <= count
	if valid {
		for _, entry := range sample {
			if !validSkippedPath(entry) {
				valid = false
				break
			}
		}
	}
	if !valid {
		s.Logger.WarnContext(ctx, "Dropped invalid restore skip sample", "restore_id", id)
		return &count, nil
	}
	return &count, append([]string{}, sample...)
}

func validSkippedPath(entry string) bool {
	if entry == "" || len(entry) > 256 || !utf8.ValidString(entry) || path.IsAbs(entry) || path.Clean(entry) == "." {
		return false
	}
	for _, component := range strings.Split(entry, "/") {
		if component == ".." {
			return false
		}
	}
	for _, r := range entry {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
