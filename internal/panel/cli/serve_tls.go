package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/tlsacme"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// ACME renewal cadence (D21): checked twice a day, renewed 30 days before
// expiry.
const acmeRenewEvery = 12 * time.Hour

// doerTransport adapts a safehttp Doer to an http.RoundTripper, so the ACME
// client's requests go through the public safehttp client (T-B12).
type doerTransport struct{ d safehttp.Doer }

func (t doerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return t.d.Do(r) }

// autoTLS is the panel's automatic TLS of `halvo serve` (SPEC-0012 D21):
// with HALVO_TLS_AUTO=true and no certificate files, the self-signed
// certificate plus ACME for the setup domain, the HTTP-01 and redirect
// listener on HALVO_HTTP_LISTEN (default :80) and the renewal loop. It
// returns nil without HALVO_TLS_AUTO; stop ends the listener and the loop.
// The listener holds at most connCap connections (SPEC-0014 D3, review
// M1), with plain-text 503 over the cap; trusted tells the trusted proxies.
// The self-signed certificate is
// valid for localhost and the host of publicURL (HALVO_PUBLIC_URL), which
// nodes verify (node.sh trusts the pinned certificate, halvod checks the
// public host against it). A later public host gets an additional
// self-signed certificate; the one nodes pinned is never replaced for it
// (TASK-0323).
func autoTLS(ctx context.Context, a *app.App, std IO, logger *slog.Logger, publicURL *url.URL, listen string, connCap int, trusted func(netip.Addr) bool) (cfg *tls.Config, stop func(), err error) {
	if !autoTLSOn(std) {
		return nil, func() {}, nil
	}
	public, err := safehttp.NewPublic(safehttp.PublicConfig{MaxRedirects: 3})
	if err != nil {
		return nil, nil, err
	}
	m, err := tlsacme.New(tlsacme.Config{
		CacheDir: envOr(std.Env, envACMEDir, tlsacme.DefaultCacheDir), SelfSignedDir: envOr(std.Env, envTLSDir, tlsacme.DefaultSelfSignedDir),
		DirectoryURL: envOr(std.Env, envACMEDirectory, ""), Email: envOr(std.Env, envACMEEmail, ""),
		HTTPClient: &http.Client{Transport: doerTransport{public.Unary()}, Timeout: 2 * time.Minute},
		Hosts:      selfSignedHosts(publicURL), Now: std.Clock.Now, HTTPSPort: httpsPort(listen), Logger: logger,
	})
	if err != nil {
		return nil, nil, err
	}
	if domain, err := a.Setup.Domain(ctx); err != nil {
		return nil, nil, err
	} else if domain != "" {
		m.SetDomain(domain)
	}
	a.Setup.SetACME(m)
	// TASK-0186: the node commands pin the self-signed certificate while
	// the panel serves it for the public URL's host.
	a.Infra.SetPanelCertificate(m)
	var lc net.ListenConfig
	raw, err := lc.Listen(ctx, "tcp", envOr(std.Env, envHTTPListen, ":80"))
	if err != nil {
		return nil, nil, err
	}
	ln := newLimitListener(raw, max(minCap, connCap), nil, trusted)
	plain := &http.Server{Handler: m.HTTPHandler(nil), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8 << 10}
	go func() {
		if err := plain.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("ACME HTTP listener stopped", "error", err.Error())
		}
	}()
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	go func() {
		t := time.NewTicker(acmeRenewEvery)
		defer t.Stop()
		for {
			if d := m.Domain(); d != "" && m.RenewDue() {
				octx, ocancel := context.WithTimeout(loopCtx, 5*time.Minute)
				if err := m.Obtain(octx, d); err != nil {
					logger.Warn("ACME renewal failed; the current certificate stays", "error", err.Error())
				} else {
					logger.Info("ACME certificate renewed", "not_after", m.NotAfter().UTC().Format(time.RFC3339))
				}
				ocancel()
			}
			select {
			case <-loopCtx.Done():
				return
			case <-t.C:
			}
		}
	}()
	logger.Info("automatic TLS on", "domain", m.Domain(), "self_signed_sha256", m.Fingerprint(), "http_listen", ln.Addr().String())
	return m.TLSConfig(), func() {
		cancel()
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		_ = plain.Shutdown(sctx)
	}, nil
}

// autoTLSOn reports HALVO_TLS_AUTO (SPEC-0012 D21), parsed as
// config.ParseServe parses it.
func autoTLSOn(std IO) bool { return config.TLSAuto(std.Env) }

// selfSignedHosts is the host of the public URL (without a port), the
// extra name of the self-signed certificate; none without a public URL.
func selfSignedHosts(public *url.URL) []string {
	if public == nil || public.Hostname() == "" {
		return nil
	}
	return []string{public.Hostname()}
}

// httpsPort is the port of the TLS listen address ("" when unknown).
func httpsPort(listen string) string {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return ""
	}
	return port
}
