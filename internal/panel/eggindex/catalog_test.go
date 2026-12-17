package eggindex_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// catalogDir is a catalog tree as `task eggcatalog:build` writes it
// (issued 2026-12-01, expires 2026-12-31); the tests sign it with
// throwaway keys at run time, so no key material is checked in.
const catalogDir = "testdata/catalog"

var catalogNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func readCatalog(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(catalogDir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func catalogChecker(t *testing.T, keys ...release.PublicKey) eggindex.Checker {
	t.Helper()
	c, err := eggindex.NewCatalogChecker(keys...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if got := eggindex.ErrorCode(err); got != code {
		t.Fatalf("error %v: code %q, want %q", err, got, code)
	}
}

// eggFile returns the egg file of e in the catalog tree: the path of its
// egg_url below https://eggs.halvo.dev/.
func eggFile(t *testing.T, e eggindex.Entry) []byte {
	t.Helper()
	rel, ok := strings.CutPrefix(e.EggURL, "https://eggs.halvo.dev/")
	if !ok {
		t.Fatalf("%s: egg_url %s is not below https://eggs.halvo.dev/", e.ID, e.EggURL)
	}
	data, err := os.ReadFile(filepath.Join(catalogDir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestCatalogSignedVerifies: a catalog signed with a catalog test key in the
// D1 ".sigs" format verifies through the panel's own path (the catalog
// checker, ParseIndex, the freshness checks) and every egg file matches its
// entry.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestCatalogSignedVerifies(t *testing.T) {
	key := releasetest.NewKey(t)
	data := readCatalog(t)
	idx, err := eggindex.VerifyCatalog(catalogChecker(t, key.PublicKey()), data, key.Sign(data), catalogNow)
	if err != nil {
		t.Fatalf("VerifyCatalog: %v", err)
	}
	if len(idx.Eggs) == 0 {
		t.Fatal("the test catalog lists no egg")
	}
	for _, e := range idx.Eggs {
		if err := eggindex.CheckEgg(e, eggFile(t, e)); err != nil {
			t.Fatalf("%s: %v", e.ID, err)
		}
	}
	// A second signature from another key does not hide a valid one.
	other := releasetest.NewKey(t)
	both := releasetest.Sigs(other.Entry(data, "other"), key.Entry(data, "catalog"))
	if _, err := eggindex.VerifyCatalog(catalogChecker(t, key.PublicKey()), data, both, catalogNow); err != nil {
		t.Fatalf("two signatures: %v", err)
	}
}

// TestCatalogRefusals: a tampered index, a tampered egg file, a stripped or
// foreign signature and an expired index are refused.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestCatalogRefusals(t *testing.T) {
	key := releasetest.NewKey(t)
	check := catalogChecker(t, key.PublicKey())
	data := readCatalog(t)
	sigs := key.Sign(data)

	t.Run("tampered index", func(t *testing.T) {
		bad := bytes.Replace(data, []byte(`"name": "Paper"`), []byte(`"name": "Paqer"`), 1)
		if bytes.Equal(bad, data) {
			t.Fatal("the fixture has no Paper entry to tamper with")
		}
		_, err := eggindex.VerifyCatalog(check, bad, sigs, catalogNow)
		wantCode(t, err, "signature_invalid")
	})
	t.Run("tampered egg file", func(t *testing.T) {
		idx, err := eggindex.VerifyCatalog(check, data, sigs, catalogNow)
		if err != nil {
			t.Fatal(err)
		}
		e := idx.Eggs[0]
		egg := eggFile(t, e)
		bad := bytes.Replace(egg, []byte(`"stop_timeout_seconds":`), []byte(`"stop_timeout_seconds": `), 1)
		if bytes.Equal(bad, egg) {
			t.Fatal("no field to tamper with")
		}
		wantCode(t, eggindex.CheckEgg(e, bad), "egg_sha256_mismatch")
	})
	t.Run("stripped signature", func(t *testing.T) {
		for name, s := range map[string][]byte{
			"missing":        nil,
			"empty list":     []byte(`{"signatures":[]}`),
			"not json":       []byte("untrusted comment: x"),
			"other alg only": []byte(`{"signatures":[{"alg":"ml-dsa-65","key_id":"0000000000000000","signature":"x","trusted_comment":"x","global_signature":"x"}]}`),
		} {
			_, err := eggindex.VerifyCatalog(check, data, s, catalogNow)
			if eggindex.ErrorCode(err) != "signature_invalid" {
				t.Errorf("%s: %v, want signature_invalid", name, err)
			}
		}
	})
	t.Run("legacy signature", func(t *testing.T) {
		_, err := eggindex.VerifyCatalog(check, data, releasetest.Sigs(key.LegacyEntry(data, "legacy")), catalogNow)
		wantCode(t, err, "signature_invalid")
	})
	t.Run("foreign key", func(t *testing.T) {
		other := releasetest.NewKey(t)
		_, err := eggindex.VerifyCatalog(check, data, other.Sign(data), catalogNow)
		wantCode(t, err, "signature_invalid")
	})
	t.Run("no checker", func(t *testing.T) {
		_, err := eggindex.VerifyCatalog(nil, data, sigs, catalogNow)
		wantCode(t, err, "signature_invalid")
	})
	t.Run("expired", func(t *testing.T) {
		_, err := eggindex.VerifyCatalog(check, data, sigs, time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC))
		wantCode(t, err, "index_expired")
	})
	t.Run("from the future", func(t *testing.T) {
		_, err := eggindex.VerifyCatalog(check, data, sigs, time.Date(2026, 11, 29, 23, 0, 0, 0, time.UTC))
		wantCode(t, err, "index_from_future")
	})
	// Review S1: a validly signed index valid for longer than 30 days.
	t.Run("validity over 30 days", func(t *testing.T) {
		for expires, code := range map[string]string{
			"2026-12-31T00:00:00Z": "",
			"2026-12-31T00:00:01Z": "index_validity_too_long",
			"2027-12-01T00:00:00Z": "index_validity_too_long",
		} {
			long := bytes.Replace(data, []byte(`"expires_at": "2026-12-31T00:00:00Z"`), []byte(`"expires_at": "`+expires+`"`), 1)
			if !bytes.Contains(long, []byte(expires)) {
				t.Fatal("the fixture has no expires_at to change")
			}
			_, err := eggindex.VerifyCatalog(check, long, key.Sign(long), catalogNow)
			if got := eggindex.ErrorCode(err); got != code || (code == "" && err != nil) {
				t.Errorf("expires_at %s: %v, want code %q", expires, err, code)
			}
		}
	})
}

// TestDefaultURLNormalization (re-review of TASK-0619, the reviewer's
// repro): spellings the fetcher treats as the default host (IDNA lookup
// mapping, a zero-padded port, a trailing dot, an empty port) count as the
// default URL, and ValidSourceURL refuses every non-canonical authority, so
// no such spelling can be added or fetched as another source.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestDefaultURLNormalization(t *testing.T) {
	eggindex.SetDefaultURLForTest(t, "https://example.invalid/index.json")
	for _, tc := range []struct {
		raw          string
		valid, isDef bool
	}{
		{"https://example.invalid/index.json", true, true},
		{"https://example.invalid:443/index.json", true, true},
		{"https://example.invalid/%69ndex.json", true, true},
		{"https://EXAMPLE.INVALID./%69ndex.json", false, true},
		{"https://Example.invalid/index.json", false, true},
		{"https://example.invalid./index.json", false, true},
		{"https://example.invalid:0443/index.json", false, true},
		{"https://example.invalid:00443/index.json", false, true},
		{"https://example.invalid:/index.json", false, true},
		{"https://example\u3002invalid/index.json", false, true},
		{"https://example\uff0einvalid/index.json", false, true},
		{"https://example.invalid\u3002/index.json", false, true},
		{"https://EXAMPLE\uff0einvalid\uff61:0443/index.json", false, true},
		{"https://user@example.invalid/index.json", false, true},
		{"https://example.invalid:8443/index.json", true, false},
		{"https://example.invalid:08443/index.json", false, false},
		{"https://example.invalid:65536/index.json", false, false},
		{"https://example.invalid:0/index.json", false, false},
		{"https://example.invalid.example/index.json", true, false},
		{"https://ex\u00e4mple.invalid/index.json", false, false},
		{"https://xn--exmple-cua.invalid/index.json", true, false},
		{"https://93.184.215.14/index.json", true, false},
		{"https://[2001:db8::1]/index.json", true, false},
		{"https://[2001:0db8::1]/index.json", false, false},
	} {
		if got := eggindex.ValidSourceURL(tc.raw); got != tc.valid {
			t.Errorf("ValidSourceURL(%q) = %v, want %v", tc.raw, got, tc.valid)
		}
		if got := eggindex.IsDefaultURL(tc.raw); got != tc.isDef {
			t.Errorf("IsDefaultURL(%q) = %v, want %v", tc.raw, got, tc.isDef)
		}
	}
}

// TestCanonicalSourceURL: a stored source URL with a non-canonical
// authority maps to the canonical form the fetcher uses; one that cannot
// be made canonical is refused.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestCanonicalSourceURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com/index.json":            "https://example.com/index.json",
		"https://EXAMPLE.com:0443/index.json":       "https://example.com:443/index.json",
		"https://Example.COM./a/b.json?x=1":         "https://example.com/a/b.json?x=1",
		"https://example.com:/index.json":           "https://example.com/index.json",
		"https://example\u3002com/index.json":       "https://example.com/index.json",
		"https://example.com\u3002/index.json":      "https://example.com/index.json",
		"https://Example.com\uff0e:0443/index.json": "https://example.com:443/index.json",
		"https://example.com.\u3002/index.json":     "",
		"https://ex\u00e4mple.com/index.json":       "https://xn--exmple-cua.com/index.json",
		"https://[2001:0db8::1]:08443/index.json":   "https://[2001:db8::1]:8443/index.json",
		"https://example.com:0/index.json":          "",
		"https://example.com:65536/index.json":      "",
		"https://[fe80::1%25eth0]/index.json":       "",
		"https://user@example.com/index.json":       "",
		"http://example.com/index.json":             "",
		"https://example.com/index.json#fragment":   "",
	} {
		got, ok := eggindex.CanonicalSourceURL(raw)
		if got != want || ok != (want != "") {
			t.Errorf("CanonicalSourceURL(%q) = %q, %v, want %q", raw, got, ok, want)
		}
		if ok && !eggindex.ValidSourceURL(got) {
			t.Errorf("CanonicalSourceURL(%q) = %q is not a valid source URL", raw, got)
		}
	}
}

