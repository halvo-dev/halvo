// Package layout owns the per-server directory layout of SPEC-0003 D50 inside
// a server's data volume (SPEC-0002):
//
//	<servers-dir>/<id>/data      the tenant tree: bind-mounted into the
//	                             container and opened as the fs root
//	<servers-dir>/<id>/recovery  the private recovery area (D44): owned by
//	                             the daemon, mode 0700, never mounted
//
// Both live on the volume's filesystem, so recovery-area entries count
// against the server's capacity. A volume created by an earlier daemon (the
// tenant tree at the volume root) is migrated by moving every top-level entry
// into data/ through a journaled, idempotent sequence, and only while no
// container has the volume root mounted. The package never creates, mounts
// or formats the volume itself (SPEC-0002 owns that, D31); it calls the
// volume manager and works inside its mountpoint with os.Root, which never
// follows a symlink out of the mountpoint (S-12).
package layout

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Directory names inside the volume (D50).
const (
	DataName     = "data"
	RecoveryName = "recovery"
	// lostFound is ext4 metadata at the volume root; it stays there.
	lostFound = "lost+found"
	// DataMode is the mode of the tenant tree root (SPEC-0002 § Behavior 9).
	DataMode = 0o750
)

// ErrInUse is returned when a volume still has the legacy layout and a
// container of the server (any role) exists: the migration waits for the
// next quiescent point, such as the server's next start after its old
// container is removed (the File API answers server_not_ready meanwhile).
var ErrInUse = errors.New("layout: legacy volume in use by a running container")

// ErrLayout matches a layout that fails its checks (fail closed).
var ErrLayout = errors.New("layout: data directory layout invalid")

// Volumes is the SPEC-0002 volume manager (internal/daemon/volume).
type Volumes interface {
	Create(ctx context.Context, id string, size int64, ready func() error) error
	Remount(ctx context.Context, id string, size int64) error
	Mountpoint(id string) string
}

// Journal is the durable layout journal (internal/daemon/store).
type Journal interface {
	Layout(ctx context.Context, serverID string) (state, staging string, err error)
	SetLayout(ctx context.Context, serverID, state, staging string) error
}

// Manager wraps the volume manager: after Create and Remount it applies the
// D50 layout, and DataDir/RecoveryDir name the two directories.
type Manager struct {
	Volumes Volumes
	Journal Journal
	// Owner is the effective host IDs of the container user (idmap); the
	// data directory gets it with DataMode.
	Owner idmap.IDs
	// InUse reports whether any container of the server exists, of any
	// role (server, installer, fixup), running or not: each may have the
	// legacy volume root mounted. The migration then waits for the next
	// quiescent point (review S2).
	InUse  func(ctx context.Context, id string) (bool, error)
	Logger *slog.Logger
	// Hook injects crashes between migration steps in tests.
	Hook func(step string) error

	mu    sync.Mutex
	locks map[string]*sync.Mutex
	done  map[string]bool
}

func (m *Manager) logger() *slog.Logger {
	if m.Logger == nil {
		return slog.Default()
	}
	return m.Logger
}

