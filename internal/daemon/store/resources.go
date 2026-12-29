package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
)

// SPEC-0004 § Command journal → new store tables: quota projects (D2,
// write-ahead), the last node settings (D48), quota repairs (D61), running
// plans (D73), OOM observations (D19) and loop-volume migrations (D47).
const resourcesSchema = `CREATE TABLE IF NOT EXISTS quota_projects (server_id TEXT PRIMARY KEY, project_id INTEGER NOT NULL UNIQUE, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS node_settings (id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS node_settings_applied (id INTEGER PRIMARY KEY CHECK(id=1), revision TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS quota_repairs (server_id TEXT PRIMARY KEY, deviations TEXT NOT NULL, since INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS running_plans (server_id TEXT PRIMARY KEY, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS oom_observations (server_id TEXT NOT NULL, container_id TEXT NOT NULL, started_at INTEGER NOT NULL, oom_kill_count INTEGER NOT NULL, observed_at INTEGER NOT NULL, PRIMARY KEY (server_id, container_id, started_at, oom_kill_count));
CREATE TABLE IF NOT EXISTS volume_migrations (server_id TEXT PRIMARY KEY, data BLOB NOT NULL);`

func (s *Store) initializeResources(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, resourcesSchema)
	return err
}

// --- quota.Store (D2): rows are committed (synchronous FULL) before return.

// Project returns the project ID recorded for key.
func (s *Store) Project(ctx context.Context, key string) (uint32, bool, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, "SELECT project_id FROM quota_projects WHERE server_id=?", key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil || id < 1 || id > 1<<32-1 {
		return 0, false, errors.Join(err, errors.New("store: invalid project row"))
	}
	return uint32(id), true, nil
}