// TestIsDefaultURL (review B2): the default source is recognized by its
// normalised URL, so spellings of the same URL cannot dodge the catalog
// signature, while other hosts, ports and paths are other sources.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestIsDefaultURL(t *testing.T) {
	for raw, want := range map[string]bool{
		eggindex.DefaultURL:                             true,
		"https://EGGS.halvo.invalid/index.json":         true,
		"https://eggs.halvo.invalid./index.json":        true,
		"https://eggs.halvo.invalid:443/index.json":     true,
		"https://eggs.halvo.invalid\u3002/index.json":   true,
		"HTTPS://eggs.halvo.invalid/index.json":         true,
		"https://eggs.halvo.invalid//index.json":        true,
		"https://eggs.halvo.invalid/./x/../index.json":  true,
		"https://eggs.halvo.invalid/%69ndex.json":       true,
		"https://eggs.halvo.invalid/index.json?v=2":     true,
		"https://eggs.halvo.invalid/index.json#x":       true,
		"https://eggs.halvo.invalid:8443/index.json":    false,
		"https://eggs.halvo.invalid/other.json":         false,
		"https://eggs.halvo.invalid.example/index.json": false,
		"https://example.com/index.json":                false,
		"http://eggs.halvo.invalid/index.json":          false,
		"::not a url":                                   false,
	} {
		if got := eggindex.IsDefaultURL(raw); got != want {
			t.Errorf("IsDefaultURL(%q) = %v, want %v", raw, got, want)
		}
		if got := (eggindex.Source{URL: raw}).Default(); got != want {
			t.Errorf("Source{URL: %q}.Default() = %v, want %v", raw, got, want)
		}
	}
}

