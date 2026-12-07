package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/atomicfile"
	"github.com/halvo/halvo/internal/shared/recovery"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Node-local panel profiles, SPEC-0006 D122 (TASK-0415). The panel sends an
// encrypted profile (D116) in contiguous chunks; the daemon stages them in
// <backups-dir>/.halvo-profile/.partial-<name>.<total>.<sha256>, verifies the
// whole file and publishes it atomically. The daemon never deletes a
// published profile except on RemoveProfileFile; it discards only its own
// stale or superseded partials.
const (
	// ProfileChunkMax bounds one chunk's data.
	ProfileChunkMax = 768 << 10
	// ProfilePartialMaxAge discards a partial nobody continued.
	ProfilePartialMaxAge = time.Hour
	// profileCommandWindow bounds a profile command's expires_at.
	profileCommandWindow = 10 * time.Minute
	// profileAction is the dispatch slot of every profile command.
	profileAction = "backup-management"
	profileSlot   = "halvo-profile"
	partialPrefix = ".partial-"
)

func isProfileCommand(c *daemonv1.Command) bool {
	return c.GetWriteProfileChunk() != nil || c.GetRemoveProfileFile() != nil
}

// validateProfile checks D122's wire rules without touching the disk.
func validateProfile(c *daemonv1.Command) error {
	switch v := c.GetAction().(type) {
	case *daemonv1.Command_WriteProfileChunk:
		x := v.WriteProfileChunk
		n := uint64(len(x.GetData()))
		if _, _, ok := recovery.ParseProfileName(x.GetName()); !ok || n == 0 || n > ProfileChunkMax ||
			x.GetTotalSize() == 0 || x.GetTotalSize() > recovery.MaxProfileFileBytes ||
			x.GetOffset() > x.GetTotalSize() || n > x.GetTotalSize()-x.GetOffset() || len(x.GetSha256()) != sha256.Size {
			return invalid()
		}
	case *daemonv1.Command_RemoveProfileFile:
		if _, _, ok := recovery.ParseProfileName(v.RemoveProfileFile.GetName()); !ok {
			return invalid()
		}
	default:
		return invalid()
	}
	return nil
}

// submitProfile executes one profile command synchronously and returns its
// result; it has no journal because every command is idempotent (D122).
func (s *Service) submitProfile(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	if err := validateProfile(c); err != nil {
		return nil, err
	}
	now := time.Now()
	deadline := c.GetExpiresAt().AsTime()
	if !deadline.After(now) || deadline.After(now.Add(profileCommandWindow)) {
		return nil, invalid()
	}
	s.profileMu.Lock()
	defer s.profileMu.Unlock()
	var err error
	switch v := c.GetAction().(type) {
	case *daemonv1.Command_WriteProfileChunk:
		err = s.writeProfileChunk(ctx, v.WriteProfileChunk, now)
	case *daemonv1.Command_RemoveProfileFile:
		err = s.root.Remove(path.Join(recovery.ProfileDir, v.RemoveProfileFile.GetName()))
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	if err != nil {
		var f runtime.Failure
		if !errors.As(err, &f) {
			err = runtime.Failure("backup_failed")
		}
		return nil, err
	}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: &daemonv1.CommandResult{
		CommandId: c.GetCommandId(), Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: timestamppb.Now()}}}, nil
}

func partialName(x *daemonv1.WriteProfileChunk) string {
	return partialPrefix + x.GetName() + "." + strconv.FormatUint(x.GetTotalSize(), 10) + "." + hex.EncodeToString(x.GetSha256())
}

// readProfile reads a published or staged file of at most 12 MiB.
func (s *Service) readProfile(name string) ([]byte, error) {
	f, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, recovery.MaxProfileFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > recovery.MaxProfileFileBytes {
		return nil, invalid()
	}
	return b, nil
}

