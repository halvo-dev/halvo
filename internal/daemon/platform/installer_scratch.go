package platform

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/server"
)

// scratchRecheck bounds how long a Docker that does not answer delays a Hello.
const scratchRecheck = 10 * time.Second

type scratchDocker interface {
	ProbeScratch(ctx context.Context, size uint64) (docker.ScratchSupport, error)
	LayerBytes(ctx context.Context, id string) (uint64, error)
}

// installerScratch is how writable installers are limited (SPEC-0002 D69): by a
// quota of the kernel, or by the daemon, which measures them.
//
// A quota of the kernel is a limit only with userns-remap: without it, the
// installer's root may change the quota's project of its own files (T-D08).
// And it is one only in the store that was probed: another one may accept the
// size and ignore it.
type installerScratch struct {
	docker   scratchDocker
	images   *imageStorage
	config   config.Config
	remapped bool
	logger   *slog.Logger

	mu sync.Mutex
	// support is Docker's last answer, and state what follows from it for the
	// store of now, for the panel and for halvod doctor. dirs are the ones of
	// that store.
	support docker.ScratchSupport
	state   doctor.ScratchState
	dirs    docker.ImageDirs
}

func newInstallerScratch(ctx context.Context, c config.Config, rt scratchDocker, remapped bool, images *imageStorage, logger *slog.Logger) (*installerScratch, error) {
	s := &installerScratch{docker: rt, images: images, config: c, remapped: remapped, logger: logger}
	if err := s.refresh(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// refresh finds out how installers are limited now. It probes Docker only if
// its store is another one than at the last probe.
func (s *installerScratch) refresh(ctx context.Context) error {
	store, dirs, err := s.images.find(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	support := s.support
	s.mu.Unlock()
	if store != support.Store {
		probed, probeErr := s.docker.ProbeScratch(ctx, s.config.InstallerScratch)
		if probeErr == nil {
			probeErr = ctx.Err()
		}
		switch {
		case probeErr == nil:
			support = probed
		case support == docker.ScratchSupport{}:
			return probeErr // at the start of the daemon
		}
		err = probeErr
	}
	state := doctor.ScratchState{Kernel: s.kernel(support, store), LimitBytes: s.config.InstallerScratch, Reason: support.Reason, Paths: []string{s.images.dataRoot}}
	switch {
	case store != support.Store:
		state.Reason = "Docker has another image store than when it was asked for a limit"
	case support.Quota && !s.remapped:
		state.Reason = "Docker runs without userns-remap, so an installer can leave its quota"
	}
	for _, dir := range dirs.Layers {
		if !slices.Contains(state.Paths, dir) {
			state.Paths = append(state.Paths, dir)
		}
	}
	s.mu.Lock()
	news := state.Record() != s.state.Record()
	s.support, s.state, s.dirs = support, state, dirs
	s.mu.Unlock()
	if news {
		s.logger.Info("installer scratch", "kernel_limit", state.Kernel, "limit_bytes", state.LimitBytes, "reason", state.Reason, "paths", state.Paths)
		if err := persistStateFile(s.config.StateDir, doctor.ScratchStateFile, state.Record()); err != nil {
			s.logger.Warn("installer scratch not recorded for halvod doctor", "error", err.Error())
		}
	}
	return err
}

// kernel: the kernel limits an installer in store.
func (s *installerScratch) kernel(support docker.ScratchSupport, store docker.ImageStore) bool {
	return support.Quota && s.remapped && store == support.Store
}

// current is what the daemon reports with a Hello: Docker may have been
// upgraded since the last one. Without an answer the last state and the last
// directories of the image store stay.
func (s *installerScratch) current(ctx context.Context) (doctor.ScratchState, docker.ImageDirs) {
	ctx, cancel := context.WithTimeout(ctx, scratchRecheck)
	defer cancel()
	if err := s.refresh(ctx); err != nil {
		s.logger.Warn("installer scratch not checked again", "error", err.Error())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, s.dirs
}

// budget is the space of writable installers. Their layers are on Docker's
// storage, which admission guards at the data-root. With the containerd image
// store they are in containerd's directories instead; if those are on other
// filesystems, the budget is reserved and watched there as well.
func (s *installerScratch) budget(disks *diskAdmissions) *server.Scratch {
	b := &server.Scratch{Limit: s.config.InstallerScratch, Reserve: s.config.DiskReserve, LayerBytes: s.docker.LayerBytes}
	b.Storage = func(ctx context.Context) (server.ScratchStorage, error) {
		store, dirs, err := s.images.find(ctx)
		if err != nil {
			return server.ScratchStorage{}, err
		}
		s.mu.Lock()
		st := server.ScratchStorage{Kernel: s.kernel(s.support, store)}
		s.mu.Unlock()
		for _, dir := range filesystems(append([]string{s.images.dataRoot}, dirs.Layers...)) {
			st.Disks = append(st.Disks, server.ScratchDisk{Admission: disks.For(dir), Free: func(context.Context) (server.ScratchSpace, error) { return scratchSpace(dir) }})
		}
		return st, nil
	}
	return b
}
