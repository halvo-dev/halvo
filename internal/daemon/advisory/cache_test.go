package advisory

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

func TestCacheCommitFaultsPreserveGeneration(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	key := releasetest.NewKey(t)
	v, err := release.NewVerifier([]release.PublicKey{key.PublicKey()}, release.WithClock(func() time.Time { return at }))
	if err != nil {
		t.Fatal(err)
	}
	list := func(issued time.Time) []byte {
		return releasetest.Marshal(release.RuntimeAdvisories{Schema: 1, IssuedAt: issued,
			ExpiresAt: at.Add(time.Hour), Advisories: []release.RuntimeAdvisory{{ID: "CVE-2025-31133", Severity: "high",
				Conditions: []release.AdvisoryCondition{{Component: "runc", Ranges: []release.VersionRange{{Fixed: "1.2.8"}}}}}}})
	}
	// A failure at any step before the rename (partial write, file fsync:
	// TestWriteFailureKeepsTarget in internal/shared/atomicfile) leaves the
	// committed generation; the last such step is right before the rename.
	for _, fault := range []string{"before rename"} {
		t.Run(fault, func(t *testing.T) {
			dir := t.TempDir()
			good := list(at.Add(-time.Hour))
			c := &Checker{StateDir: dir, Verifier: v,
				Fetch:    func(context.Context) ([]byte, []byte, error) { return good, key.Sign(good), nil },
				Versions: func(context.Context) Versions { return Versions{Runc: "1.2.5"} }}
			if r := c.Refresh(t.Context()); len(r.Matches) != 1 {
				t.Fatal(r)
			}
			committed, err := os.ReadFile(filepath.Join(dir, CacheFile)) //nolint:gosec // test state directory
			if err != nil {
				t.Fatal(err)
			}
			newer := list(at)
			envelope, err := encodeCache(newer, key.Sign(newer), at)
			if err != nil {
				t.Fatal(err)
			}
			injected := errors.New("injected filesystem failure")
			if err := writeFileWith(dir, CacheFile, envelope, func() error { return injected }); !errors.Is(err, injected) {
				t.Fatalf("fault not reached: %v", err)
			}
			cached, err := os.ReadFile(filepath.Join(dir, CacheFile)) //nolint:gosec // test state directory
			if err != nil || !bytes.Equal(cached, committed) {
				t.Fatalf("failed commit changed generation: %v", err)
			}
			older := list(at.Add(-2 * time.Hour))
			restart := &Checker{StateDir: dir, Verifier: v, Versions: c.Versions}
			if r := restart.Refresh(t.Context()); len(r.Matches) != 1 || !r.IssuedAt.Equal(at.Add(-time.Hour)) {
				t.Fatalf("offline restart lost verified fallback: %+v", r)
			}
			restart.Fetch = func(context.Context) ([]byte, []byte, error) { return older, key.Sign(older), nil }
			if err := restart.update(t.Context()); !errors.Is(err, release.ErrAdvisoriesRollback) {
				t.Fatalf("restart accepted replay: %v", err)
			}
		})
	}
}

func TestLegacyCacheMigration(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	key := releasetest.NewKey(t)
	v, err := release.NewVerifier([]release.PublicKey{key.PublicKey()}, release.WithClock(func() time.Time { return at }))
	if err != nil {
		t.Fatal(err)
	}
	list := func(issued time.Time) []byte {
		return releasetest.Marshal(release.RuntimeAdvisories{Schema: 1, IssuedAt: issued,
			ExpiresAt: at.Add(time.Hour), Advisories: []release.RuntimeAdvisory{}})
	}
	for _, state := range []string{"complete", "missing list", "missing signature", "torn"} {
		t.Run(state, func(t *testing.T) {
			dir := t.TempDir()
			good := list(at.Add(-time.Hour))
			if state != "missing list" {
				if err := os.WriteFile(filepath.Join(dir, ListFile), good, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if state != "missing signature" {
				sigs := key.Sign(good)
				if state == "torn" {
					sigs = key.Sign(list(at))
				}
				if err := os.WriteFile(filepath.Join(dir, SigsFile), sigs, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			newer := list(at)
			c := &Checker{StateDir: dir, Verifier: v,
				Fetch: func(context.Context) ([]byte, []byte, error) { return newer, key.Sign(newer), nil }}
			err := c.update(t.Context())
			if state != "complete" {
				if err == nil {
					t.Fatal("reset watermark from incomplete legacy cache")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			va, err := loadCached(dir, v)
			if err != nil || !va.IssuedAt().Equal(at) {
				t.Fatalf("migration failed: %v", err)
			}
			// Removing the envelope cannot resurrect the older legacy pair.
			if err := os.Remove(filepath.Join(dir, CacheFile)); err != nil {
				t.Fatal(err)
			}
			if _, err := loadCached(dir, v); err == nil || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("fell back to stale legacy watermark: %v", err)
			}
		})
	}
}
