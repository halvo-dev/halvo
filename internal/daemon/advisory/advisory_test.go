package advisory_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/advisory"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

var now = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

var runcIDs = []string{"CVE-2025-31133", "CVE-2025-52565", "CVE-2025-52881"}

// fixture is the S-14 fixture list: the runc escapes of November 2025.
func fixture(issued time.Time) []byte {
	l := release.RuntimeAdvisories{Schema: 1, IssuedAt: issued, ExpiresAt: issued.Add(14 * 24 * time.Hour)}
	for _, id := range runcIDs {
		l.Advisories = append(l.Advisories, release.RuntimeAdvisory{ID: id, Severity: release.SeverityHigh,
			Conditions: []release.AdvisoryCondition{{Component: release.ComponentRunc, Ranges: []release.VersionRange{
				{Fixed: "1.2.8"}, {Introduced: "1.3.0-rc.1", Fixed: "1.3.3"}, {Introduced: "1.4.0-rc.1", Fixed: "1.4.0-rc.3"}}}}})
	}
	return releasetest.Marshal(l)
}

func verifier(t *testing.T, key *releasetest.Key, at time.Time) *release.Verifier {
	t.Helper()
	v, err := release.NewVerifier([]release.PublicKey{key.PublicKey()}, release.WithClock(func() time.Time { return at }))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type fetcher struct{ data, sigs []byte }

func (f *fetcher) fetch(context.Context) ([]byte, []byte, error) {
	if f.data == nil {
		return nil, nil, errors.New("offline")
	}
	return f.data, f.sigs, nil
}

func TestRefreshMatchesWarnsAndRecordsOnce(t *testing.T) {
	dir := t.TempDir()
	key := releasetest.NewKey(t)
	data := fixture(now.Add(-time.Hour))
	f := &fetcher{data, key.Sign(data)}
	var recorded [][]string
	versions := advisory.Versions{Docker: "29.4.3", Containerd: "v1.7.27", Runc: "1.2.5", Kernel: "6.8.0-87-generic"}
	c := &advisory.Checker{StateDir: dir, Verifier: verifier(t, key, now), Fetch: f.fetch,
		Versions: func(context.Context) advisory.Versions { return versions },
		Record:   func(_ context.Context, ids []string) { recorded = append(recorded, ids) }}
	// Before the first refresh Result only reads the (empty) cache.
	if r := c.Result(context.Background()); r.State != advisory.StateMissing {
		t.Fatalf("before the first refresh: %+v", r)
	}
	r := c.Refresh(context.Background())
	if got := c.Result(context.Background()); !got.Equal(r) {
		t.Fatalf("Result after Refresh = %+v, want %+v", got, r)
	}
	if r.State != advisory.StateVerified || strings.Join(r.IDs(), ",") != strings.Join(runcIDs, ",") {
		t.Fatalf("result = %+v", r)
	}
	select {
	case <-c.Changed():
	default:
		t.Fatal("first result not signaled")
	}
	check := r.Check()
	if check.ID != "runtime_advisories" || check.Status != doctor.Warning || !strings.Contains(check.Detail, "CVE-2025-31133 high: runc 1.2.5 (fixed in 1.2.8)") ||
		!strings.Contains(check.Fix, "update runc to 1.2.8 or newer") {
		t.Fatalf("check = %+v", check)
	}
	// The same result again: no new signal, no new activity event.
	c.Refresh(context.Background())
	select {
	case <-c.Changed():
		t.Fatal("unchanged result signaled")
	default:
	}
	if len(recorded) != 1 {
		t.Fatalf("recorded %d times, want 1", len(recorded))
	}
	// A restart with the same matches records nothing (persisted status).
	c2 := &advisory.Checker{StateDir: dir, Verifier: verifier(t, key, now), Fetch: f.fetch,
		Versions: func(context.Context) advisory.Versions { return versions },
		Record:   func(_ context.Context, ids []string) { recorded = append(recorded, ids) }}
	c2.Refresh(context.Background())
	if len(recorded) != 1 {
		t.Fatalf("restart recorded again: %v", recorded)
	}
	// The host is updated: the warning clears, the change is recorded.
	versions.Runc = "1.3.3-0ubuntu1~24.04.2"
	r = c2.Refresh(context.Background())
	if len(r.Matches) != 0 || r.Check().Status != doctor.OK || len(recorded) != 2 || len(recorded[1]) != 0 {
		t.Fatalf("after update: %+v recorded=%v", r, recorded)
	}
	// The report carries the D54 fields.
	rep := &daemonv1.NodeRuntimeReport{}
	versions.Runc = "1.2.5"
	c2.Refresh(context.Background()).Fill(rep)
	if rep.GetAdvisoryList() != daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_VERIFIED || len(rep.GetRuntimeAdvisories()) != 3 ||
		rep.GetRuntimeAdvisories()[0].GetMatches()[0].GetComponent() != daemonv1.RuntimeComponent_RUNTIME_COMPONENT_RUNC ||
		rep.GetRuntimeVersions().GetKernel() != "6.8.0-87-generic" || !rep.GetAdvisoriesIssuedAt().AsTime().Equal(now.Add(-time.Hour)) {
		t.Fatalf("report = %v", rep)
	}
}

func TestAttackRefreshKeepsVerifiedCopy(t *testing.T) {
	dir := t.TempDir()
	key := releasetest.NewKey(t)
	other := releasetest.NewKey(t)
	good := fixture(now.Add(-time.Hour))
	versions := func(context.Context) advisory.Versions { return advisory.Versions{Runc: "1.2.5"} }
	f := &fetcher{good, key.Sign(good)}
	c := &advisory.Checker{StateDir: dir, Verifier: verifier(t, key, now), Fetch: f.fetch, Versions: versions}
	if r := c.Refresh(context.Background()); len(r.Matches) != 3 {
		t.Fatalf("initial: %+v", r)
	}
	committed, err := os.ReadFile(filepath.Join(dir, advisory.CacheFile)) //nolint:gosec // test state dir
	if err != nil {
		t.Fatal(err)
	}
	empty := releasetest.Marshal(release.RuntimeAdvisories{Schema: 1, IssuedAt: now, ExpiresAt: now.Add(time.Hour), Advisories: []release.RuntimeAdvisory{}})
	older := releasetest.Marshal(release.RuntimeAdvisories{Schema: 1, IssuedAt: now.Add(-48 * time.Hour), ExpiresAt: now.Add(time.Hour), Advisories: []release.RuntimeAdvisory{}})
	cases := map[string]fetcher{
		// An empty list hides every advisory: each variant must be refused.
		"tampered":     {empty, key.Sign(good)},
		"wrong key":    {empty, other.Sign(empty)},
		"rollback":     {older, key.Sign(older)},
		"not a list":   {[]byte("<html>"), key.Sign([]byte("<html>"))},
		"fetch failed": {nil, nil},
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			*f = bad
			if r := c.Refresh(context.Background()); r.State != advisory.StateVerified || len(r.Matches) != 3 {
				t.Fatalf("result = %+v", r)
			}
			cached, err := os.ReadFile(filepath.Join(dir, advisory.CacheFile)) //nolint:gosec // test state dir
			if err != nil || !bytes.Equal(cached, committed) {
				t.Fatalf("cached copy replaced: %v", err)
			}
		})
	}
	// A newer genuine list replaces it.
	*f = fetcher{empty, key.Sign(empty)}
	if r := c.Refresh(context.Background()); r.State != advisory.StateVerified || len(r.Matches) != 0 {
		t.Fatalf("newer list: %+v", r)
	}
}

