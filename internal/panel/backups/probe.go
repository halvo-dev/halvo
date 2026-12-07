package backups

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/url"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// CredentialProbe makes a bounded, CA-verified login through the single guarded
// HTTP implementation. Dev is used only by explicitly configured test panels.
func CredentialProbe(dev bool) func(context.Context, Target, string, secret.Secret) (bool, error) {
	return func(ctx context.Context, t Target, id string, password secret.Secret) (bool, error) {
		if t.View.GatewayUrl == nil || !ids.Valid(ids.BackupRepository, id) {
			return false, unavailable()
		}
		u, err := url.Parse(*t.View.GatewayUrl)
		if err != nil {
			return false, unavailable()
		}
		var roots *x509.CertPool
		if t.CA != "" {
			roots = x509.NewCertPool()
			if !roots.AppendCertsFromPEM([]byte(t.CA)) {
				return false, unavailable()
			}
		}
		client, err := safehttp.New(safehttp.Config{Authority: u.Scheme + "://" + u.Host, Dev: dev, RootCAs: roots})
		if err != nil {
			return false, unavailable()
		}
		defer client.CloseIdleConnections()
		probe, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		u = u.JoinPath(id, "config")
		req, err := http.NewRequestWithContext(probe, http.MethodGet, u.String(), nil)
		if err != nil {
			return false, unavailable()
		}
		req.SetBasicAuth(id, password.Reveal())
		res, err := client.Unary().Do(req)
		if err != nil {
			return false, unavailable()
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			return false, nil
		}
		return res.StatusCode == http.StatusOK, nil
	}
}
