package eggindex

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/idna"

	"github.com/halvo/halvo/internal/shared/release"
)

// The signed egg catalog (SPEC-0012 D24 as amended on 2026-12-16,
// TASK-0619): Halvo's default source at eggs.halvo.dev is an index signed
// with the catalog key, a trust root separate from the release keys. The
// pipeline in tools/eggcatalog builds and verifies it with the functions
// below, so a catalog passes the same checks the panel applies.

// defaultURL is DefaultURL; tests of the default-source rules point it at
// their local server (SetDefaultURLForTest).
var defaultURL = DefaultURL

// IsDefaultURL reports whether raw names Halvo's index as the fetcher
// reaches it: the same https host after the IDNA lookup mapping the HTTP
// client applies (canonicalHost; case, full-width dots and a trailing dot
// do not count), the same port as a number (443 when absent) and the same
// cleaned path; query and fragment do not count, a static host serves the
// same file. Every source with such a URL needs a catalog signature,
// whatever its ID (TASK-0619 review B2: a deleted and re-added default
// source gets a new ID).
func IsDefaultURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	d, err := url.Parse(defaultURL)
	if err != nil {
		return false
	}
	uh, up, ok := authority(u)
	dh, dp, dok := authority(d)
	return ok && dok && strings.EqualFold(u.Scheme, d.Scheme) && uh == dh && up == dp && cleanPath(u.Path) == cleanPath(d.Path)
}

// authority returns the host of u in its canonical form without a
// trailing dot and its port as a number, 443 when absent, as the HTTP
// client and safehttp's dialer use them.
func authority(u *url.URL) (string, uint64, bool) {
	host, ok := dnsHost(u.Hostname())
	if !ok {
		return "", 0, false
	}
	if u.Port() == "" {
		return host, 443, true // "host:" also dials 443
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return host, port, err == nil && port != 0
}

// canonicalHost maps a host as the HTTP client does before it resolves
// it: an IP literal in its canonical form, a name through the IDNA lookup
// profile (lowercase ASCII, punycode for non-ASCII labels, full-width
// dots as dots).
func canonicalHost(host string) (string, bool) {
	if host == "" {
		return "", false
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return a.String(), a.Zone() == ""
	}
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil || ascii == "" {
		return "", false
	}
	return strings.ToLower(ascii), true
}

// dnsHost is canonicalHost without one trailing dot. The dot is dropped
// after the IDNA mapping, which turns a terminal full stop such as U+3002
// into "." (TASK-0619 review).
func dnsHost(host string) (string, bool) {
	c, ok := canonicalHost(host)
	if !ok {
		return "", false
	}
	c = strings.TrimSuffix(c, ".")
	return c, c != ""
}

// CanonicalSourceURL returns raw with its authority in the canonical form
// ValidSourceURL requires: the host through canonicalHost without a
// trailing dot, the port as a decimal number without leading zeros. The
// panel refuses non-canonical URLs when a source is added; a source stored
// before that rule is fetched and classified in this form, so it keeps
// working. ok is false when raw cannot be made a valid source URL.
func CanonicalSourceURL(raw string) (string, bool) {
	if ValidSourceURL(raw) {
		return raw, true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return "", false
	}
	host, ok := dnsHost(u.Hostname())
	if !ok {
		return "", false
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return "", false
		}
		host += ":" + strconv.FormatUint(n, 10)
	}
	u.Host = host
	out := u.String()
	if !ValidSourceURL(out) {
		return "", false
	}
	return out, true
}

// canonicalAuthority reports whether u's host and port are already in the
// form the fetcher uses (review of TASK-0619): canonicalHost leaves the
// host unchanged, no trailing dot, and a port, if present, is a decimal
// number from 1 to 65535 without leading zeros. Equivalent spellings of
// one host therefore cannot be added as different sources.
func canonicalAuthority(u *url.URL) bool {
	host := u.Hostname()
	if c, ok := canonicalHost(host); !ok || c != host || strings.HasSuffix(host, ".") {
		return false
	}
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 || p[0] == '0' {
			return false
		}
	}
	return true
}

