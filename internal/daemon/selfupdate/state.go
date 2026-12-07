package selfupdate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/release"
)

// File and directory names inside the update directory (SPEC-0012 D16,
// D38(8)): the run state, the reconnect marker, the daemon's own channel
// index state, the staging and the cache directory.
const (
	DefaultDir     = "/var/lib/halvod"
	StateName      = "update-state.json"
	ReconnectName  = "update-reconnect.json"
	IndexStateName = "update-index-state.json"
	stagingName    = "staging"
	cacheName      = "cache"

	maxStateBytes = 64 << 10
	maxSigsBytes  = 16 << 10
	// KeepCached is how many verified packages stay in the cache.
	KeepCached = 3
)

// RunState is update-state.json: the last run of this node.
type RunState struct {
	Schema      int    `json:"schema"`
	RunID       string `json:"run_id"`
	CommandID   string `json:"command_id"`
	Version     string `json:"version"`
	Channel     string `json:"channel"`
	FromVersion string `json:"from_version"`
	// Phase is the UpdatePhase name of the phase reached.
	Phase string `json:"phase"`
	// Done is set once the run has a result; Code is empty on success.
	Done        bool   `json:"done"`
	Code        string `json:"code,omitempty"`
	FailedPhase string `json:"failed_phase,omitempty"`
	Detail      string `json:"detail,omitempty"`
	// InstalledVersion is the version installed after the run.
	InstalledVersion string    `json:"installed_version,omitempty"`
	BytesDone        uint64    `json:"bytes_done"`
	BytesTotal       uint64    `json:"bytes_total"`
	StartedAt        time.Time `json:"started_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	// The plan the updater executes, set when the run is staged.
	Artifact       string    `json:"artifact,omitempty"`
	Updater        string    `json:"updater,omitempty"`
	Previous       string    `json:"previous,omitempty"`
	DaemonArgs     []string  `json:"daemon_args,omitempty"`
	CheckTimeout   Duration  `json:"check_timeout,omitempty"`
	CheckDeadline  time.Time `json:"check_deadline,omitzero"`
	RestartedAt    time.Time `json:"restarted_at,omitzero"`
	PackageChanged bool      `json:"package_changed,omitempty"`
	// Resumes counts the takeovers of an interrupted swap (review M2).
	Resumes int `json:"resumes,omitempty"`
	// UpdaterSHA256 is the hash of the copied updater (review L1).
	UpdaterSHA256 string `json:"updater_sha256,omitempty"`
	// TASK-0291: Prestaged is set when the run installed the pre-staged
	// package; FetchedAt (package on disk), InstalledAt (dpkg done) and
	// ReadyAt (reconnected and doctor passed, the stability watch starts)
	// time the run for the operator's timeline.
	Prestaged   bool      `json:"prestaged,omitempty"`
	FetchedAt   time.Time `json:"fetched_at,omitzero"`
	InstalledAt time.Time `json:"installed_at,omitzero"`
	ReadyAt     time.Time `json:"ready_at,omitzero"`
}

// Duration is a time.Duration stored as a Go duration string.
type Duration time.Duration

// MarshalJSON implements json.Marshaler.
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// phase returns the UpdatePhase of the state.
func (s *RunState) phase() daemonv1.UpdatePhase {
	return daemonv1.UpdatePhase(daemonv1.UpdatePhase_value[s.Phase])
}

func (s *RunState) setPhase(p daemonv1.UpdatePhase) { s.Phase = p.String() }

// Reconnect is update-reconnect.json: the daemon writes it after an
// authenticated Hello while a run is open and refreshes it every
// HeartbeatInterval while it stays connected; the updater judges the new
// daemon by it until its stable window after the reconnect ends.
type Reconnect struct {
	RunID   string    `json:"run_id"`
	Version string    `json:"version"`
	At      time.Time `json:"at"`
	// Seen is the last heartbeat of a connected daemon; PID its process.
	Seen time.Time `json:"seen"`
	PID  int       `json:"pid"`
}

// Dir is the root-only update directory and its staging and cache
// subdirectories. Every file is created relative to a directory fd (os.Root)
// with O_EXCL, so no name is followed out of the directory (SPEC-0012 D29).
type Dir struct {
	path    string
	root    *os.Root
	staging *os.Root
	cache   *os.Root
}

// OpenDir opens (and creates) the update directory at path: owned by the
// effective user (root in production), mode 0700, never a symlink; the same
// for staging/ and cache/.
func OpenDir(path string) (*Dir, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("selfupdate: the update directory must be a clean absolute path")
	}
	if err := ensurePrivateDir(path, os.Mkdir); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	d := &Dir{path: path, root: root}
	for _, sub := range []struct {
		name string
		dst  **os.Root
	}{{stagingName, &d.staging}, {cacheName, &d.cache}} {
		if err = ensurePrivateDir(sub.name, func(name string, perm os.FileMode) error { return root.Mkdir(name, perm) }, root); err != nil {
			d.Close()
			return nil, err
		}
		if *sub.dst, err = root.OpenRoot(sub.name); err != nil {
			d.Close()
			return nil, err
		}
	}
	return d, nil
}

// ensurePrivateDir creates name 0700 if it is missing and checks that it is
// a directory (not a symlink) owned by the effective user without group or
// other permissions; an own directory with wider permissions is narrowed.
func ensurePrivateDir(name string, mkdir func(string, os.FileMode) error, in ...*os.Root) error {
	lstat, chmod := os.Lstat, os.Chmod
	if len(in) == 1 {
		lstat, chmod = in[0].Lstat, in[0].Chmod
	}
	if err := mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("selfupdate: create %s: %w", name, err)
	}
	fi, err := lstat(name)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("selfupdate: %s is not a directory", name)
	}
	if !ownedByMe(fi) {
		return fmt.Errorf("selfupdate: %s is not owned by the daemon user", name)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err = chmod(name, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the directory fds.
func (d *Dir) Close() {
	for _, r := range []*os.Root{d.cache, d.staging, d.root} {
		if r != nil {
			_ = r.Close()
		}
	}
}

// Path is the update directory.
func (d *Dir) Path() string { return d.path }

// StagingPath is the absolute path of a staged file (for dpkg -i and
// systemd-run, both inside the root-only 0700 directory, D39).
func (d *Dir) StagingPath(name string) string { return filepath.Join(d.path, stagingName, name) }

func (d *Dir) cachePath(name string) string { return filepath.Join(d.path, cacheName, name) }

// IndexState returns the daemon's own channel index state (D38(8), D38(11)).
func (d *Dir) IndexState() (*release.StateFile, error) {
	return release.NewStateFile(d.root, IndexStateName)
}

// Load reads update-state.json; nil without a run.
func (d *Dir) Load() (*RunState, error) {
	var s RunState
	ok, err := readJSON(d.root, StateName, maxStateBytes, &s)
	if err != nil || !ok {
		return nil, err
	}
	if s.Schema != 1 || s.RunID == "" || s.CommandID == "" {
		return nil, errors.New("selfupdate: invalid update state")
	}
	return &s, nil
}

// Save replaces update-state.json atomically.
func (d *Dir) Save(s *RunState) error {
	s.Schema = 1
	return writeJSON(d.root, StateName, s)
}

// LoadReconnect reads the reconnect marker; nil without one.
func (d *Dir) LoadReconnect() (*Reconnect, error) {
	var r Reconnect
	ok, err := readJSON(d.root, ReconnectName, 4<<10, &r)
	if err != nil || !ok {
		return nil, err
	}
	return &r, nil
}

// SaveReconnect replaces the reconnect marker atomically.
func (d *Dir) SaveReconnect(r *Reconnect) error { return writeJSON(d.root, ReconnectName, r) }

// readJSON reads a regular file of at most limit bytes strictly (unknown
// fields refused); ok is false if it does not exist.
func readJSON(dir *os.Root, name string, limit int64, v any) (bool, error) {
	data, err := readRegular(dir, name, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err = dec.Decode(v); err != nil {
		return false, fmt.Errorf("selfupdate: %s: %w", name, err)
	}
	if dec.More() {
		return false, fmt.Errorf("selfupdate: %s: trailing data", name)
	}
	return true, nil
}

// readRegular reads a regular file (never a symlink) of at most limit bytes.
func readRegular(dir *os.Root, name string, limit int64) ([]byte, error) {
	fi, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("selfupdate: %s is not a regular file", name)
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("selfupdate: %s exceeds %d bytes", name, limit)
	}
	return data, nil
}

func writeJSON(dir *os.Root, name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeAtomic(dir, name, data, 0o600)
}

// writeAtomic replaces name in dir (internal/shared/atomicfile).
func writeAtomic(dir *os.Root, name string, data []byte, perm os.FileMode) error {
	return atomicfile.Write(dir, name, data, perm)
}

func syncDir(dir *os.Root) error {
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// createExcl creates a new file name in dir (O_EXCL, never through a
// symlink), replacing a leftover regular file of an earlier attempt.
func createExcl(dir *os.Root, name string, perm os.FileMode) (*os.File, error) {
	if fi, err := dir.Lstat(name); err == nil {
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("selfupdate: %s is not a regular file", name)
		}
		if err = dir.Remove(name); err != nil {
			return nil, err
		}
	}
	return dir.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL|oNoFollow, perm)
}

// clearStaging removes every staged file of earlier runs except keep.
func (d *Dir) clearStaging(keep ...string) {
	f, err := d.staging.Open(".")
	if err != nil {
		return
	}
	names, _ := f.Readdirnames(-1)
	_ = f.Close()
	for _, n := range names {
		if !containsString(keep, n) {
			_ = d.staging.RemoveAll(n)
		}
	}
}

func containsString(list []string, s string) bool { return slices.Contains(list, s) }

// pruneCache keeps the newest KeepCached packages (by modification time) and
// always keep.
func (d *Dir) pruneCache(keep ...string) {
	f, err := d.cache.Open(".")
	if err != nil {
		return
	}
	entries, _ := f.ReadDir(-1)
	_ = f.Close()
	type pkg struct {
		version string
		mod     time.Time
	}
	var pkgs []pkg
	for _, e := range entries {
		v, ok := strings.CutSuffix(e.Name(), ".deb")
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		pkgs = append(pkgs, pkg{v, info.ModTime()})
	}
	slices.SortFunc(pkgs, func(a, b pkg) int { return b.mod.Compare(a.mod) })
	kept := 0
	for _, p := range pkgs {
		if containsString(keep, p.version) || kept < KeepCached {
			if !containsString(keep, p.version) {
				kept++
			}
			continue
		}
		for _, n := range []string{p.version + ".deb", p.version + ".manifest.json", p.version + ".manifest.json.sigs"} {
			_ = d.cache.Remove(n)
		}
	}
}
