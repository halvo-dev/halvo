package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/advisory"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// runcAdvisories is the S-14 fixture: the three runc escapes of November
// 2025 (SPEC-0012 D54).
func runcAdvisories(issued time.Time) []byte {
	l := release.RuntimeAdvisories{Schema: 1, IssuedAt: issued, ExpiresAt: issued.Add(14 * 24 * time.Hour)}
	for _, id := range []string{"CVE-2025-31133", "CVE-2025-52565", "CVE-2025-52881"} {
		l.Advisories = append(l.Advisories, release.RuntimeAdvisory{ID: id, Severity: release.SeverityHigh,
			Conditions: []release.AdvisoryCondition{{Component: release.ComponentRunc, Ranges: []release.VersionRange{
				{Fixed: "1.2.8"}, {Introduced: "1.3.0-rc.1", Fixed: "1.3.3"}, {Introduced: "1.4.0-rc.1", Fixed: "1.4.0-rc.3"}}}}})
	}
	return releasetest.Marshal(l)
}

func doctorAdvisoryCheck(t *testing.T, stateDir string) doctor.Check {
	t.Helper()
	c, err := config.Parse([]string{"doctor", "--json", "--state-dir", stateDir})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	Doctor(t.Context(), c, &out)
	var parsed struct {
		Checks []doctor.Check `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	for _, ch := range parsed.Checks {
		if ch.ID == advisory.CheckID {
			return ch
		}
	}
	t.Fatalf("no %s check: %s", advisory.CheckID, out.String())
	return doctor.Check{}
}

// SPEC-0012 D54, S-14 (T-C01): halvod doctor matches the node's runc (from
// Docker's /version components) against the cached signed list and warns,
// never fails; without a verified list or release keys it warns that it
// cannot check. It writes nothing and fetches nothing.
func TestDoctorRuntimeAdvisoryWarning(t *testing.T) {
	savedRT, savedV := openDoctorRuntime, advisoryVerifier
	t.Cleanup(func() { openDoctorRuntime, advisoryVerifier = savedRT, savedV })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return &fakeDoctorRuntime{}, nil }
	key := releasetest.NewKey(t)

	// This build has no release key: the check says so.
	advisoryVerifier = func() (*release.Verifier, error) { return nil, release.ErrKeysMissing }
	if ch := doctorAdvisoryCheck(t, t.TempDir()); ch.Status != doctor.Warning || !strings.Contains(ch.Detail, "release keys missing") {
		t.Fatalf("keys missing: %+v", ch)
	}
	advisoryVerifier = func() (*release.Verifier, error) { return release.NewVerifier([]release.PublicKey{key.PublicKey()}) }

	// No cached list yet.
	empty := t.TempDir()
	if ch := doctorAdvisoryCheck(t, empty); ch.Status != doctor.Warning || !strings.Contains(ch.Detail, "no verified advisory list yet") {
		t.Fatalf("missing: %+v", ch)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatalf("doctor wrote %d files", len(entries))
	}

	// The cached signed list: runc 1.2.5 matches all three advisories.
	dir := t.TempDir()
	data := runcAdvisories(time.Now().Add(-time.Hour))
	if err := os.WriteFile(filepath.Join(dir, advisory.ListFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, advisory.SigsFile), key.Sign(data), 0o600); err != nil {
		t.Fatal(err)
	}
	ch := doctorAdvisoryCheck(t, dir)
	if ch.Status != doctor.Warning {
		t.Fatalf("match: %+v", ch)
	}
	for _, want := range []string{"CVE-2025-31133 high: runc 1.2.5 (fixed in 1.2.8)", "CVE-2025-52565", "CVE-2025-52881"} {
		if !strings.Contains(ch.Detail, want) {
			t.Fatalf("detail %q lacks %q", ch.Detail, want)
		}
	}
	if !strings.Contains(ch.Fix, "update runc to 1.2.8 or newer") {
		t.Fatalf("fix = %q", ch.Fix)
	}

	// A list signed by another key is not trusted.
	other := releasetest.NewKey(t)
	if err := os.WriteFile(filepath.Join(dir, advisory.SigsFile), other.Sign(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if ch := doctorAdvisoryCheck(t, dir); strings.Contains(ch.Detail, "CVE-") || ch.Status != doctor.Warning {
		t.Fatalf("foreign signature: %+v", ch)
	}
}

// The advisory list lives below the daemon's own --release-url.
func TestAdvisoriesURL(t *testing.T) {
	for _, base := range []string{"https://releases.example.org", "https://releases.example.org/"} {
		if got := advisoriesURL(base); got != "https://releases.example.org/advisories/runtime.json" {
			t.Fatalf("advisoriesURL(%q) = %q", base, got)
		}
	}
}