func cleanPath(p string) string { return path.Clean("/" + p) }

// checkValidity applies the freshness rules every accepted index meets
// (SPEC-0012 D2 as for the release index): expires_at after now, a
// validity expires_at − issued_at of at most release.MaxIndexValidity
// (TASK-0619 review S1) and an issued_at at most MaxFutureSkew after now.
func checkValidity(idx *Index, now time.Time) error {
	if !now.Before(idx.ExpiresAt) {
		return failed(StateExpired, "index_expired")
	}
	if idx.ExpiresAt.Sub(idx.IssuedAt) > release.MaxIndexValidity {
		return failed(StateInvalid, "index_validity_too_long")
	}
	if idx.IssuedAt.After(now.Add(MaxFutureSkew)) {
		return failed(StateInvalid, "index_from_future")
	}
	return nil
}

// CatalogChecker returns the production checker: a signature from one of
// the catalog key slots (release.NewCatalogVerifier), never from a release
// key. It never returns nil: while both slots are empty every check fails
// with release.ErrKeysMissing, so the default source is refused rather
// than accepted unsigned.
func CatalogChecker() Checker {
	v, err := release.NewCatalogVerifier()
	if err != nil {
		return func([]byte, []byte) error { return err }
	}
	return verifierChecker(v)
}

// NewCatalogChecker returns a checker for the given catalog public keys:
// the tools that verify a catalog with an explicit key file and tests with
// throwaway keys. The panel uses CatalogChecker only.
func NewCatalogChecker(keys ...release.PublicKey) (Checker, error) {
	v, err := release.NewVerifier(keys)
	if err != nil {
		return nil, err
	}
	return verifierChecker(v), nil
}

func verifierChecker(v *release.Verifier) Checker {
	return func(data, sigs []byte) error {
		_, err := v.VerifySigned(data, sigs, MaxIndexBytes)
		return err
	}
}

// VerifyCatalog checks an index and its ".sigs" document as the panel
// accepts its default source (fetchIndex): the signature over the exact
// bytes through check before anything is parsed (a nil check refuses),
// then ParseIndex and checkValidity (expires_at after now, at most
// release.MaxIndexValidity long, issued_at at most MaxFutureSkew after
// now). The rollback check against the last accepted
// index is the caller's. ErrorCode maps a returned error to the source
// error code the panel would store.
func VerifyCatalog(check Checker, data, sigs []byte, now time.Time) (*Index, error) {
	if len(data) > MaxIndexBytes {
		return nil, failed(StateInvalid, "too_large")
	}
	if len(sigs) > MaxSigsBytes {
		return nil, failed(StateInvalid, "signature_invalid")
	}
	if check == nil || check(data, sigs) != nil {
		return nil, failed(StateInvalid, "signature_invalid")
	}
	idx, err := ParseIndex(data)
	if err != nil {
		return nil, err
	}
	if err := checkValidity(idx, now); err != nil {
		return nil, err
	}
	return idx, nil
}

// CheckEgg checks a fetched egg file against its index entry as Import
// does before the SPEC-0002 preview: at most MaxEggBytes and exactly the
// entry's SHA-256.
func CheckEgg(e Entry, data []byte) error {
	if len(data) > MaxEggBytes {
		return failed(StateInvalid, "egg_too_large")
	}
	sum := sha256.Sum256(data)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(e.SHA256)) != 1 {
		return failed(StateInvalid, "egg_sha256_mismatch")
	}
	return nil
}

// ErrorCode returns the error code of an error from ParseIndex,
// VerifyCatalog or CheckEgg, and "" for any other error.
func ErrorCode(err error) string {
	if fe, ok := errors.AsType[*fetchErr](err); ok {
		return fe.code
	}
	return ""
}