// sweepPartials discards partials of name that do not match keep, and every
// partial older than ProfilePartialMaxAge. Published files are never touched.
func (s *Service) sweepPartials(name, keep string, now time.Time) error {
	dir, err := s.root.Open(recovery.ProfileDir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	for {
		entries, e := dir.ReadDir(256)
		for _, entry := range entries {
			n := entry.Name()
			if !strings.HasPrefix(n, partialPrefix) {
				continue
			}
			superseded := strings.HasPrefix(n, partialPrefix+name+".") && n != keep
			if superseded || s.partialStale(n, now) {
				if err := s.root.Remove(path.Join(recovery.ProfileDir, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
		}
		if errors.Is(e, io.EOF) || len(entries) == 0 {
			return nil
		}
		if e != nil {
			return e
		}
	}
}

func (s *Service) partialStale(n string, now time.Time) bool {
	st, err := s.root.Lstat(path.Join(recovery.ProfileDir, n))
	return err == nil && now.Sub(st.ModTime()) > ProfilePartialMaxAge
}

func (s *Service) writeProfileChunk(ctx context.Context, x *daemonv1.WriteProfileChunk, now time.Time) error {
	if err := s.root.Mkdir(recovery.ProfileDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	published := path.Join(recovery.ProfileDir, x.GetName())
	// A resend after a lost result: the published file already has exactly
	// these bytes.
	if old, err := s.readProfile(published); err == nil {
		sum := sha256.Sum256(old)
		if uint64(len(old)) == x.GetTotalSize() && bytes.Equal(sum[:], x.GetSha256()) {
			return nil
		}
		return runtime.Failure("backup_failed")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	partial := partialName(x)
	if err := s.sweepPartials(x.GetName(), partial, now); err != nil {
		return err
	}
	staged := path.Join(recovery.ProfileDir, partial)
	flags := os.O_WRONLY | os.O_APPEND
	if x.GetOffset() == 0 {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	} else {
		// Not contiguous, or the partial was discarded: the panel restarts
		// from offset 0.
		st, err := s.root.Lstat(staged)
		if err != nil || !st.Mode().IsRegular() {
			return invalid()
		}
		size := st.Size()
		if size < 0 || size > recovery.MaxProfileFileBytes || uint64(size) != x.GetOffset() {
			return invalid()
		}
	}
	release, err := s.admitProfile(ctx, uint64(len(x.GetData())))
	if err != nil {
		return err
	}
	defer release()
	f, err := s.root.OpenFile(staged, flags, 0o600)
	if err != nil {
		return err
	}
	n, err := f.Write(x.GetData())
	s.chargeProfile(n)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if x.GetOffset()+uint64(len(x.GetData())) < x.GetTotalSize() {
		return nil
	}
	data, err := s.readProfile(staged)
	defer func() { _ = s.root.Remove(staged) }()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if uint64(len(data)) != x.GetTotalSize() || !bytes.Equal(sum[:], x.GetSha256()) {
		return invalid()
	}
	var file recovery.ProfileFile
	if json.Unmarshal(data, &file) != nil {
		return invalid()
	}
	if name, err := file.Name(); err != nil || name != x.GetName() {
		return invalid()
	}
	release2, err := s.admitProfile(ctx, uint64(len(data)))
	if err != nil {
		return err
	}
	defer release2()
	// The published copy exists next to the partial until it is removed;
	// both stay charged until the next measurement.
	s.chargeProfile(len(data))
	return atomicfile.Write(s.root, published, data, 0o600)
}

// chargeProfile records n written profile bytes against the cached usage.
func (s *Service) chargeProfile(n int) {
	if n <= 0 {
		return
	}
	s.mu.Lock()
	s.profileCommitted += uint64(n)
	s.mu.Unlock()
}

// admitProfile reserves growth bytes below the backups directory's budget
// and the node's disk reserve before a profile write (S-06). Profiles live
// outside every repository, so no repository quota is provisioned.
func (s *Service) admitProfile(ctx context.Context, growth uint64) (func(), error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	// A full tree walk can take longer than a command's 3 s admission
	// window; the usage measured for the last report (≤ 1 min old) bounds
	// the directory budget, and the disk reserve ledger bounds the disk.
	s.mu.Lock()
	u := s.usage
	s.mu.Unlock()
	if u == nil {
		// After a restart nothing is cached: the walk counts the partials
		// and profiles already on disk.
		var err error
		if u, err = s.Measure(ctx); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	unmeasured := s.profileCommitted - s.profileMeasured
	s.mu.Unlock()
	used := u.UsedBytes + unmeasured
	if used < u.UsedBytes || used >= u.MaxBytes || s.reserved > u.MaxBytes-used || growth > u.MaxBytes-used-s.reserved || growth > math.MaxInt64 {
		return nil, runtime.Failure("backup_storage_limit")
	}
	if s.o.Ledger == nil {
		return nil, runtime.Failure("disk_reserve_exceeded")
	}
	r, err := s.o.Ledger.Reserve(ctx, s.o.BackupsDir, s.o.Reserve, int64(growth))
	if err != nil {
		return nil, runtime.Failure("disk_reserve_exceeded")
	}
	s.reserved += growth
	return func() { s.admission.Lock(); s.reserved -= growth; r.Release(); s.admission.Unlock() }, nil
}
