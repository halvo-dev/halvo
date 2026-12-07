package safehttp

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// ReleaseMaxRedirects is the number of redirects a release client follows
// (ADR-0041): get.halvo.dev answers with a redirect to github.com, which
// redirects to its asset host.
const ReleaseMaxRedirects = 3

// releaseRedirectHosts are the only hosts a release download may be
// redirected to (ADR-0041): GitHub's release download and asset hosts, on
// port 443. They are untrusted transport; the minisign signatures stay the
// trust root (SPEC-0012 D3, D4). The list is fixed: no configuration or
// environment variable changes it.
var releaseRedirectHosts = []string{"github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com"}

// ReleaseRedirectHosts returns a copy of the redirect allow-list of release
// clients.
func ReleaseRedirectHosts() []string { return slices.Clone(releaseRedirectHosts) }

// NewRelease returns the client of the release downloads (panel index
// check, root update helper, halvod self-update; ADR-0041): the public
// client of NewPublic (every hop is dialed again through the "public unicast
// only" policy) that follows at most ReleaseMaxRedirects redirects, each a
// GET or HEAD to https on port 443 of a host in ReleaseRedirectHosts, without
// user info. cfg.MaxRedirects must be zero; the redirect policy cannot be
// widened.
func NewRelease(cfg PublicConfig) (*Client, error) {
	if cfg.MaxRedirects != 0 {
		return nil, fmt.Errorf("safehttp: a release client follows exactly %d redirects", ReleaseMaxRedirects)
	}
	cfg.MaxRedirects = ReleaseMaxRedirects
	c, err := NewPublic(cfg)
	if err != nil {
		return nil, err
	}
	public := c.unary.CheckRedirect
	check := func(req *http.Request, via []*http.Request) error {
		if err := public(req, via); err != nil {
			return err
		}
		if err := CheckReleaseRedirect(req); err != nil {
			return err
		}
		req.Header.Del("Referer")
		return nil
	}
	c.unary.CheckRedirect = check
	c.stream.CheckRedirect = check
	return c, nil
}

// CheckReleaseRedirect reports whether req, the next hop of a redirect, is
// an allowed release redirect target (see NewRelease).
func CheckReleaseRedirect(req *http.Request) error {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return fmt.Errorf("%w: redirect would resend a %s request", ErrRedirect, req.Method)
	}
	if !ReleaseRedirectAllowed(req.URL) {
		return fmt.Errorf("%w: %s is not a release host", ErrRedirect, redirectTarget(req.URL))
	}
	return nil
}

// ReleaseRedirectAllowed reports whether u is https, without user info, on
// port 443 of a host in ReleaseRedirectHosts.
func ReleaseRedirectAllowed(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	return slices.Contains(releaseRedirectHosts, strings.ToLower(u.Hostname()))
}

// redirectTarget names the refused target without path or query.
func redirectTarget(u *url.URL) string {
	if u == nil {
		return "an empty URL"
	}
	return fmt.Sprintf("%q", u.Scheme+"://"+u.Host)
}
