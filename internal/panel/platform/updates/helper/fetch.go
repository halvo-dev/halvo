//go:build !halvo_e2e

package helper

import (
	"errors"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// testOriginsBuild is false in release builds: configFrom refuses
// HALVO_UPDATE_TEST_ORIGINS.
const testOriginsBuild = false

// defaultFetch is the release client of release builds: safehttp's public
// client (D15, D38(11)); HALVO_UPDATE_TEST_ORIGINS is refused.
func defaultFetch(cfg Config) (Doer, Doer, error) {
	if len(cfg.TestOrigins) > 0 {
		return nil, nil, errors.New("helper: " + KeyTestOrigins + " exists only in test builds")
	}
	c, err := safehttp.NewRelease(safehttp.PublicConfig{})
	if err != nil {
		return nil, nil, err
	}
	return c.Unary(), c.Stream(), nil
}
