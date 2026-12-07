//go:build !halvo_e2e

package app

import (
	"errors"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// releaseFetch is the release index and egg index client of release
// builds: the given safehttp public client, unchanged (D15, D38(13)); the
// test-origin override does not exist here and its variable is refused.
func releaseFetch(public safehttp.Doer, _ safehttp.PolicyClientOptions, env func(string) string) (fetchDoer, error) {
	if env != nil && env(TestOriginsEnv) != "" {
		return nil, errors.New("app: " + TestOriginsEnv + " exists only in test builds")
	}
	return public, nil
}
