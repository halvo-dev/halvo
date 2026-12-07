package release_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

var advisoriesNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

// fixtureAdvisories is the S-14 fixture list: the three runc escapes of
// November 2025 (SPEC-0012 D54) plus a two-condition entry.
func fixtureAdvisories(issued time.Time) []byte {
	l := release.RuntimeAdvisories{Schema: 1, IssuedAt: issued, ExpiresAt: issued.Add(14 * 24 * time.Hour)}
	runc := []release.VersionRange{{Fixed: "1.2.8"}, {Introduced: "1.3.0-rc.1", Fixed: "1.3.3"}, {Introduced: "1.4.0-rc.1", Fixed: "1.4.0-rc.3"}}
	for _, id := range []string{"CVE-2025-31133", "CVE-2025-52565", "CVE-2025-52881"} {
		l.Advisories = append(l.Advisories, release.RuntimeAdvisory{ID: id, Severity: release.SeverityHigh,
			Conditions: []release.AdvisoryCondition{{Component: release.ComponentRunc, Ranges: runc}}})
	}
	l.Advisories = append(l.Advisories, release.RuntimeAdvisory{ID: "CVE-2026-0001", Severity: release.SeverityCritical,
		Conditions: []release.AdvisoryCondition{
			{Component: release.ComponentKernel, Ranges: []release.VersionRange{{Introduced: "6.1.0", Fixed: "6.1.130"}, {Introduced: "6.6.0", Fixed: "6.6.90"}}},
			{Component: release.ComponentDocker, Ranges: []release.VersionRange{{Fixed: "29.4.3"}}},
		}})
	return releasetest.Marshal(l)
}

