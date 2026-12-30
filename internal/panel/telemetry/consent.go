package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/atomicfile"
)

// consentFile holds the instance ID of the current consent in Service.StateDir.
// A database dump does not contain it, and every Enable draws a new ID: a
// restored dump from a time when telemetry was on never fits the file, neither
// on the same host nor on another one (SPEC-0010 OI-1).
const consentFile = "telemetry-consent"

const maxConsentBytes = 64

var errNoStateDir = errors.New("telemetry: no state directory")

func (s *Service) consentPath() (string, error) {
	if s.StateDir == "" {
		return "", errNoStateDir
	}
	return filepath.Join(s.StateDir, consentFile), nil
}

// consented reports whether the file names the instance ID id. A file that is
// missing or cannot be read is no consent; err says why it cannot be read.
func (s *Service) consented(id string) (bool, error) {
	path, err := s.consentPath()
	if err != nil {
		return false, err
	}
	f, err := os.Open(path) //nolint:gosec // a fixed name in the panel's own directory
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxConsentBytes))
	return err == nil && id != "" && string(raw) == id+"\n", err
}

func (s *Service) writeConsent(id string) error {
	path, err := s.consentPath()
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(path, []byte(id+"\n"), atomicfile.Options{Perm: 0o600, MkdirPerm: 0o700}); err != nil {
		return fmt.Errorf("telemetry: store the consent: %w", err)
	}
	return nil
}

// removeConsent removes the file for good, also across a power loss.
func (s *Service) removeConsent() error {
	if s.StateDir == "" {
		return nil // there never was a file
	}
	if err := os.Remove(filepath.Join(s.StateDir, consentFile)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("telemetry: remove the consent: %w", err)
	}
	dir, err := os.Open(s.StateDir)
	if err != nil {
		return fmt.Errorf("telemetry: remove the consent: %w", err)
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return fmt.Errorf("telemetry: remove the consent: %w", err)
	}
	return nil
}

// lock serializes everything that changes the state or reads it together with
// the file, until the transaction ends.
func lock(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('telemetry.state', 0))`); err != nil {
		return fmt.Errorf("telemetry: lock: %w", err)
	}
	return nil
}

// state reports whether the database says that telemetry is on, by its setting
// or its instance ID, and whether the consent on this host fits.
func (s *Service) state(ctx context.Context, q db.DBTX) (on, fits bool, err error) {
	if on, err = s.Settings.Bool(ctx, q, gensettings.IntegrationsTelemetryEnabled); err != nil {
		return false, false, err
	}
	var id string
	err = q.QueryRow(ctx, `SELECT coalesce(instance_id::text, '') FROM platform.telemetry`).Scan(&id)
	if err != nil && !db.IsNoRows(err) {
		return false, false, fmt.Errorf("telemetry: state: %w", err)
	}
	if !on && id == "" {
		return false, false, nil
	}
	fits, err = s.consented(id)
	if err != nil {
		s.Logger.WarnContext(ctx, "The consent to telemetry cannot be read", "directory", s.StateDir, "error", err)
	}
	return true, fits, nil
}

var errFits = errors.New("telemetry: the state fits")

// Settle makes the state one: it turns telemetry off when the database says it
// is on and the consent on this host does not fit, for example after the
// restore of an older dump, and it removes a consent that is left while
// telemetry is off, because an older dump could fit it. serve calls it at the
// start and every Send before anything else, so that it is shown as off and
// logged once.
func (s *Service) Settle(ctx context.Context) error { return s.settle(ctx, slog.LevelWarn) }

// settle is Settle with the level of the message about a consent that cannot be
// removed: every look tries it again.
func (s *Service) settle(ctx context.Context, level slog.Level) error {
	on, fits, err := s.state(ctx, s.Pool)
	if err != nil || on && fits {
		return err
	}
	if !on {
		return s.tidy(ctx, level)
	}
	// Again under the lock, before anything changes: an Enable may just have
	// finished.
	err = s.change(ctx, authz.Subject{}, false, func(tx pgx.Tx) error {
		if on, fits, err := s.state(ctx, tx); err != nil || !on || fits {
			return errors.Join(err, errFits)
		}
		return nil
	}, func(tx pgx.Tx) (bool, error) {
		// A file with another ID goes too: off means that no dump fits.
		if err := s.removeConsent(); err != nil {
			s.unwritable(ctx, slog.LevelWarn, err)
		}
		return true, s.clear(ctx, tx)
	})
	if errors.Is(err, errFits) {
		return nil
	}
	if err != nil {
		return err
	}
	s.Logger.WarnContext(ctx, "Telemetry was on in the database, but nobody turned it on for this state of the panel, for example because an older database was restored. It is off now")
	return nil
}

// tidy removes a consent that is left while telemetry is off, for example
// because the state directory could not be written when it was turned off.
func (s *Service) tidy(ctx context.Context, level slog.Level) error {
	if s.StateDir == "" {
		return nil // there never was a file
	}
	if _, err := os.Lstat(filepath.Join(s.StateDir, consentFile)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lock(ctx, tx); err != nil {
			return err
		}
		if on, _, err := s.state(ctx, tx); err != nil || on {
			return err
		}
		if err := s.removeConsent(); err != nil {
			s.unwritable(ctx, level, err)
		}
		return nil
	})
}

// unwritable logs that the consent cannot be stored or removed. The answer to
// the admin is only an internal error, so the log names the directory.
func (s *Service) unwritable(ctx context.Context, level slog.Level, err error) {
	s.Logger.Log(ctx, level, "The panel cannot write the consent to telemetry in its state directory. Telemetry cannot be turned on until it can, and a consent that is left there may fit an older database", "directory", s.StateDir, "error", err)
}