func TestEvaluateStates(t *testing.T) {
	key := releasetest.NewKey(t)
	versions := advisory.Versions{Runc: "1.2.5"}
	// No release key built in.
	r := advisory.Evaluate(t.TempDir(), nil, release.ErrKeysMissing, versions)
	if r.State != advisory.StateKeysMissing || r.Check().Status != doctor.Warning || !strings.Contains(r.Check().Detail, "release keys missing") {
		t.Fatalf("keys missing: %+v %+v", r, r.Check())
	}
	// No cached list.
	r = advisory.Evaluate(t.TempDir(), verifier(t, key, now), nil, versions)
	if r.State != advisory.StateMissing || r.Check().Status != doctor.Warning {
		t.Fatalf("missing: %+v", r)
	}
	// A cached list whose signature no longer verifies (edited on disk).
	dir := t.TempDir()
	data := fixture(now.Add(-time.Hour))
	c := &advisory.Checker{StateDir: dir, Verifier: verifier(t, key, now), Fetch: (&fetcher{data, key.Sign(data)}).fetch}
	c.Refresh(context.Background())
	if err := os.WriteFile(filepath.Join(dir, advisory.CacheFile), bytes.Replace(data, []byte("1.2.8"), []byte("1.0.0"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	r = advisory.Evaluate(dir, verifier(t, key, now), nil, versions)
	if r.State != advisory.StateMissing || r.Reason != "the cached list is invalid" {
		t.Fatalf("edited cache: %+v", r)
	}
	// An expired list still matches and warns that it is outdated.
	dir = t.TempDir()
	c = &advisory.Checker{StateDir: dir, Verifier: verifier(t, key, now), Fetch: (&fetcher{data, key.Sign(data)}).fetch}
	c.Refresh(context.Background())
	r = advisory.Evaluate(dir, verifier(t, key, now.Add(30*24*time.Hour)), nil, versions)
	if r.State != advisory.StateOutdated || len(r.Matches) != 3 || !strings.Contains(r.Check().Detail, "advisory list outdated") {
		t.Fatalf("outdated: %+v", r)
	}
	// A fixed runc on a verified list is ok, and the check is never failed.
	r = advisory.Evaluate(dir, verifier(t, key, now), nil, advisory.Versions{Runc: "1.4.0"})
	if r.Check().Status != doctor.OK {
		t.Fatalf("fixed: %+v", r.Check())
	}
}

func TestVersionsClean(t *testing.T) {
	v := advisory.Versions{Docker: " 29.4.3 ", Containerd: "v1.7.27\x1b[31m", Runc: strings.Repeat("1", 65), Kernel: "6.8.0 x"}.Clean()
	if v != (advisory.Versions{Docker: "29.4.3"}) {
		t.Fatalf("Clean = %+v", v)
	}
}

func TestRollbackAfterInterruptedCacheUpdate(t *testing.T) {
	for _, offline := range []bool{false, true} {
		t.Run(map[bool]string{false: "replay", true: "offline"}[offline], func(t *testing.T) {
			dir := t.TempDir()
			key := releasetest.NewKey(t)
			good := fixture(now.Add(-time.Hour))
			f := &fetcher{good, key.Sign(good)}
			c := &advisory.Checker{StateDir: dir, Verifier: verifier(t, key, now), Fetch: f.fetch,
				Versions: func(context.Context) advisory.Versions { return advisory.Versions{Runc: "1.2.5"} }}
			if r := c.Refresh(t.Context()); len(r.Matches) != 3 {
				t.Fatal(r)
			}
			// Review reproduction: a crash between the two old renames leaves
			// the old list with the next generation's signature.
			if err := os.WriteFile(filepath.Join(dir, advisory.SigsFile), key.Sign(fixture(now)), 0o600); err != nil {
				t.Fatal(err)
			}
			older := releasetest.Marshal(release.RuntimeAdvisories{Schema: 1, IssuedAt: now.Add(-2 * time.Hour),
				ExpiresAt: now.Add(time.Hour), Advisories: []release.RuntimeAdvisory{}})
			*f = fetcher{older, key.Sign(older)}
			if offline {
				*f = fetcher{}
			}
			restart := &advisory.Checker{StateDir: dir, Verifier: c.Verifier, Fetch: f.fetch, Versions: c.Versions}
			if r := restart.Refresh(t.Context()); r.State != advisory.StateVerified || !r.IssuedAt.Equal(now.Add(-time.Hour)) || len(r.Matches) != 3 {
				t.Fatalf("lost verified fallback or accepted rollback after interrupted commit: %+v", r)
			}
		})
	}
}

func TestPrereleaseWithBuildOrDistroSuffix(t *testing.T) {
	l, err := release.ParseRuntimeAdvisories(fixture(now))
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"1.3.3-rc.1", "1.3.3-rc.1+dev", "1.3.3-rc.1-0ubuntu1"} {
		t.Run(version, func(t *testing.T) {
			if got := l.Match(map[string]string{"runc": version}); len(got) != 3 {
				t.Fatalf("%s matched %d advisories, want 3", version, len(got))
			}
		})
	}
}

func TestVersionsCleanRejectsUnicode(t *testing.T) {
	for _, suffix := range []string{"\u009b31m", "\u202e", "\u2066", "\u00a0", "é", "\ufffd", "\xff"} {
		v := "1.2.5" + suffix
		if got := (advisory.Versions{Docker: v, Containerd: v, Runc: v, Kernel: v}).Clean(); got != (advisory.Versions{}) {
			t.Errorf("Clean accepted %q: %+v", v, got)
		}
	}
}

func TestCacheWriteFailureAndRestart(t *testing.T) {
	dir := t.TempDir()
	key := releasetest.NewKey(t)
	good := fixture(now.Add(-time.Hour))
	f := &fetcher{good, key.Sign(good)}
	c := &advisory.Checker{StateDir: dir, Verifier: verifier(t, key, now), Fetch: f.fetch,
		Versions: func(context.Context) advisory.Versions { return advisory.Versions{Runc: "1.2.5"} }}
	if r := c.Refresh(t.Context()); len(r.Matches) != 3 {
		t.Fatal(r)
	}
	// A partially written staging file is never a committed generation.
	if err := os.WriteFile(filepath.Join(dir, "."+advisory.CacheFile+"-interrupted"), []byte(`{"issued_at":`), 0o600); err != nil {
		t.Fatal(err)
	}
	// An occupied marker destination forces a commit error even as root.
	marker := filepath.Join(dir, "runtime-advisories.initialized")
	if err := os.Rename(marker, marker+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	newer := fixture(now)
	*f = fetcher{newer, key.Sign(newer)}
	if r := c.Refresh(t.Context()); !r.IssuedAt.Equal(now.Add(-time.Hour)) || len(r.Matches) != 3 {
		t.Fatalf("failed write replaced fallback: %+v", r)
	}
	older := releasetest.Marshal(release.RuntimeAdvisories{Schema: 1, IssuedAt: now.Add(-2 * time.Hour),
		ExpiresAt: now.Add(time.Hour), Advisories: []release.RuntimeAdvisory{}})
	for _, next := range []fetcher{{}, {older, key.Sign(older)}} {
		*f = next
		restart := &advisory.Checker{StateDir: dir, Verifier: c.Verifier, Fetch: f.fetch, Versions: c.Versions}
		if r := restart.Refresh(t.Context()); !r.IssuedAt.Equal(now.Add(-time.Hour)) || len(r.Matches) != 3 {
			t.Fatalf("restart lost fallback or watermark: %+v", r)
		}
	}
}

func TestDamagedCacheCannotResetWatermark(t *testing.T) {
	for _, damage := range []string{"corrupt", "missing", "watermark older", "watermark newer", "mismatched signature"} {
		t.Run(damage, func(t *testing.T) {
			dir := t.TempDir()
			key := releasetest.NewKey(t)
			good := fixture(now.Add(-time.Hour))
			f := &fetcher{good, key.Sign(good)}
			c := &advisory.Checker{StateDir: dir, Verifier: verifier(t, key, now), Fetch: f.fetch}
			if r := c.Refresh(t.Context()); r.State != advisory.StateVerified {
				t.Fatal(r)
			}
			path := filepath.Join(dir, advisory.CacheFile)
			if damage == "missing" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else {
				raw := []byte(`{"issued_at":`)
				if damage != "corrupt" {
					issued, sigs := now.Add(-time.Hour), key.Sign(good)
					switch damage {
					case "watermark older":
						issued = now.Add(-2 * time.Hour)
					case "watermark newer":
						issued = now
					case "mismatched signature":
						sigs = key.Sign(fixture(now))
					}
					raw = releasetest.Marshal(struct {
						IssuedAt time.Time `json:"issued_at"`
						Data     []byte    `json:"data"`
						Sigs     []byte    `json:"sigs"`
					}{issued, good, sigs})
				}
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			older := releasetest.Marshal(release.RuntimeAdvisories{Schema: 1, IssuedAt: now.Add(-2 * time.Hour),
				ExpiresAt: now.Add(time.Hour), Advisories: []release.RuntimeAdvisory{}})
			*f = fetcher{older, key.Sign(older)}
			restart := &advisory.Checker{StateDir: dir, Verifier: c.Verifier, Fetch: f.fetch}
			if r := restart.Refresh(t.Context()); r.State != advisory.StateMissing || r.Reason != "the cached list is invalid" {
				t.Fatalf("damaged cache reset watermark: %+v", r)
			}
		})
	}
}
