package settings

import (
	"context"
	"errors"
)

// InitializeUpdateChannel stores the installer's initial channel while setup
// is open. An operator's saved value wins, and clearing it after setup
// restores the catalog default on subsequent starts.
func (s *Service) InitializeUpdateChannel(ctx context.Context, channel string) error {
	switch channel {
	case "":
		return nil
	case "stable", "beta":
	default:
		return errors.New("initial update channel must be stable or beta")
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO platform.settings (key, value, updated_at)
		SELECT 'update.channel', to_jsonb($1::text), $2
		WHERE NOT EXISTS (SELECT 1 FROM setup.state WHERE completed_at IS NOT NULL)
		ON CONFLICT (key) DO NOTHING`, channel, s.clock.Now())
	return err
}
