package release_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

func validManifestJSON() string {
	return string(releasetest.Marshal(releasetest.Manifest("1.2.0", release.ChannelStable, []byte("x"))))
}

func TestParseManifestStrictJSON(t *testing.T) {
	good := validManifestJSON()
	if _, err := release.ParseManifest([]byte(good)); err != nil {
		t.Fatalf("valid manifest: %v", err)
	}
	body := strings.TrimPrefix(good, "{")
	deep := `{"schema":1,"x":` + strings.Repeat("[", 10) + strings.Repeat("]", 10) + "," + body
	cases := map[string]string{
		"duplicate key":        `{"version":"9.9.9",` + body,
		"case-folded override": `{"VERSION":"9.9.9",` + body,
		"Kelvin-sign key":      `{"Kind":"deb",` + body,
		"trailing data":        good + `{}`,
		"top-level array":      `[` + good + `]`,
		"too deep":             deep,
		"invalid UTF-8":        strings.Replace(good, "Fixes.", "Fixes.\xff", 1),
		"schema 2":             strings.Replace(good, `"schema":1`, `"schema":2`, 1),
		"schema float":         strings.Replace(good, `"schema":1`, `"schema":1.0`, 1),
		"empty":                ``,
	}
	for name, in := range cases {
		if _, err := release.ParseManifest([]byte(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := release.ParseManifest([]byte(strings.Replace(good, `"schema":1`, `"schema":2`, 1))); !errors.Is(err, release.ErrUnsupportedSchema) {
		t.Errorf("schema 2: err = %v", err)
	}
	// Unknown lowercase fields are ignored (forward compatibility).
	if _, err := release.ParseManifest([]byte(`{"notes_url":"x",` + body)); err != nil {
		t.Errorf("unknown field: %v", err)
	}
}

func TestParseManifestFields(t *testing.T) {
	base := releasetest.Manifest("1.2.0", release.ChannelStable, []byte("x"))
	mut := func(f func(*release.Manifest)) []byte {
		m := base
		m.Artifacts = append([]release.Artifact(nil), base.Artifacts...)
		f(&m)
		return releasetest.Marshal(m)
	}
	art := func(f func(*release.Artifact)) []byte {
		return mut(func(m *release.Manifest) { f(&m.Artifacts[0]) })
	}
	cases := map[string][]byte{
		"version not SemVer":           mut(func(m *release.Manifest) { m.Version = "1.2" }),
		"version build metadata":       mut(func(m *release.Manifest) { m.Version = "1.2.0+build" }),
		"channel nightly":              mut(func(m *release.Manifest) { m.Channel = "nightly" }),
		"no released_at":               mut(func(m *release.Manifest) { m.ReleasedAt = time.Time{} }),
		"min_upgrade_from newer":       mut(func(m *release.Manifest) { m.MinUpgradeFrom = "1.3.0" }),
		"min_upgrade_from invalid":     mut(func(m *release.Manifest) { m.MinUpgradeFrom = "x" }),
		"contract version":             mut(func(m *release.Manifest) { m.ContractVersion = "1.9" }),
		"changelog control char":       mut(func(m *release.Manifest) { m.Changelog = "a\x1bb" }),
		"no artifacts":                 mut(func(m *release.Manifest) { m.Artifacts = nil }),
		"too many artifacts":           mut(func(m *release.Manifest) { m.Artifacts = make([]release.Artifact, release.MaxArtifacts+1) }),
		"duplicate artifact name":      mut(func(m *release.Manifest) { a := m.Artifacts[0]; a.URL = "other"; m.Artifacts = append(m.Artifacts, a) }),
		"duplicate artifact url":       mut(func(m *release.Manifest) { a := m.Artifacts[0]; a.Name = "other"; m.Artifacts = append(m.Artifacts, a) }),
		"name with slash":              art(func(a *release.Artifact) { a.Name = "a/b" }),
		"name with dot-dot":            art(func(a *release.Artifact) { a.Name = "a..b" }),
		"kind":                         art(func(a *release.Artifact) { a.Kind = "rpm" }),
		"arch upper case":              art(func(a *release.Artifact) { a.Arch = "AMD64" }),
		"distro space":                 art(func(a *release.Artifact) { a.Distro = "no ble" }),
		"absolute url":                 art(func(a *release.Artifact) { a.URL = "https://evil.example/x.deb" }),
		"leading slash":                art(func(a *release.Artifact) { a.URL = "/x.deb" }),
		"dot-dot segment":              art(func(a *release.Artifact) { a.URL = "v1/../../x.deb" }),
		"protocol-relative":            art(func(a *release.Artifact) { a.URL = "//evil.example/x.deb" }),
		"query":                        art(func(a *release.Artifact) { a.URL = "x.deb?y" }),
		"percent-encoding":             art(func(a *release.Artifact) { a.URL = "%2e%2e/x.deb" }),
		"backslash":                    art(func(a *release.Artifact) { a.URL = `..\x.deb` }),
		"zero size":                    art(func(a *release.Artifact) { a.Size = 0 }),
		"negative size":                art(func(a *release.Artifact) { a.Size = -1 }),
		"sha256 upper case":            art(func(a *release.Artifact) { a.SHA256 = strings.ToUpper(a.SHA256) }),
		"sha256 short":                 art(func(a *release.Artifact) { a.SHA256 = a.SHA256[:63] }),
		"product":                      mut(func(m *release.Manifest) { m.Product = "Halvo" }),
		"pre-release leading zero":     mut(func(m *release.Manifest) { m.Version = "1.2.0-rc.01" }),
		"version leading zero":         mut(func(m *release.Manifest) { m.Version = "01.2.0" }),
		"version with spaces":          mut(func(m *release.Manifest) { m.Version = " 1.2.0" }),
		"version with empty pre-ident": mut(func(m *release.Manifest) { m.Version = "1.2.0-" }),
	}
	for name, in := range cases {
		if _, err := release.ParseManifest(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	m, err := release.ParseManifest(mut(func(m *release.Manifest) { m.Version = "1.2.0-rc.1"; m.MinUpgradeFrom = "1.0.0" }))
	if err != nil {
		t.Fatalf("pre-release manifest: %v", err)
	}
	for _, c := range []struct {
		installed string
		ok        bool
	}{{"0.9.9", false}, {"1.0.0", true}, {"1.1.0", true}} {
		got, err := m.AllowsUpgradeFrom(c.installed)
		if err != nil || got != c.ok {
			t.Errorf("AllowsUpgradeFrom(%s) = %v, %v", c.installed, got, err)
		}
	}
}

func TestParseChannelIndex(t *testing.T) {
	ms := map[string][]byte{"1.2.0": []byte("a"), "1.1.0": []byte("b")}
	base := releasetest.Index(release.ChannelStable, "1.2.0", issued, 7*24*time.Hour, ms)
	if _, err := release.ParseChannelIndex(releasetest.Marshal(base)); err != nil {
		t.Fatalf("valid index: %v", err)
	}
	mut := func(f func(*release.ChannelIndex)) []byte {
		idx := base
		idx.Releases = append([]release.IndexRelease(nil), base.Releases...)
		f(&idx)
		return releasetest.Marshal(idx)
	}
	cases := map[string][]byte{
		"schema 0":          mut(func(i *release.ChannelIndex) { i.Schema = 0 }),
		"channel":           mut(func(i *release.ChannelIndex) { i.Channel = "edge" }),
		"latest unlisted":   mut(func(i *release.ChannelIndex) { i.Latest = "1.3.0" }),
		"no releases":       mut(func(i *release.ChannelIndex) { i.Releases = nil }),
		"duplicate version": mut(func(i *release.ChannelIndex) { i.Releases = append(i.Releases, i.Releases[0]) }),
		"same value with v": mut(func(i *release.ChannelIndex) {
			r := i.Releases[0]
			r.Version = "v" + r.Version
			i.Releases = append(i.Releases, r)
		}),
		"bad digest":         mut(func(i *release.ChannelIndex) { i.Releases[0].ManifestSHA256 = "00" }),
		"bad version":        mut(func(i *release.ChannelIndex) { i.Releases[0].Version = "one" }),
		"expires before":     mut(func(i *release.ChannelIndex) { i.ExpiresAt = i.IssuedAt }),
		"no issued_at":       mut(func(i *release.ChannelIndex) { i.IssuedAt = time.Time{} }),
		"validity 31 days":   mut(func(i *release.ChannelIndex) { i.ExpiresAt = i.IssuedAt.Add(31 * 24 * time.Hour) }),
		"too many releases":  mut(func(i *release.ChannelIndex) { i.Releases = make([]release.IndexRelease, release.MaxIndexReleases+1) }),
		"oversized document": append(releasetest.Marshal(base), make([]byte, release.MaxIndexBytes)...),
	}
	for name, in := range cases {
		if _, err := release.ParseChannelIndex(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestVersionOrder(t *testing.T) {
	// SemVer 2.0.0 §11 example order.
	order := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.1.0", "2.0.0", "10.0.0"}
	for i, as := range order {
		for j, bs := range order {
			a, err := release.ParseVersion(as)
			if err != nil {
				t.Fatalf("ParseVersion(%s): %v", as, err)
			}
			b, _ := release.ParseVersion(bs)
			want := 0
			switch {
			case i < j:
				want = -1
			case i > j:
				want = 1
			}
			if got := a.Compare(b); got != want {
				t.Errorf("Compare(%s, %s) = %d, want %d", as, bs, got, want)
			}
		}
	}
	v, err := release.ParseVersion("v1.2.3-rc.1")
	if err != nil || v.String() != "1.2.3-rc.1" {
		t.Fatalf("ParseVersion(v1.2.3-rc.1) = %v, %v", v, err)
	}
	for _, bad := range []string{"", "v", "vv1.0.0", "1.0", "1.0.0.0", "1.0.0+x", "1.0.0-a..b", "1.0.0-a_b", "-1.0.0", "1.0.0 ", "18446744073709551616.0.0", strings.Repeat("1", 70) + ".0.0"} {
		if _, err := release.ParseVersion(bad); !errors.Is(err, release.ErrMalformed) {
			t.Errorf("ParseVersion(%q) err = %v", bad, err)
		}
	}
}