// TestCachedDefaultIndexNeedsSignature (final review): the cached index of
// the default source, by its seeded ID or by its URL in any spelling, is
// listed and imported only when it was signed with the catalog keys; an
// unsigned cache an earlier version accepted is not served even before it
// expires. Other sources serve an unsigned cache, and no cache is served
// past its expires_at.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestCachedDefaultIndexNeedsSignature(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	issued, expires := now.Add(-time.Hour), now.Add(time.Hour)
	s := &eggindex.Service{Deps: eggindex.Deps{Clock: clock.NewManual(now), Checker: eggindex.CatalogChecker()}}
	paper := eggindex.Entry{ID: "paper"}
	const other = "https://example.com/index.json"
	for _, tc := range []struct {
		name, id, url string
		signed        bool
		expires       time.Time
		want          bool
	}{
		{"default URL, unsigned", "eis_readded", eggindex.DefaultURL, false, expires, false},
		{"default URL spelled otherwise, unsigned", "eis_readded", "https://EGGS.halvo.invalid\u3002:0443/index.json", false, expires, false},
		{"seeded ID on another URL, unsigned", eggindex.DefaultSourceID, other, false, expires, false},
		{"default URL, signed", "eis_readded", eggindex.DefaultURL, true, expires, true},
		{"seeded ID, signed", eggindex.DefaultSourceID, eggindex.DefaultURL, true, expires, true},
		{"default URL, signed, expired", "eis_readded", eggindex.DefaultURL, true, now, false},
		{"other source, unsigned", "eis_mirror", other, false, expires, true},
		{"other source, unsigned, expired", "eis_mirror", other, false, now, false},
	} {
		src := eggindex.CachedSourceForTest(tc.id, tc.url, tc.signed, issued, tc.expires, paper)
		if got := s.FreshForTest(src); got != tc.want {
			t.Errorf("%s: served = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestCatalogLimits (S-07): the catalog checks keep the eggindex limits:
// the 1 MiB index, the 16 KiB signature document and the egg import limit.
// Task: TASK-0619 NEG-02
// AC: SPEC-0012 AC-10
func TestCatalogLimits(t *testing.T) {
	key := releasetest.NewKey(t)
	check := catalogChecker(t, key.PublicKey())
	big := make([]byte, eggindex.MaxIndexBytes+1)
	_, err := eggindex.VerifyCatalog(check, big, key.Sign(big), catalogNow)
	wantCode(t, err, "too_large")

	data := readCatalog(t)
	sigs := key.Sign(data)
	padded := append(bytes.TrimSuffix(sigs, []byte("}")), []byte(`,"pad":"`+strings.Repeat("a", eggindex.MaxSigsBytes)+`"}`)...)
	_, err = eggindex.VerifyCatalog(check, data, padded, catalogNow)
	wantCode(t, err, "signature_invalid")

	egg := make([]byte, eggindex.MaxEggBytes+1)
	wantCode(t, eggindex.CheckEgg(eggindex.Entry{SHA256: strings.Repeat("0", 64)}, egg), "egg_too_large")
}

// TestCatalogCheckerKeySlots: the production checker uses the catalog key
// slots only. With both slots empty it is not nil (the default source stays
// refused instead of being accepted unsigned) and refuses every signature;
// BuiltinChecker is the same checker; a release key never verifies an egg
// index.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestCatalogCheckerKeySlots(t *testing.T) {
	if release.TestKeyBuild() {
		t.Skip("production key slots only exist without the halvo_testkeys tag")
	}
	data := readCatalog(t)
	key := releasetest.NewKey(t)
	for name, c := range map[string]eggindex.Checker{"CatalogChecker": eggindex.CatalogChecker(), "BuiltinChecker": eggindex.BuiltinChecker()} {
		if c == nil {
			t.Fatalf("%s is nil: the default source would be accepted unsigned", name)
		}
		if release.CatalogKeys == [2]release.PublicKey{} {
			if err := c(data, key.Sign(data)); !errors.Is(err, release.ErrKeysMissing) {
				t.Fatalf("%s with empty catalog slots: err = %v, want ErrKeysMissing", name, err)
			}
		}
		if _, err := eggindex.VerifyCatalog(c, data, key.Sign(data), catalogNow); eggindex.ErrorCode(err) != "signature_invalid" {
			t.Fatalf("%s accepted a non-catalog key: %v", name, err)
		}
	}
	// The release key (slot 1 since TASK-0334) is not a catalog key.
	for _, k := range release.BuiltinKeys {
		for _, c := range release.CatalogKeys {
			if !k.IsZero() && k == c {
				t.Fatalf("release key %s is a catalog key", k.KeyID())
			}
		}
	}
}
