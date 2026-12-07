//go:build halvo_e2e

package helper

import (
	"crypto/x509"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// testOriginsBuild is true in halvo_e2e builds: configFrom accepts
// HALVO_UPDATE_TEST_ORIGINS.
const testOriginsBuild = true

// defaultFetch in halvo_e2e builds reaches exactly the listed test origins
// when HALVO_UPDATE_TEST_ORIGINS is set (the local release server of the
// halvo_systemd and fresh-VM tests, D38(13)); release builds never contain
// this file. https origins verify against the system roots.
func defaultFetch(cfg Config) (Doer, Doer, error) {
	if len(cfg.TestOrigins) == 0 {
		c, err := safehttp.NewRelease(safehttp.PublicConfig{})
		if err != nil {
			return nil, nil, err
		}
		return c.Unary(), c.Stream(), nil
	}
	return testOriginFetch(cfg.TestOrigins, nil)
}

// testOriginFetch returns the clients for origins (http or https, literal
// loopback or private ip:port): index and manifests go through safehttp's
// test-origin client, artifacts (larger than its 1 MiB bound) through its
// test-origin stream client on the same origins, without redirects. roots
// replaces the system roots for https (nil = system roots).
func testOriginFetch(origins []string, roots *x509.CertPool) (Doer, Doer, error) {
	unary, err := safehttp.NewTestOriginClient(origins, safehttp.PolicyClientOptions{RootCAs: roots})
	if err != nil {
		return nil, nil, err
	}
	stream, err := safehttp.NewTestOriginStreamClient(origins, roots)
	if err != nil {
		return nil, nil, err
	}
	return unary, stream, nil
}