func (m *Manager) lock(id string) func() {
	m.mu.Lock()
	if m.locks == nil {
		m.locks = map[string]*sync.Mutex{}
	}
	l := m.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		m.locks[id] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (m *Manager) hook(step string) error {
	if m.Hook != nil {
		return m.Hook(step)
	}
	return nil
}

// DataPath and RecoveryPath are the two directories of a server.
func (m *Manager) DataPath(id string) string {
	return filepath.Join(m.Volumes.Mountpoint(id), DataName)
}
func (m *Manager) RecoveryPath(id string) string {
	return filepath.Join(m.Volumes.Mountpoint(id), RecoveryName)
}

// Create creates the volume (SPEC-0002, idempotent) and applies the layout
// before any container can mount it.
func (m *Manager) Create(ctx context.Context, id string, size int64, ready func() error) error {
	if err := m.Volumes.Create(ctx, id, size, ready); err != nil {
		return err
	}
	unlock := m.lock(id)
	defer unlock()
	return m.apply(ctx, id, false)
}

// Remount runs SPEC-0002's startup check and then completes or starts the
// layout, unless a running container still has a legacy root mounted.
func (m *Manager) Remount(ctx context.Context, id string, size int64) error {
	if err := m.Volumes.Remount(ctx, id, size); err != nil {
		return err
	}
	unlock := m.lock(id)
	defer unlock()
	if err := m.apply(ctx, id, true); err != nil && !errors.Is(err, ErrInUse) {
		return err
	}
	return nil
}

// Mountpoint is the volume path that containers mount: the data directory
// once the layout is applied, the legacy volume root before.
func (m *Manager) Mountpoint(id string) string {
	m.mu.Lock()
	done := m.done[id]
	m.mu.Unlock()
	if done {
		return m.DataPath(id)
	}
	return m.Volumes.Mountpoint(id)
}

// DataDir applies the layout if possible and returns the directory a new
// container mounts (the server's start path calls it after removing the old
// container, so a legacy volume migrates exactly then).
func (m *Manager) DataDir(ctx context.Context, id string) (string, error) {
	unlock := m.lock(id)
	defer unlock()
	if err := m.apply(ctx, id, true); err != nil {
		if errors.Is(err, ErrInUse) {
			return m.Volumes.Mountpoint(id), nil
		}
		return "", err
	}
	return m.DataPath(id), nil
}

// Ensure applies the layout for the root registry; a legacy volume mounted
// by a running container is ErrInUse.
func (m *Manager) Ensure(ctx context.Context, id string) error {
	unlock := m.lock(id)
	defer unlock()
	return m.apply(ctx, id, true)
}

// Done reports whether the layout of id is applied (cached).
func (m *Manager) Done(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.done[id]
}

// apply brings the volume of id to the D50 layout; the caller holds the
// server's lock. checkInUse refuses to start or resume a migration while
// any container of the server exists.
//
// Journal states: "" (legacy or fresh) → moving (staging name recorded
// before it is created) → filling (staging identity recorded) → done. Every
// step is idempotent; a crash resumes at the recorded state.
func (m *Manager) apply(ctx context.Context, id string, checkInUse bool) error {
	state, staging, err := m.Journal.Layout(ctx, id)
	if err != nil {
		return err
	}
	mp := m.Volumes.Mountpoint(id)
	if state == store.LayoutDone {
		if err = m.verify(mp); err != nil {
			return err
		}
		m.markDone(id)
		return nil
	}
	if checkInUse && m.InUse != nil {
		used, e := m.InUse(ctx, id)
		if e != nil {
			return e
		}
		if used {
			return ErrInUse
		}
	}
	root, err := os.OpenRoot(mp)
	if err != nil {
		return fmt.Errorf("%w: volume root: %w", ErrLayout, err)
	}
	defer func() { _ = root.Close() }()
	if state == "" {
		staging = ".halvo-layout-" + randomHex()
		if err = m.Journal.SetLayout(ctx, id, store.LayoutMoving, staging); err != nil {
			return err
		}
		state = store.LayoutMoving
	}
	name, identity, _ := strings.Cut(staging, ":")
	if state == store.LayoutMoving {
		if err = m.hook("mkdir"); err != nil {
			return err
		}
		if err = root.Mkdir(name, 0o700); err != nil && !errors.Is(err, iofs.ErrExist) {
			return fmt.Errorf("%w: staging: %w", ErrLayout, err)
		}
		st, e := lstat(root, name)
		if e != nil || !st.IsDir() {
			return fmt.Errorf("%w: staging is not a directory", ErrLayout)
		}
		identity = identityOf(st)
		if err = m.Journal.SetLayout(ctx, id, "filling", name+":"+identity); err != nil {
			return err
		}
		state = "filling"
	}
	if state != "filling" {
		return fmt.Errorf("%w: unknown journal state", ErrLayout)
	}
	if err = m.hook("fill"); err != nil {
		return err
	}
	st, err := lstat(root, name)
	switch {
	case err == nil:
		if !st.IsDir() || identityOf(st) != identity {
			return fmt.Errorf("%w: staging identity changed", ErrLayout)
		}
		if err = m.fill(root, name); err != nil {
			return err
		}
		if err = m.hook("publish"); err != nil {
			return err
		}
		if err = root.Lchown(name, m.Owner.UID, m.Owner.GID); err != nil {
			return fmt.Errorf("%w: owner: %w", ErrLayout, err)
		}
		if err = root.Chmod(name, DataMode); err != nil {
			return fmt.Errorf("%w: mode: %w", ErrLayout, err)
		}
		if err = root.Rename(name, DataName); err != nil {
			return fmt.Errorf("%w: publish: %w", ErrLayout, err)
		}
	case errors.Is(err, iofs.ErrNotExist):
		// Published before a crash: data must be the recorded directory.
		data, e := lstat(root, DataName)
		if e != nil || !data.IsDir() || identityOf(data) != identity {
			return fmt.Errorf("%w: staging missing and data is not the recorded directory", ErrLayout)
		}
	default:
		return fmt.Errorf("%w: staging: %w", ErrLayout, err)
	}
	if err = m.hook("recovery"); err != nil {
		return err
	}
	if err = ensureRecovery(root); err != nil {
		return err
	}
	if err = syncDir(mp); err != nil {
		return fmt.Errorf("%w: sync: %w", ErrLayout, err)
	}
	if err = m.Journal.SetLayout(ctx, id, store.LayoutDone, ""); err != nil {
		return err
	}
	m.logger().Info("server data directory layout applied", "server_id", id)
	m.markDone(id)
	return nil
}

func (m *Manager) markDone(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.done == nil {
		m.done = map[string]bool{}
	}
	m.done[id] = true
}

// fill moves every top-level entry except the staging directory and
// lost+found into staging (a rename never follows the moved entry). The
// directory is re-read after each batch, since renames during a listing may
// hide entries.
func (m *Manager) fill(root *os.Root, staging string) error {
	for {
		dir, err := root.Open(".")
		if err != nil {
			return fmt.Errorf("%w: list: %w", ErrLayout, err)
		}
		names, err := dir.Readdirnames(256)
		_ = dir.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("%w: list: %w", ErrLayout, err)
		}
		moved := 0
		for _, n := range names {
			if n == staging || n == lostFound {
				continue
			}
			if e := root.Rename(n, staging+"/"+n); e != nil {
				return fmt.Errorf("%w: move: %w", ErrLayout, e)
			}
			moved++
		}
		if moved == 0 {
			return nil
		}
	}
}

