package release_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// Regression tests for the TASK-0112 cross-review (rv0112 F1–F3 and the
// future-clock gap), SPEC-0012 D48.

// TestAttackRetainedIndexExpires (D48(1), F1): a VerifiedIndex kept past its
// expires_at no longer authorizes a manifest, on a mutable injected clock.
func TestAttackRetainedIndexExpires(t *testing.T) {
	f := newFixture(t)
	clock := issued.Add(time.Hour)
	v, err := release.NewVerifier([]release.PublicKey{f.key.PublicKey()}, release.WithClock(func() time.Time { return clock }))
	if err != nil {
		t.Fatal(err)
	}
	vi, err := v.VerifyIndex(f.index, f.indexSigs, release.IndexCheck{Channel: release.ChannelStable})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.VerifyManifest(f.manifest, f.manifestSigs, vi, installed); err != nil {
		t.Fatalf("before the deadline: %v", err)
	}
	expires := issued.Add(7 * 24 * time.Hour)
	for _, at := range []time.Time{expires.Add(-time.Nanosecond), expires, expires.Add(365 * 24 * time.Hour)} {
		clock = at
		_, err := v.VerifyManifest(f.manifest, f.manifestSigs, vi, installed)
		freshErr := v.CheckIndexFresh(vi)
		if at.Before(expires) {
			if err != nil || freshErr != nil {
				t.Fatalf("at %v (before expiry): VerifyManifest %v, CheckIndexFresh %v", at, err, freshErr)
			}
			continue
		}
		if !errors.Is(err, release.ErrIndexExpired) || !errors.Is(freshErr, release.ErrIndexExpired) {
			t.Fatalf("at %v: VerifyManifest %v, CheckIndexFresh %v, want ErrIndexExpired", at, err, freshErr)
		}
	}
	if err := v.CheckIndexFresh(nil); err == nil {
		t.Fatal("CheckIndexFresh(nil) accepted")
	}
}

// TestAttackIndexFromFuture (D48(2)): issued_at up to 24 h after the local
// clock is accepted, beyond it refused, so a wrong clock cannot poison the
// stored high-water mark.
func TestAttackIndexFromFuture(t *testing.T) {
	clock := issued
	cases := []struct {
		ahead time.Duration
		want  error
	}{
		{0, nil},
		{release.MaxIndexClockSkew - time.Second, nil},
		{release.MaxIndexClockSkew, nil},
		{release.MaxIndexClockSkew + time.Second, release.ErrIndexFromFuture},
		{365 * 24 * time.Hour, release.ErrIndexFromFuture},
	}
	for _, c := range cases {
		f := newFixture(t)
		f.setIndex(releasetest.Index(release.ChannelStable, "1.2.0", clock.Add(c.ahead), 7*24*time.Hour, map[string][]byte{"1.2.0": f.manifest}))
		v, err := release.NewVerifier([]release.PublicKey{f.key.PublicKey()}, release.WithClock(func() time.Time { return clock }))
		if err != nil {
			t.Fatal(err)
		}
		_, err = v.VerifyIndex(f.index, f.indexSigs, release.IndexCheck{Channel: release.ChannelStable})
		if c.want == nil && err != nil {
			t.Errorf("issued %v ahead: err = %v, want accepted", c.ahead, err)
		}
		if c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("issued %v ahead: err = %v, want %v", c.ahead, err, c.want)
		}
	}
}

// TestAttackDamagedStateKeepsRollbackProtection (D48(3), F2): after a newer
// index was recorded, a state file that lost its channels object or has
// incomplete entries is ErrState, never the empty state, and an older index
// cannot be recorded.
func TestAttackDamagedStateKeepsRollbackProtection(t *testing.T) {
	digest := releasetest.SHA256(nil)
	bodies := map[string]string{
		"channels missing":        `{"schema":1}`,
		"channels null":           `{"schema":1,"channels":null}`,
		"channels array":          `{"schema":1,"channels":[]}`,
		"schema missing":          `{"channels":{}}`,
		"schema null":             `{"schema":null,"channels":{}}`,
		"entry null":              `{"schema":1,"channels":{"stable":null}}`,
		"entry empty":             `{"schema":1,"channels":{"stable":{}}}`,
		"issued_at missing":       `{"schema":1,"channels":{"stable":{"index_sha256":"` + digest + `"}}}`,
		"issued_at null":          `{"schema":1,"channels":{"stable":{"issued_at":null,"index_sha256":"` + digest + `"}}}`,
		"index_sha256 missing":    `{"schema":1,"channels":{"stable":{"issued_at":"2026-11-22T00:00:00Z"}}}`,
		"index_sha256 null":       `{"schema":1,"channels":{"stable":{"issued_at":"2026-11-22T00:00:00Z","index_sha256":null}}}`,
		"unknown top-level field": `{"schema":1,"channels":{},"note":"x"}`,
		"unknown entry field":     `{"schema":1,"channels":{"stable":{"issued_at":"2026-11-22T00:00:00Z","index_sha256":"` + digest + `","x":1}}}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			sf, dir := openState(t)
			f := newFixture(t)
			if err := sf.Record(indexAt(t, f, issued.Add(48*time.Hour))); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "index-state.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := sf.Load(); !errors.Is(err, release.ErrState) {
				t.Fatalf("Load err = %v, want ErrState", err)
			}
			if err := sf.Record(indexAt(t, f, issued)); !errors.Is(err, release.ErrState) {
				t.Fatalf("Record(older) err = %v, want ErrState", err)
			}
		})
	}
	// The format the writer produces still loads, and an explicit empty
	// channels object is a valid state without a high-water mark.
	sf, dir := openState(t)
	if err := sf.Record(indexAt(t, newFixture(t), issued)); err != nil {
		t.Fatal(err)
	}
	if _, err := sf.Load(); err != nil {
		t.Fatalf("written state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index-state.json"), []byte(`{"schema":1,"channels":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := sf.Load(); err != nil || !st.LastIssuedAt(release.ChannelStable).IsZero() {
		t.Fatalf("explicit empty channels: %+v, %v", st, err)
	}
}

// TestAttackStateDirSyncFailure (D48(4), F3): when the rename succeeded but
// opening or syncing the state directory fails, Record returns an error, so
// the caller never trusts the index.
func TestAttackStateDirSyncFailure(t *testing.T) {
	injected := errors.New("injected I/O error")
	cases := map[string]struct {
		open func() (*os.File, error)
		sync func(*os.File) error
	}{
		"directory sync fails": {sync: func(*os.File) error { return injected }},
		"directory open fails": {open: func() (*os.File, error) { return nil, injected }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			sf, dir := openState(t)
			synced := false
			sync := c.sync
			if sync != nil {
				sync = func(d *os.File) error { synced = true; return c.sync(d) }
			}
			release.SetStateDirFaultsForTest(sf, c.open, sync)
			err := sf.Record(indexAt(t, newFixture(t), issued))
			if !errors.Is(err, release.ErrState) || !errors.Is(err, injected) {
				t.Fatalf("Record err = %v, want ErrState wrapping the injected error", err)
			}
			if c.sync != nil && !synced {
				t.Fatal("directory sync was not attempted")
			}
			// The rename itself happened (the file is in place) and no
			// temporary file is left behind.
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Name() != "index-state.json" {
				names := make([]string, 0, len(entries))
				for _, e := range entries {
					names = append(names, e.Name())
				}
				t.Fatalf("directory holds %s", strings.Join(names, ", "))
			}
		})
	}
}
