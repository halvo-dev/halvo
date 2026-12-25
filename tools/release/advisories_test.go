package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// SPEC-0012 D54: assemble stamps deploy/advisories/runtime.json like the
// channel index and writes the layout file and the draft copy; the shipped
// list carries the three runc escapes and verifies like halvod verifies it.
func TestAssembleWritesAdvisoryList(t *testing.T) {
	parallelFixtureTest(t)
	src := newFixture(t, fixtureOptions{})
	before := time.Now().Add(-time.Second)
	out := buildFixtureRelease(t, src, "1.2.0", []string{"amd64"}, "", nil)
	layout, err := os.ReadFile(advisoriesPath(out))
	if err != nil {
		t.Fatal(err)
	}
	draft, err := os.ReadFile(filepath.Join(releaseDir(out, "1.2.0"), draftAdvisoriesName))
	if err != nil || string(draft) != string(layout) {
		t.Fatalf("draft copy differs or is missing: %v", err)
	}
	l, err := release.ParseRuntimeAdvisories(layout)
	if err != nil {
		t.Fatal(err)
	}
	if l.IssuedAt.Before(before.Truncate(time.Second)) || l.ExpiresAt.Sub(l.IssuedAt) != 30*24*time.Hour {
		t.Fatalf("issued %s, expires %s", l.IssuedAt, l.ExpiresAt)
	}
	ids := make([]string, 0, len(l.Advisories))
	for _, a := range l.Advisories {
		ids = append(ids, a.ID)
	}
	if strings.Join(ids, ",") != "CVE-2025-31133,CVE-2025-52565,CVE-2025-52881" {
		t.Fatalf("shipped advisories %v", ids)
	}
	if got := l.Match(map[string]string{release.ComponentRunc: "1.2.7"}); len(got) != 3 {
		t.Fatalf("runc 1.2.7 matches %d advisories", len(got))
	}
	// The draft copy is no artifact: the manifest does not list it.
	data, _ := os.ReadFile(filepath.Join(releaseDir(out, "1.2.0"), "manifest.json"))
	if strings.Contains(string(data), draftAdvisoriesName) {
		t.Fatal("the manifest lists the advisory list")
	}
	// The signed list verifies with the client verifier.
	key := releasetest.NewKey(t)
	signLayout(t, out, "1.2.0", key)
	v, err := release.NewVerifier([]release.PublicKey{key.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyAdvisories(v, advisoriesPath(out)); err != nil {
		t.Fatal(err)
	}
}

// A malformed source list fails the build instead of shipping.
func TestAssembleRefusesABadAdvisorySource(t *testing.T) {
	t.Parallel()
	for name, doc := range map[string]string{
		"unknown field": `{"schema":1,"advisories":[],"issued_at":"2026-01-01T00:00:00Z"}`,
		"bad severity":  `{"schema":1,"advisories":[{"id":"CVE-2025-31133","severity":"urgent","conditions":[{"component":"runc","ranges":[{"fixed":"1.2.8"}]}]}]}`,
		"schema 2":      `{"schema":2,"advisories":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			src, out := t.TempDir(), t.TempDir()
			writeFile(t, filepath.Join(src, advisoriesSource), doc)
			if err := os.MkdirAll(releaseDir(out, "1.0.0"), 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := writeAdvisories(src, out, "1.0.0", time.Now(), time.Hour); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

// The publish gate refuses a layout whose advisory list is unsigned,
// tampered with or expired, or whose draft copy differs.
func TestVerifyRefusesTheAdvisoryList(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		mutate func(t *testing.T, c *verifyCase)
		want   string
	}{
		"unsigned": {func(t *testing.T, c *verifyCase) {
			if err := os.Remove(advisoriesPath(c.out) + ".sigs"); err != nil {
				t.Fatal(err)
			}
		}, "runtime.json.sigs"},
		"tampered": {func(t *testing.T, c *verifyCase) {
			p := advisoriesPath(c.out)
			data, _ := os.ReadFile(p) //nolint:gosec // test file
			writeFile(t, p, strings.Replace(string(data), `"fixed": "1.2.8"`, `"fixed": "1.0.0"`, 1))
		}, "advisory list"},
		"expired": {func(t *testing.T, c *verifyCase) {
			p := advisoriesPath(c.out)
			old := expiredList(t)
			writeFile(t, p, string(old))
			if err := os.WriteFile(p+".sigs", c.key.Sign(old), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "advisory list: expired"},
		"different draft copy": {func(t *testing.T, c *verifyCase) {
			writeFile(t, filepath.Join(releaseDir(c.out, "2.0.0"), draftAdvisoriesName), "{}")
		}, "differs from the verified"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newVerifyCase(t, "2.0.0")
			tc.mutate(t, c)
			mustContain(t, verifyRelease(t.Context(), c.opts), tc.want)
		})
	}
}

// release:sign refuses a draft without the advisory list or with an
// expired one, before anything is signed.
func TestSignRefusesTheDraftAdvisoryList(t *testing.T) {
	parallelFixtureTest(t)
	key := newFixtureKey(t)
	c := newSignCase(t, "1.4.0", fixtureOptions{KeyIDs: []string{key.KeyIDString()}}, key)
	p := filepath.Join(c.draft, draftAdvisoriesName)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	mustContain(t, sign(t.Context(), c.opts), draftAdvisoriesName)
	assertNothingSigned(t, c)
	writeFile(t, p, string(expiredList(t)))
	mustContain(t, sign(t.Context(), c.opts), "draft advisory list expired")
	assertNothingSigned(t, c)
}

// expiredList is a valid advisory list that expired an hour ago.
func expiredList(t *testing.T) []byte {
	t.Helper()
	issued := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	return releasetest.Marshal(release.RuntimeAdvisories{Schema: 1, IssuedAt: issued, ExpiresAt: issued.Add(time.Hour), Advisories: []release.RuntimeAdvisory{}})
}