// ensureRecovery creates recovery/ (0700, the daemon's owner) or checks it.
func ensureRecovery(root *os.Root) error {
	if err := root.Mkdir(RecoveryName, 0o700); err != nil && !errors.Is(err, iofs.ErrExist) {
		return fmt.Errorf("%w: recovery: %w", ErrLayout, err)
	}
	st, err := lstat(root, RecoveryName)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("%w: recovery is not a directory", ErrLayout)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("%w: recovery has a foreign owner", ErrLayout)
	}
	if st.Mode().Perm() != 0o700 {
		if err = root.Chmod(RecoveryName, 0o700); err != nil {
			return fmt.Errorf("%w: recovery mode: %w", ErrLayout, err)
		}
	}
	return nil
}

// verify checks an applied layout: data is a directory, recovery exists
// (recreated if missing) with the daemon's owner and 0700.
func (m *Manager) verify(mp string) error {
	root, err := os.OpenRoot(mp)
	if err != nil {
		return fmt.Errorf("%w: volume root: %w", ErrLayout, err)
	}
	defer func() { _ = root.Close() }()
	st, err := lstat(root, DataName)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("%w: data is not a directory", ErrLayout)
	}
	// The tenant tree root belongs to the container user with DataMode; a
	// wrong owner or mode (for example after a migration, SPEC-0004 § 4)
	// is repaired, never following a link (Lstat above: a directory).
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && (int(sys.Uid) != m.Owner.UID || int(sys.Gid) != m.Owner.GID) {
		if err = root.Lchown(DataName, m.Owner.UID, m.Owner.GID); err != nil {
			return fmt.Errorf("%w: data owner: %w", ErrLayout, err)
		}
		m.logger().Warn("data directory owner repaired")
	}
	if st.Mode().Perm() != DataMode {
		if err = root.Chmod(DataName, DataMode); err != nil {
			return fmt.Errorf("%w: data mode: %w", ErrLayout, err)
		}
	}
	return ensureRecovery(root)
}

func lstat(root *os.Root, name string) (iofs.FileInfo, error) { return root.Lstat(name) }

func identityOf(st iofs.FileInfo) string {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return strconv.FormatUint(uint64(sys.Dev), 10) + "-" + strconv.FormatUint(sys.Ino, 10) //nolint:gosec,unconvert,nolintlint // Dev is int32 on darwin
}

func randomHex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func syncDir(dir string) error {
	f, err := os.Open(dir) //nolint:gosec // the trusted volume mountpoint
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}
