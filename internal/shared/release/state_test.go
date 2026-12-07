package release_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

func openState(t *testing.T) (*release.StateFile, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	sf, err := release.NewStateFile(root, "index-state.json")
	if err != nil {
		t.Fatal(err)
	}
	return sf, dir
}

// indexAt returns a verified stable index issued at ts.
func indexAt(t *testing.T, f *fixture, ts time.Time) *release.VerifiedIndex {
	t.Helper()
	f.setIndex(releasetest.Index(release.ChannelStable, "1.2.0", ts, 7*24*time.Hour, map[string][]byte{"1.2.0": f.manifest}))
	v, err := release.NewVerifier([]release.PublicKey{f.key.PublicKey()}, release.WithClock(func() time.Time { return ts.Add(time.Hour) }))
	if err != nil {
		t.Fatal(err)
	}
	vi, err := v.VerifyIndex(f.index, f.indexSigs, release.IndexCheck{Channel: release.ChannelStable})
	if err != nil {
		t.Fatal(err)
	}
	return vi
}

// TestStateFileMonotonic covers D38(8): the last accepted issued_at lives in
// a file and only moves forward.
func TestStateFileMonotonic(t *testing.T) {
	sf, dir := openState(t)
	f := newFixture(t)

	st, err := sf.Load()
	if err != nil {
		t.Fatalf("Load (missing file): %v", err)
	}
	if !st.LastIssuedAt(release.ChannelStable).IsZero() {
		t.Fatal("missing file must be the empty state")
	}
	newer := indexAt(t, f, issued.Add(48*time.Hour))
	if err := sf.Record(newer); err != nil {
		t.Fatalf("Record: %v", err)
	}
	st, err = sf.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := st.LastIssuedAt(release.ChannelStable); !got.Equal(issued.Add(48 * time.Hour)) {
		t.Fatalf("LastIssuedAt = %v", got)
	}
	if got := st.Channels[release.ChannelStable].IndexSHA256; got != newer.SHA256() {
		t.Fatalf("IndexSHA256 = %q", got)
	}
	if !st.LastIssuedAt(release.ChannelBeta).IsZero() {
		t.Fatal("beta must be independent")
	}
	info, err := os.Stat(filepath.Join(dir, "index-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}

	// An older index is refused by Record even if a caller skipped the
	// LastIssuedAt check, and the stored state is unchanged.
	older := indexAt(t, f, issued)
	if err := sf.Record(older); !errors.Is(err, release.ErrIndexRollback) {
		t.Fatalf("Record(older) err = %v, want ErrIndexRollback", err)
	}
	// The stored state feeds VerifyIndex.
	g := newFixture(t)
	g.key = f.key
	g.setIndex(releasetest.Index(release.ChannelStable, "1.2.0", issued, 7*24*time.Hour, map[string][]byte{"1.2.0": f.manifest}))
	v, _ := release.NewVerifier([]release.PublicKey{f.key.PublicKey()}, release.WithClock(func() time.Time { return now }))
	if _, err := v.VerifyIndex(g.index, g.indexSigs, release.IndexCheck{Channel: release.ChannelStable, LastIssuedAt: st.LastIssuedAt(release.ChannelStable)}); !errors.Is(err, release.ErrIndexRollback) {
		t.Fatalf("VerifyIndex with stored state: err = %v", err)
	}
	// Same issued_at again is fine (re-fetch of the same index).
	if err := sf.Record(newer); err != nil {
		t.Fatalf("Record(same) err = %v", err)
	}
}

func TestStateFileRefusesDamage(t *testing.T) {
	cases := map[string]string{
		"not JSON":        "garbage",
		"other schema":    `{"schema":2,"channels":{}}`,
		"unknown channel": `{"schema":1,"channels":{"nightly":{"issued_at":"2026-11-20T00:00:00Z","index_sha256":"` + releasetest.SHA256(nil) + `"}}}`,
		"zero issued_at":  `{"schema":1,"channels":{"stable":{"issued_at":"0001-01-01T00:00:00Z","index_sha256":"` + releasetest.SHA256(nil) + `"}}}`,
		"bad digest":      `{"schema":1,"channels":{"stable":{"issued_at":"2026-11-20T00:00:00Z","index_sha256":"x"}}}`,
		"empty":           ``,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			sf, dir := openState(t)
			if err := os.WriteFile(filepath.Join(dir, "index-state.json"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := sf.Load(); !errors.Is(err, release.ErrState) {
				t.Fatalf("Load err = %v, want ErrState", err)
			}
			// A damaged file never resets protection: Record refuses too.
			if err := sf.Record(indexAt(t, newFixture(t), issued)); !errors.Is(err, release.ErrState) {
				t.Fatalf("Record err = %v, want ErrState", err)
			}
		})
	}
	t.Run("oversized", func(t *testing.T) {
		sf, dir := openState(t)
		if err := os.WriteFile(filepath.Join(dir, "index-state.json"), make([]byte, release.MaxStateBytes+1), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := sf.Load(); !errors.Is(err, release.ErrState) {
			t.Fatalf("Load err = %v", err)
		}
	})
}

// TestAttackStateFileSymlink: a symlink at the state path is neither read
// nor written through; Load and Record refuse it (fail closed).
func TestAttackStateFileSymlink(t *testing.T) {
	sf, dir := openState(t)
	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.json", filepath.Join(dir, "index-state.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := sf.Load(); !errors.Is(err, release.ErrState) {
		t.Fatalf("Load through symlink: err = %v, want ErrState", err)
	}
	if err := sf.Record(indexAt(t, newFixture(t), issued)); !errors.Is(err, release.ErrState) {
		t.Fatalf("Record over symlink: err = %v, want ErrState", err)
	}
	got, err := os.ReadFile(filepath.Clean(target))
	if err != nil || string(got) != "keep" {
		t.Fatalf("symlink target changed: %q, %v", got, err)
	}

	// A state name that is a path is refused.
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, name := range []string{"../x", "a/b", "", ".."} {
		if _, err := release.NewStateFile(root, name); !errors.Is(err, release.ErrState) {
			t.Errorf("NewStateFile(%q) err = %v", name, err)
		}
	}
	if _, err := release.NewStateFile(nil, "x"); err == nil {
		t.Error("nil root accepted")
	}
}
