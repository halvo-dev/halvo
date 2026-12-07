package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/shared/backoff"
	"github.com/halvo/halvo/internal/shared/release"
)

// Pre-staging (TASK-0291): the daemon downloads and verifies the latest
// release of its channel ahead of time into the cache, so an UpdateDaemon
// for that version only re-verifies the cached copy and installs it. Nothing
// is installed; every use re-verifies the package against a freshly verified
// manifest (D29), so a pre-staged package is never trusted by itself.
const (
	// PrestageInterval is how often the channel index is checked for a
	// release to pre-stage, plus a jitter of up to a twelfth of the
	// interval, at most PrestageJitter (prestageWait).
	PrestageInterval = 6 * time.Hour
	PrestageJitter   = 30 * time.Minute
	// PrestageDelay is the wait after the daemon starts, so a pre-stage
	// never competes with the reconnect of an update that just finished.
	PrestageDelay = 2 * time.Minute
	// PrestageReserve is the free space that must remain on the update
	// directory's file system besides twice the package (the staged copy and
	// the room an update needs for the rollback package).
	PrestageReserve = 512 << 20
)

// ErrPrestageDisk refuses a pre-stage that would leave too little free disk.
var ErrPrestageDisk = errors.New("selfupdate: not enough free disk space to pre-stage the release")

// freeBytes is the free space of the file system holding path (root's view,
// Bavail).
func freeBytes(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil //nolint:gosec,unconvert,nolintlint // non-negative; types differ per OS
}

// prestageLoop pre-stages after PrestageDelay and then every
// PrestageInterval (jittered) until ctx ends.
func (s *Service) prestageLoop(ctx context.Context) {
	wait := s.o.PrestageDelay
	for {
		if !backoff.Wait(ctx, wait) {
			return
		}
		if err := s.Prestage(ctx); err != nil && ctx.Err() == nil {
			s.o.Logger.Warn("daemon update: pre-staging the latest release failed; an update downloads it instead", "error", err.Error())
		}
		wait = prestageWait(s.o.PrestageInterval)
	}
}

// prestageWait is interval plus a random jitter of up to interval/12
// (at most PrestageJitter), so nodes do not all ask at once and a short
// test interval stays short.
func prestageWait(interval time.Duration) time.Duration {
	jitter := min(interval/12, PrestageJitter)
	if jitter <= 0 {
		return interval
	}
	return interval + time.Duration(rand.Int64N(int64(jitter))) //nolint:gosec // scheduling jitter, not a secret
}

// prestageChannel is the channel of the node's last run (the panel's
// update.channel that crossed with it), stable before the first run.
func (s *Service) prestageChannel(last *RunState) string {
	if last != nil && (last.Channel == release.ChannelStable || last.Channel == release.ChannelBeta) {
		return last.Channel
	}
	return release.ChannelStable
}