func advisoryVerifier(t *testing.T, key *releasetest.Key, now time.Time) *release.Verifier {
	t.Helper()
	v, err := release.NewVerifier([]release.PublicKey{key.PublicKey()}, release.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestVerifyRuntimeAdvisories(t *testing.T) {
	key := releasetest.NewKey(t)
	data := fixtureAdvisories(advisoriesNow.Add(-time.Hour))
	va, err := advisoryVerifier(t, key, advisoriesNow).VerifyRuntimeAdvisories(data, key.Sign(data), time.Time{})
	if err != nil {
		t.Fatalf("VerifyRuntimeAdvisories: %v", err)
	}
	if va.Outdated() || va.KeyID() != key.PublicKey().KeyID() || len(va.List().Advisories) != 4 {
		t.Fatalf("outdated=%v key=%s advisories=%d", va.Outdated(), va.KeyID(), len(va.List().Advisories))
	}
	// Equal issued_at to the last accepted one is accepted (a re-fetch).
	if _, err := advisoryVerifier(t, key, advisoriesNow).VerifyRuntimeAdvisories(data, key.Sign(data), va.IssuedAt()); err != nil {
		t.Fatalf("re-fetch of the accepted list: %v", err)
	}
	// An expired list is still accepted and matched, marked outdated (D54).
	late := advisoryVerifier(t, key, advisoriesNow.Add(15*24*time.Hour))
	old, err := late.VerifyRuntimeAdvisories(data, key.Sign(data), time.Time{})
	if err != nil || !old.Outdated() {
		t.Fatalf("expired list: outdated=%v err=%v", old != nil && old.Outdated(), err)
	}
	if got := old.Match(map[string]string{release.ComponentRunc: "1.2.5"}); len(got) != 3 {
		t.Fatalf("expired list matches %d advisories, want 3", len(got))
	}
}

func TestAttackVerifyRuntimeAdvisories(t *testing.T) {
	key := releasetest.NewKey(t)
	other := releasetest.NewKey(t)
	v := advisoryVerifier(t, key, advisoriesNow)
	data := fixtureAdvisories(advisoriesNow.Add(-time.Hour))
	sigs := key.Sign(data)
	tc := releasetest.TrustedComment(data)

	// Tampered: one advisory removed after signing (hides a vulnerability).
	tampered := bytes.Replace(data, []byte("CVE-2025-52881"), []byte("CVE-2025-00000"), 1)
	// Tampered trusted comment: the global signature no longer verifies.
	badGlobal := key.Entry(data, tc)
	badGlobal.TrustedComment += "x"
	big := append(append([]byte{}, data...), bytes.Repeat([]byte(" "), release.MaxAdvisoriesBytes)...)
	future := fixtureAdvisories(advisoriesNow.Add(25 * time.Hour))
	cases := []struct {
		name       string
		data, sigs []byte
		last       time.Time
		want       error
	}{
		{"tampered list", tampered, sigs, time.Time{}, release.ErrSignatureInvalid},
		{"wrong key", data, other.Sign(data), time.Time{}, release.ErrUnknownKeyID},
		{"legacy Ed signature", data, releasetest.Sigs(key.LegacyEntry(data, tc)), time.Time{}, release.ErrLegacyAlgorithm},
		{"bad global signature", data, releasetest.Sigs(badGlobal), time.Time{}, release.ErrBadGlobalSignature},
		{"no signature", data, []byte(`{"signatures":[]}`), time.Time{}, release.ErrSignatureInvalid},
		{"too large", big, key.Sign(big), time.Time{}, release.ErrTooLarge},
		{"from the future", future, key.Sign(future), time.Time{}, release.ErrAdvisoriesFromFuture},
		{"rollback", data, sigs, advisoriesNow, release.ErrAdvisoriesRollback},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := v.VerifyRuntimeAdvisories(tc.data, tc.sigs, tc.last); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestParseRuntimeAdvisoriesRefuses(t *testing.T) {
	good := `{"schema":1,"issued_at":"2026-11-01T00:00:00Z","expires_at":"2026-11-20T00:00:00Z","advisories":[ADV]}`
	adv := func(s string) string { return strings.Replace(good, "ADV", s, 1) }
	runc := `{"id":"CVE-2025-31133","severity":"high","conditions":[{"component":"runc","ranges":[{"fixed":"1.2.8"}]}]}`
	if _, err := release.ParseRuntimeAdvisories([]byte(adv(runc))); err != nil {
		t.Fatalf("good list: %v", err)
	}
	cases := map[string]string{
		"schema 2":           strings.Replace(adv(runc), `"schema":1`, `"schema":2`, 1),
		"validity > 30 days": strings.Replace(adv(runc), "2026-11-20", "2026-12-20", 1),
		"expires before":     strings.Replace(adv(runc), "2026-11-20", "2026-10-20", 1),
		"no advisories":      strings.Replace(good, "[ADV]", "null", 1),
		"duplicate key":      strings.Replace(adv(runc), `"schema":1`, `"schema":1,"schema":1`, 1),
		"bad id":             adv(strings.Replace(runc, "CVE-2025-31133", "CVE-25-1", 1)),
		"duplicate id":       adv(runc + "," + runc),
		"bad severity":       adv(strings.Replace(runc, "high", "urgent", 1)),
		"no conditions":      adv(`{"id":"CVE-2025-31133","severity":"high","conditions":[]}`),
		"unknown component":  adv(strings.Replace(runc, `"runc"`, `"crun"`, 1)),
		"duplicate component": adv(`{"id":"CVE-2025-31133","severity":"high","conditions":[` +
			`{"component":"runc","ranges":[{"fixed":"1.2.8"}]},{"component":"runc","ranges":[{"fixed":"1.2.8"}]}]}`),
		"no ranges":           adv(strings.Replace(runc, `[{"fixed":"1.2.8"}]`, `[]`, 1)),
		"distro fixed":        adv(strings.Replace(runc, `"1.2.8"`, `"1.2.8-0ubuntu1"`, 1)),
		"no fixed":            adv(strings.Replace(runc, `"fixed":"1.2.8"`, `"introduced":"1.2.0"`, 1)),
		"introduced >= fixed": adv(strings.Replace(runc, `{"fixed":"1.2.8"}`, `{"introduced":"1.2.8","fixed":"1.2.8"}`, 1)),
		"not an object":       `[]`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := release.ParseRuntimeAdvisories([]byte(doc)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestRuntimeVersionCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2.8", "1.2.8", 0},
		{"v1.2.8", "1.2.8", 0},
		{"1.2.7", "1.2.8", -1},
		{"1.10.0", "1.9.9", 1},
		{"29.4", "29.4.0", 0},
		{"29", "29.0.0", 0},
		{"1.4.0-rc.2", "1.4.0-rc.3", -1},
		{"1.4.0-rc.3", "1.4.0-rc.10", -1},
		{"1.4.0-rc.3+dev", "1.4.0-rc.10", -1},
		{"1.4.0-alpha.3-0ubuntu1", "1.4.0-alpha.10", -1},
		{"1.4.0-beta.3+dev", "1.4.0-beta.10", -1},
		{"6.12.0-rc10-local", "6.12.0", -1},
		{"1.4.0-rc3", "1.4.0-rc.3", 0},
		{"1.4.0~rc1", "1.4.0", -1},
		{"1.4.0-beta.9", "1.4.0-rc.1", -1},
		{"1.4.0-alpha", "1.4.0-beta", -1},
		{"1.4.0", "1.4.0-rc.3", 1},
		// Distro suffixes are ignored (D54 residual).
		{"6.8.0-87-generic", "6.8.0", 0},
		{"6.1.0-28-amd64", "6.1.1", -1},
		{"1.3.3-0ubuntu1~24.04.2", "1.3.3", 0},
		{"28.2.2+dfsg1", "28.2.2", 0},
		{"1.7.27-1", "1.7.27", 0},
	}
	for _, tc := range cases {
		a, err := release.ParseRuntimeVersion(tc.a)
		if err != nil {
			t.Fatalf("%s: %v", tc.a, err)
		}
		b, err := release.ParseRuntimeVersion(tc.b)
		if err != nil {
			t.Fatalf("%s: %v", tc.b, err)
		}
		if got := a.Compare(b); got != tc.want {
			t.Errorf("Compare(%s, %s) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	for _, bad := range []string{"", "abc", "v", "-1.2", strings.Repeat("1", 65), "1.4.0-rc.bad", "1.4.0-rc.", "1.4.0-rc.+dev", "1.4.0-beta.4294967296", "1.4.0-alpha.1oops", "1.2.5\u009b", "1.2.5\u202e", "1.2.5\u2066", "1.2.5é", "1.2.5\xff"} {
		if _, err := release.ParseRuntimeVersion(bad); err == nil {
			t.Errorf("ParseRuntimeVersion(%q) accepted", bad)
		}
	}
}

func TestRuntimeAdvisoriesRejectUnicodeFields(t *testing.T) {
	for _, suffix := range []string{"\u009b", "\u202e", "\u2066", "\u00a0", "é", "\ufffd"} {
		for _, field := range []string{"id", "severity", "component", "introduced", "fixed"} {
			t.Run(field+"/"+suffix, func(t *testing.T) {
				a := release.RuntimeAdvisory{ID: "CVE-2025-31133", Severity: "high",
					Conditions: []release.AdvisoryCondition{{Component: "runc", Ranges: []release.VersionRange{{Introduced: "1.2.0", Fixed: "1.2.8"}}}}}
				switch field {
				case "id":
					a.ID += suffix
				case "severity":
					a.Severity += suffix
				case "component":
					a.Conditions[0].Component += suffix
				case "introduced":
					a.Conditions[0].Ranges[0].Introduced = "1.2.0-rc.1" + suffix
				case "fixed":
					a.Conditions[0].Ranges[0].Fixed = "1.2.8-rc.1" + suffix
				}
				doc := releasetest.Marshal(release.RuntimeAdvisories{Schema: 1, IssuedAt: advisoriesNow,
					ExpiresAt: advisoriesNow.Add(time.Hour), Advisories: []release.RuntimeAdvisory{a}})
				if _, err := release.ParseRuntimeAdvisories(doc); err == nil {
					t.Fatal("accepted Unicode advisory field")
				}
			})
		}
	}
}

func TestPrereleaseMetadataRangeBoundaries(t *testing.T) {
	for _, kind := range []string{"alpha", "beta", "rc"} {
		l := release.RuntimeAdvisories{Advisories: []release.RuntimeAdvisory{{ID: "CVE-2026-0001", Severity: "high",
			Conditions: []release.AdvisoryCondition{{Component: "runc", Ranges: []release.VersionRange{{Introduced: "1.4.0-" + kind + ".3", Fixed: "1.4.0-" + kind + ".10"}}}}}}}
		for _, metadata := range []string{"", "+dev", "-0ubuntu1", "~local"} {
			for _, n := range []string{"2", "3", "9", "10"} {
				version := "1.4.0-" + kind + "." + n + metadata
				want := n == "3" || n == "9"
				if got := len(l.Match(map[string]string{"runc": version})) > 0; got != want {
					t.Errorf("%s matches=%v, want %v", version, got, want)
				}
			}
		}
	}
}

func TestRuntimeAdvisoriesMatch(t *testing.T) {
	l, err := release.ParseRuntimeAdvisories(fixtureAdvisories(advisoriesNow))
	if err != nil {
		t.Fatal(err)
	}
	runcIDs := []string{"CVE-2025-31133", "CVE-2025-52565", "CVE-2025-52881"}
	cases := []struct {
		name      string
		installed map[string]string
		want      []string
		fixed     string
	}{
		{"runc 1.2.5", map[string]string{"runc": "1.2.5"}, runcIDs, "1.2.8"},
		{"runc 1.2.8 fixed", map[string]string{"runc": "1.2.8"}, nil, ""},
		{"runc 1.3.0 affected", map[string]string{"runc": "1.3.0"}, runcIDs, "1.3.3"},
		{"runc 1.3.0-rc.1 introduced", map[string]string{"runc": "1.3.0-rc.1"}, runcIDs, "1.3.3"},
		{"runc 1.3.3 fixed", map[string]string{"runc": "1.3.3"}, nil, ""},
		{"runc v1.3.3 distro build", map[string]string{"runc": "1.3.3-0ubuntu1~24.04.2"}, nil, ""},
		{"runc 1.4.0-rc.2", map[string]string{"runc": "1.4.0-rc.2"}, runcIDs, "1.4.0-rc.3"},
		{"runc 1.4.0-rc.3 fixed", map[string]string{"runc": "1.4.0-rc.3"}, nil, ""},
		{"runc 1.4.0 fixed", map[string]string{"runc": "1.4.0"}, nil, ""},
		{"runc unknown", map[string]string{"runc": "unknown"}, nil, ""},
		{"runc missing", map[string]string{}, nil, ""},
		{"kernel and docker affected", map[string]string{"kernel": "6.1.0-28-amd64", "docker": "29.4.2"}, []string{"CVE-2026-0001"}, "6.1.130"},
		{"kernel affected, docker fixed", map[string]string{"kernel": "6.1.0-28-amd64", "docker": "29.4.3"}, nil, ""},
		{"kernel fixed, docker old", map[string]string{"kernel": "6.1.130", "docker": "29.0.0"}, nil, ""},
		{"kernel between ranges", map[string]string{"kernel": "6.4.0", "docker": "29.0.0"}, nil, ""},
		{"kernel second range", map[string]string{"kernel": "6.6.12", "docker": "29.0.0"}, []string{"CVE-2026-0001"}, "6.6.90"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := l.Match(tc.installed)
			var ids []string
			for _, m := range got {
				ids = append(ids, m.ID)
			}
			if strings.Join(ids, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("matched %v, want %v", ids, tc.want)
			}
			if len(got) > 0 && got[0].Matches[0].Fixed != tc.fixed {
				t.Fatalf("fixed = %s, want %s", got[0].Matches[0].Fixed, tc.fixed)
			}
		})
	}
	both := l.Match(map[string]string{"kernel": "6.1.5", "docker": "29.1.0"})
	if len(both) != 1 || len(both[0].Matches) != 2 || both[0].Matches[1] != (release.ComponentMatch{Component: "docker", Installed: "29.1.0", Fixed: "29.4.3"}) {
		t.Fatalf("two-condition match = %+v", both)
	}
}

func FuzzParseRuntimeAdvisories(f *testing.F) {
	f.Add(fixtureAdvisories(advisoriesNow))
	f.Add([]byte(`{"schema":1}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		l, err := release.ParseRuntimeAdvisories(data)
		if err != nil {
			return
		}
		if len(l.Advisories) > release.MaxAdvisories {
			t.Fatal("bound exceeded")
		}
		_ = l.Match(map[string]string{"docker": "29.0.0", "containerd": "1.7.0", "runc": "1.2.0", "kernel": "6.1.0"})
	})
}
