//go:build halvo_e2e

package app

import (
	"fmt"
	"strings"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// releaseFetch in halvo_e2e builds reaches exactly the listed test origins
// when HALVO_UPDATE_TEST_ORIGINS is set (the local release host and egg
// index of the fresh-VM test, SPEC-0012 D25, D38(13)); release builds never
// contain this file. Without the variable it returns public unchanged.
// Panel origins are https only: update.base_url and every egg_url are https
// (D38(13)), and certificates verify against o.RootCAs (nil = system roots).
func releaseFetch(public safehttp.Doer, o safehttp.PolicyClientOptions, env func(string) string) (fetchDoer, error) {
	var raw string
	if env != nil {
		raw = env(TestOriginsEnv)
	}
	if raw == "" {
		return public, nil
	}
	origins := strings.Split(raw, ",")
	for _, origin := range origins {
		if !strings.HasPrefix(origin, "https://") {
			return nil, fmt.Errorf("%w: %q: panel test origins are https only", safehttp.ErrInvalidTestOrigin, origin)
		}
	}
	return safehttp.NewTestOriginClient(origins, o)
}