// Prestage downloads the latest release of the node's channel into the
// cache when it is newer than the installed version: index and manifest are
// verified with the built-in keys (the index state is recorded, D48(4)), the
// package is checked against the manifest's size and SHA-256 on the cached
// copy, and the installed version's package (the rollback target) is cached
// too. At most one pre-staged release is kept; an older one is removed, and
// nothing is fetched while less than twice the package plus PrestageReserve
// is free. It never runs next to an update run.
func (s *Service) Prestage(ctx context.Context) error {
	if s.o.Disabled || s.o.Fetcher == nil || s.o.Platform.OS != "linux" {
		return nil
	}
	installed := s.o.Installed
	if _, err := release.ParseVersion(installed); err != nil || !validVersion(installed) {
		return nil // a development build never pre-stages
	}
	ctx, end, started := s.beginPrestage(ctx)
	if !started {
		return nil
	}
	defer end()
	last, err := s.o.Dir.Load()
	if err != nil {
		return err
	}
	if last != nil && !last.Done {
		return nil
	}
	v, err := s.o.Verifier()
	if err != nil {
		return err
	}
	d := s.o.Dir
	channel := s.prestageChannel(last)
	sf, err := d.IndexState()
	if err != nil {
		return err
	}
	state, err := sf.Load()
	if err != nil {
		return err
	}
	idx, idxSigs, err := s.o.Fetcher.Pair(ctx, IndexURL(s.o.Fetcher.Base, channel), release.MaxIndexBytes)
	if err != nil {
		return err
	}
	vi, err := v.VerifyIndex(idx, idxSigs, release.IndexCheck{Channel: channel, LastIssuedAt: state.LastIssuedAt(channel)})
	if err != nil {
		return err
	}
	if err = sf.Record(vi); err != nil {
		return err
	}
	latest := vi.Index().Latest
	if newer, _ := newerVersion(latest, installed); !newer {
		d.dropPrestaged(installed, "")
		return nil
	}
	mData, mSigs, err := s.o.Fetcher.Pair(ctx, ManifestURL(s.o.Fetcher.Base, latest), release.MaxManifestBytes)
	if err != nil {
		return err
	}
	m, err := v.VerifyManifest(mData, mSigs, vi, release.ManifestCheck{Version: latest, Installed: installed})
	if err != nil {
		return err
	}
	if ok, err := m.AllowsUpgradeFrom(installed); err != nil || !ok {
		return fmt.Errorf("selfupdate: %s needs at least %s installed", latest, m.MinUpgradeFrom)
	}
	art, ok := SelectArtifact(m, s.o.Platform)
	if !ok {
		return nil // no package for this platform: an update reports it
	}
	if f, _, err := d.cacheVerify(v, latest, s.o.Platform); err == nil {
		_ = f.Close()
		d.dropPrestaged(installed, latest)
		return nil
	}
	d.dropPrestaged(installed, "")
	free, err := s.o.FreeBytes(d.Path())
	if err != nil {
		return err
	}
	need := 2*uint64(art.Size) + PrestageReserve //nolint:gosec // the manifest bounds the size
	if free < need {
		return fmt.Errorf("%w: %d bytes free, %d needed", ErrPrestageDisk, free, need)
	}
	if f := s.ensureCached(ctx, v, installed); f != nil {
		return f.err
	}
	if err := d.cachePackage(ctx, s.o.Fetcher, latest, art, mData, mSigs); err != nil {
		return err
	}
	s.o.Logger.Info("daemon update: release pre-staged; an update to it installs the verified copy", "version", latest, "channel", channel)
	return nil
}

// beginPrestage marks a pre-stage as running unless a run is in progress;
// an UpdateDaemon cancels it (cancelPrestage) and waits for its end.
func (s *Service) beginPrestage(ctx context.Context) (context.Context, func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != "" || s.prestaging != nil {
		return ctx, nil, false
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.prestaging, s.prestageCancel = done, cancel
	return ctx, func() {
		cancel()
		s.mu.Lock()
		s.prestaging, s.prestageCancel = nil, nil
		s.mu.Unlock()
		close(done)
	}, true
}

// cancelPrestage stops a running pre-stage and waits until it has ended, so
// a run never shares the cache with it.
func (s *Service) cancelPrestage() {
	s.mu.Lock()
	done, cancel := s.prestaging, s.prestageCancel
	s.mu.Unlock()
	if done == nil {
		return
	}
	cancel()
	<-done
}

// newerVersion reports whether v is newer than installed.
func newerVersion(v, installed string) (bool, error) {
	a, err := release.ParseVersion(v)
	if err != nil {
		return false, err
	}
	b, err := release.ParseVersion(installed)
	if err != nil {
		return false, err
	}
	return a.Compare(b) > 0, nil
}

// dropPrestaged removes every cached package newer than installed except
// keep (bounded disk use: at most one pre-staged release), and leftover
// partial downloads.
func (d *Dir) dropPrestaged(installed, keep string) {
	f, err := d.cache.Open(".")
	if err != nil {
		return
	}
	names, _ := f.Readdirnames(-1)
	_ = f.Close()
	for _, n := range names {
		if strings.HasSuffix(n, ".part") {
			_ = d.cache.Remove(n)
			continue
		}
		v, ok := strings.CutSuffix(n, ".deb")
		if !ok || v == keep {
			continue
		}
		if newer, err := newerVersion(v, installed); err == nil && newer {
			for _, name := range []string{v + ".deb", v + ".manifest.json", v + ".manifest.json.sigs"} {
				_ = d.cache.Remove(name)
			}
		}
	}
}
