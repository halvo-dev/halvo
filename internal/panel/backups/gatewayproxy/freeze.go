package gatewayproxy

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/atomicfile"
	"github.com/halvo/halvo/internal/shared/ids"
)

// FreezeDirectory is the sibling directory of budgets.json that holds one
// marker per repository whose node uploads the panel has frozen (T-K01).
//
// The panel verifies a repository before its full-access prune. A node that
// knows the repository password can upload a validly encrypted index listing a
// known blob in a forged pack; restic prune then keeps either copy. The freeze
// makes the verified state the one prune reads: uploads admitted before the
// marker are drained by the panel (Reserved in the state file), uploads after it
// are refused here. The marker holds its own expiry, so a crashed panel never
// freezes a repository beyond its exclusive operation's deadline.
const FreezeDirectory = "frozen"

// FreezePath is the marker of repository below the directory of budgets.json.
func FreezePath(configDirectory, repository string) (string, bool) {
	if !ids.Valid(ids.BackupRepository, repository) || configDirectory == "" {
		return "", false
	}
	return filepath.Join(configDirectory, FreezeDirectory, repository), true
}

// WriteFreeze publishes the marker atomically; until is wall-clock time.
func WriteFreeze(configDirectory, repository string, until time.Time) error {
	path, ok := FreezePath(configDirectory, repository)
	if !ok {
		return errors.New("gatewayproxy: invalid freeze marker")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, []byte(until.UTC().Format(time.RFC3339Nano)), panelFile)
}

// RemoveFreeze ends a freeze; a missing marker is already thawed.
func RemoveFreeze(configDirectory, repository string) error {
	path, ok := FreezePath(configDirectory, repository)
	if !ok {
		return errors.New("gatewayproxy: invalid freeze marker")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// InFlight reads the bytes of repository's admitted, unfinished uploads from
// the proxy's published state file (reservations are persisted before the
// upstream sees a byte). A missing file is a proxy that admitted nothing.
func InFlight(stateFile, repository string) (int64, error) {
	s, err := readJSON[counters](stateFile)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := s.Reserved[repository]
	if n < 0 {
		return 0, errors.New("gatewayproxy: invalid reservation")
	}
	return n, nil
}

// frozen fails closed: an unreadable or malformed marker freezes the
// repository; only an absent or expired marker admits uploads.
func (p *Proxy) frozen(repository string) bool {
	path, ok := FreezePath(filepath.Dir(p.cfg.BudgetsFile), repository)
	if !ok {
		return true
	}
	f, err := os.Open(path) //nolint:gosec // generated repository ID below the operator's configuration directory
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, 64))
	if err != nil {
		return true
	}
	until, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
	if err != nil {
		return true
	}
	now := time.Now()
	if p.cfg.Now != nil {
		now = p.cfg.Now()
	}
	return now.Before(until)
}