// Insert records a project ID durably; an existing row for key is an error
// unless it holds the same ID (idempotent resume).
func (s *Store) Insert(ctx context.Context, key string, id uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok, err := s.Project(ctx, key); err != nil || ok {
		if err == nil && old != id {
			err = errors.New("store: project already recorded")
		}
		return err
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO quota_projects VALUES (?,?,?)", key, int64(id), time.Now().Unix())
	return err
}

// Projects lists every recorded project ID.
func (s *Store) Projects(ctx context.Context) (map[string]uint32, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT server_id, project_id FROM quota_projects")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]uint32{}
	for rows.Next() {
		var key string
		var id int64
		if err = rows.Scan(&key, &id); err != nil {
			return nil, err
		}
		if id < 1 || id > 1<<32-1 {
			return nil, errors.New("store: invalid project row")
		}
		out[key] = uint32(id)
	}
	return out, rows.Err()
}

// --- Node settings (D48).

// NodeSettings returns the last received settings, or nil.
func (s *Store) NodeSettings(ctx context.Context) (*daemonv1.NodeSettings, error) {
	return readNodeSettings(ctx, s.db)
}

func readNodeSettings(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (*daemonv1.NodeSettings, error) {
	var b []byte
	err := q.QueryRowContext(ctx, "SELECT data FROM node_settings WHERE id=1").Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out daemonv1.NodeSettings
	if err = proto.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetNodeSettings stores the settings durably.
func (s *Store) SetNodeSettings(ctx context.Context, settings *daemonv1.NodeSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, err := s.NodeSettings(ctx)
	if err != nil {
		return err
	}
	if settings.GetSettingsRevision() < previous.GetSettingsRevision() {
		return nil
	}
	return writeNodeSettings(ctx, s.db, settings)
}

func writeNodeSettings(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, settings *daemonv1.NodeSettings) error {
	b, err := proto.Marshal(settings)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "INSERT INTO node_settings VALUES (1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", b)
	return err
}

// --- Quota repairs (D61).

// QuotaRepairs lists the servers with a pending repair and their deviations.
func (s *Store) QuotaRepairs(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT server_id, deviations FROM quota_repairs")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var id, d string
		if err = rows.Scan(&id, &d); err != nil {
			return nil, err
		}
		out[id] = d
	}
	return out, rows.Err()
}

// SetQuotaRepair records (deviations non-empty) or clears a pending repair.
func (s *Store) SetQuotaRepair(ctx context.Context, serverID, deviations string) error {
	if deviations == "" {
		_, err := s.db.ExecContext(ctx, "DELETE FROM quota_repairs WHERE server_id=?", serverID)
		return err
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO quota_repairs VALUES (?,?,?) ON CONFLICT(server_id) DO UPDATE SET deviations=excluded.deviations", serverID, deviations, time.Now().Unix())
	return err
}

// --- Generic JSON rows (running plans, migrations).

func (s *Store) getJSON(ctx context.Context, table, id string, into any) (bool, error) {
	var b []byte
	err := s.db.QueryRowContext(ctx, "SELECT data FROM "+table+" WHERE server_id=?", id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, into)
}

func (s *Store) putJSON(ctx context.Context, table, id string, value any) error {
	if value == nil {
		_, err := s.db.ExecContext(ctx, "DELETE FROM "+table+" WHERE server_id=?", id) //nolint:gosec // table is a package constant
		return err
	}
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO "+table+" VALUES (?,?) ON CONFLICT(server_id) DO UPDATE SET data=excluded.data", id, b) //nolint:gosec // table is a package constant
	return err
}

func listJSON[T any](ctx context.Context, s *Store, table string) (map[string]*T, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT server_id, data FROM "+table) //nolint:gosec // table is a package constant
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]*T{}
	for rows.Next() {
		var id string
		var b []byte
		if err = rows.Scan(&id, &b); err != nil {
			return nil, err
		}
		v := new(T)
		if err = json.Unmarshal(b, v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// RunningPlan is what one container identity runs with (D73): set at start,
// changed only by UpdateResources, dropped when the container stops.
type RunningPlan struct {
	ContainerID string    `json:"container_id"`
	StartedAt   time.Time `json:"started_at"`
	Generation  uint64    `json:"generation"`
	Dedicated   bool      `json:"dedicated"`
	// Cpuset is the container's CpusetCpus ("" = all; shared containers
	// follow the pool, dedicated ones keep their CPUs).
	Cpuset       string   `json:"cpuset"`
	DedicatedSet []uint32 `json:"dedicated_set,omitempty"`
	NanoCPUs     int64    `json:"nano_cpus"`
	CPUPercent   uint32   `json:"cpu_percent"`
	UnlimitedCPU bool     `json:"unlimited_cpu"`
	Weight       uint64   `json:"weight"`
	// BurstUs is the cpu.max.burst value (0 = none).
	BurstUs     int64 `json:"burst_us"`
	MemoryBytes int64 `json:"memory_bytes"`
	// DiskBytes is the quota in force (-1 = unlimited).
	DiskBytes        int64  `json:"disk_bytes"`
	QuotaGeneration  uint64 `json:"quota_generation"`
	CPUGeneration    uint64 `json:"cpu_generation"`
	MemoryGeneration uint64 `json:"memory_generation"`
	// SkippedMounts are the SPEC-0011 mounts this start refused (D19),
	// kept for the StartOutcome after a daemon restart.
	SkippedMounts []SkippedMount `json:"skipped_mounts,omitempty"`
}

// SkippedMount is one refused mount: its ID and the catalog reason
// (mount_invalid or mount_shares_filesystem).
type SkippedMount struct {
	MountID string `json:"mount_id"`
	Reason  string `json:"reason"`
}

// RunningPlan returns the running plan of a server, or nil.
func (s *Store) RunningPlan(ctx context.Context, id string) (*RunningPlan, error) {
	var p RunningPlan
	ok, err := s.getJSON(ctx, "running_plans", id, &p)
	if err != nil || !ok {
		return nil, err
	}
	return &p, nil
}

// SetRunningPlan stores (or with nil drops) a server's running plan.
func (s *Store) SetRunningPlan(ctx context.Context, id string, p *RunningPlan) error {
	if p == nil {
		return s.putJSON(ctx, "running_plans", id, nil)
	}
	return s.putJSON(ctx, "running_plans", id, p)
}

// RunningPlans lists every stored running plan.
func (s *Store) RunningPlans(ctx context.Context) (map[string]*RunningPlan, error) {
	return listJSON[RunningPlan](ctx, s, "running_plans")
}

// Migration is one loop-volume migration row (§ Behavior 4).
type Migration struct {
	Phase         string    `json:"phase"`
	PhaseDeadline time.Time `json:"phase_deadline,omitzero"`
	Image         string    `json:"image"`
	// Source and staging are daemon paths; identities are "dev-ino".
	Source          string `json:"source,omitempty"`
	Staging         string `json:"staging,omitempty"`
	StagingIdentity string `json:"staging_identity,omitempty"`
	// StagingIntent is journaled before Stage creates the staging
	// directory (TASK-0032 audit F05): an entry found without an identity
	// after it is the daemon's own crash window, not a foreign entry.
	StagingIntent bool      `json:"staging_intent,omitempty"`
	DataIdentity  string    `json:"data_identity,omitempty"`
	Entries       int64     `json:"entries"`
	Skipped       int64     `json:"skipped"`
	BytesTotal    int64     `json:"bytes_total"`
	BytesDone     int64     `json:"bytes_done"`
	Reservation   int64     `json:"reservation"`
	HashSummary   string    `json:"hash_summary,omitempty"`
	ErrorCode     string    `json:"error_code,omitempty"`
	DiskBytes     int64     `json:"disk_bytes"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Migration returns a server's migration row, or nil.
func (s *Store) Migration(ctx context.Context, id string) (*Migration, error) {
	var m Migration
	ok, err := s.getJSON(ctx, "volume_migrations", id, &m)
	if err != nil || !ok {
		return nil, err
	}
	return &m, nil
}

// SetMigration writes a migration row durably (synchronous FULL).
func (s *Store) SetMigration(ctx context.Context, id string, m *Migration) error {
	if m == nil {
		return s.putJSON(ctx, "volume_migrations", id, nil)
	}
	m.UpdatedAt = time.Now().UTC()
	return s.putJSON(ctx, "volume_migrations", id, m)
}

// Migrations lists every migration row.
func (s *Store) Migrations(ctx context.Context) (map[string]*Migration, error) {
	return listJSON[Migration](ctx, s, "volume_migrations")
}

// --- OOM observations (D19).

// RecordOOM records an observed oom_kill count of one container start.
func (s *Store) RecordOOM(ctx context.Context, serverID, containerID string, startedAt time.Time, count uint64) error {
	_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO oom_observations VALUES (?,?,?,?,?)", serverID, containerID, startedAt.UnixNano(), int64(count&(1<<62-1)), time.Now().Unix())
	return err
}

// OOMObserved reports whether an oom_kill increase was recorded for this
// container start.
func (s *Store) OOMObserved(ctx context.Context, serverID, containerID string, startedAt time.Time) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM oom_observations WHERE server_id=? AND container_id=? AND started_at=?", serverID, containerID, startedAt.UnixNano()).Scan(&n)
	return n > 0, err
}

func pruneResources(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM oom_observations WHERE observed_at<?", now.Add(-7*24*time.Hour).Unix())
	return err
}

// ResourceUpdate is the journal of one UpdateResources (SPEC-0004 § 17,
// D72): the request, the immutable undo snapshot (written once, before the
// first mutation), per-step intent/done markers, the direction with its
// rollback cursor and per-step undo_done markers, and the outcome.
type ResourceUpdate struct {
	Request   []byte                `json:"request"`
	Snapshot  *UndoSnapshot         `json:"snapshot,omitempty"`
	Steps     map[string]*StepState `json:"steps,omitempty"`
	Direction string                `json:"direction,omitempty"` // forward | rollback
	Cursor    string                `json:"rollback_cursor,omitempty"`
	Failure   string                `json:"failure,omitempty"`
	Outcome   []byte                `json:"outcome,omitempty"`
}

// StepState marks one effect step and its undo.
type StepState struct {
	Intent   bool `json:"intent,omitempty"`
	Done     bool `json:"done,omitempty"`
	UndoDone bool `json:"undo_done,omitempty"`
	Attempts int  `json:"undo_attempts,omitempty"`
}

// UndoSnapshot holds every value an update may change, read in one pass
// before any effect (undo_quota, undo_policy, undo_nano_cpus, undo_burst,
// undo_weight, undo_cpuset, undo_memory, undo_memory_swap).
type UndoSnapshot struct {
	Quota       int64  `json:"undo_quota"`
	PolicyQuota int64  `json:"undo_policy"`
	PolicyHost  bool   `json:"undo_policy_host"`
	NanoCPUs    int64  `json:"undo_nano_cpus"`
	BurstUs     int64  `json:"undo_burst"`
	Weight      uint64 `json:"undo_weight"`
	Cpuset      string `json:"undo_cpuset"`
	Memory      int64  `json:"undo_memory"`
	MemorySwap  int64  `json:"undo_memory_swap"`
	Running     bool   `json:"running"`
}
