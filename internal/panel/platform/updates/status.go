package updates

import (
	"context"
	"fmt"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// SystemStatus is the update state behind the SPEC-0013 system banners
// and the update_available notification (D14, D30; TASK-0123), read
// without a caller: it never fetches.
type SystemStatus struct {
	// OpenRun is the requested or running panel run ("" for none).
	OpenRun string
	// ReleaseKeysMissing: no release key is shipped (SPEC-0012 D48).
	ReleaseKeysMissing bool
	// IndexExpired: the stored index of the channel expired (D48);
	// IndexExpiredSince is when (its expires_at, else the check that found
	// it expired), the occurrence a dismissal is bound to.
	IndexExpired      bool
	IndexExpiredSince time.Time
	// Available is the newest release of a fresh index newer than the
	// installed version ("" for none).
	Available string
}

// Status reads the SystemStatus.
func (s *Service) Status(ctx context.Context) (SystemStatus, error) {
	var out SystemStatus
	out.ReleaseKeysMissing = !s.releaseKeys().Present
	if err := s.Pool.QueryRow(ctx, `SELECT COALESCE((SELECT id FROM updates.runs WHERE target = 'panel' AND state IN ('requested', 'running')
		ORDER BY created_at DESC LIMIT 1), '')`).Scan(&out.OpenRun); err != nil && !db.IsNoRows(err) {
		return SystemStatus{}, fmt.Errorf("updates: open run: %w", err)
	}
	ch, err := s.channel(ctx)
	if err != nil {
		return SystemStatus{}, err
	}
	st, err := s.loadIndex(ctx, s.Pool)
	if err != nil {
		return SystemStatus{}, err
	}
	out.IndexExpired = st.api(s.Clock.Now(), ch).State == openapi.UpdateIndexExpired
	if out.IndexExpired {
		out.IndexExpiredSince = st.ExpiresAt
		if out.IndexExpiredSince.IsZero() && st.CheckedAt != nil {
			out.IndexExpiredSince = *st.CheckedAt
		}
	}
	if rel, _ := s.available(st, ch); rel != nil {
		out.Available = rel.Version
	}
	return out, nil
}
