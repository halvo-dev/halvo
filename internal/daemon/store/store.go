// Package store owns the crash-durable daemon journal and ordered event outbox.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/egg/configfile"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	_ "modernc.org/sqlite" // SQLite database/sql driver.
)

const (
	EventLimit     = 100000
	AdmissionLimit = 99200
	ServerLimit    = 100
)

// Command is the write-ahead record. Absolute deadlines are never extended.
type Command struct {
	// NodeSettings is the encoded NodeSettingsOutcome of an ApplyNodeSettings
	// command. NodeSettingsRevision is its revision and all that a daemon
	// before v1.13 stored (SetNodeSettings).
	NodeSettings         []byte         `json:",omitempty"`
	NodeSettingsRevision *uint64        `json:",omitempty"`
	Console              *ConsoleWrite  `json:",omitempty"`
	Backup               *BackupAttempt `json:",omitempty"`
	ID                   string
	ServerID             string
	Action               string
	Generation           uint64
	Phase                string
	ContainerID          string
	ReadyAt              time.Time
	StartDeadline        time.Time
	KillDeadline         time.Time
	ExecutionDeadline    time.Time
	ReceivedAt           time.Time
	CompletedAt          time.Time
	Outcome              daemonv1.CommandOutcome
	ErrorCode            string
	Admission            bool

	// SPEC-0002 § Command journal. Every phase deadline is written before its
	// phase starts and never reset; each is capped by ExecutionDeadline.
	ProvisionDeadline time.Time `json:",omitzero"`
	PullDeadline      time.Time `json:",omitzero"`
	ConfigDeadline    time.Time `json:",omitzero"`
	InstallDeadline   time.Time `json:",omitzero"`
	FixupDeadline     time.Time `json:",omitzero"`
	// Image is the reference whose image the command makes available and then
	// runs. It is written before the image is looked up, and while the command
	// is open the image prune keeps that image, also when the spec has changed
	// since (TASK-0581).
	Image string `json:",omitempty"`
	// ImageDigest is the digest checked before a pull (D33).
	ImageDigest          string             `json:",omitempty"`
	ConfigPlan           []configfile.Entry `json:",omitempty"`
	Reinstall            bool               `json:",omitempty"`
	InstallerContainerID string             `json:",omitempty"`
	FixupAttempt         int                `json:",omitempty"`
	FixupContainerID     string             `json:",omitempty"`
	FixupTimedOut        bool               `json:",omitempty"`
	// InstallerSpec is the spec that the installer was created from, as a
	// marshaled ServerSpec like Server.Spec: all of it until the installer runs,
	// so that every request for it is the same, and then only its image, for the
	// fix-up, and the hidden variables with their values, for the redaction of its
	// output. It exists only while the command is open.
	InstallerSpec []byte `json:",omitempty"`
	// LogOffset counts installer output bytes already in the install log.
	LogOffset int64 `json:",omitempty"`
	// Install is the final InstallOutcome of an InstallServer command.
	Install *InstallOutcome `json:",omitempty"`
	// Revocation is the entry of a RevokeSessions command (SPEC-0003 § 6.5),
	// journaled separately from server commands.
	Revocation *RevocationEntry `json:",omitempty"`
	// StartOutcome is the marshaled StartOutcome of a successful start
	// (SPEC-0004 D24); ResourceUpdate the journal of an UpdateResources
	// (§ 17, D72) with its outcome.
	StartOutcome   []byte          `json:",omitempty"`
	ResourceUpdate *ResourceUpdate `json:",omitempty"`
	// Transfer is the marshaled CommandResult of a SPEC-0011 transfer
	// command (PrepareTransferIn, TransferOut, CommitTransferIn,
	// CancelTransfer) with its outcome message; nil until it is done.
	Transfer []byte `json:",omitempty"`
	// TransferID and TransferAttempt bind a transfer command to its
	// transfer for resumption (the command payload holds secrets and is
	// never journaled).
	TransferID      string `json:",omitempty"`
	TransferAttempt uint32 `json:",omitempty"`
	// StoppedAt is the durable end of a RestartServer's stop part
	// (SPEC-0005 D50, D65): start_deadline = StoppedAt + startup timeout is
	// written once with it and never reset.
	StoppedAt time.Time `json:",omitzero"`
	// UpdateDaemon is the marshaled UpdateDaemonOutcome of a finished
	// SPEC-0012 UpdateDaemon command (action "update-daemon").
	UpdateDaemon []byte `json:",omitempty"`
	// DeleteFiles belongs to a DeleteServerFiles (TASK-0622).
	DeleteFiles *DeleteFiles `json:",omitempty"`
}

// ActionDeleteFiles is the journaled action of DeleteServerFiles (TASK-0622).
const ActionDeleteFiles = "delete-files"

// DeleteFiles is the part of a Command that only DeleteServerFiles has.
type DeleteFiles struct {
	// OpenPhase is the phase of an unfinished deletion. It exists in the
	// stored row only (Command.MarshalJSON).
	OpenPhase string `json:",omitempty"`
	// Succeeded says that a finished deletion succeeded. It exists in the
	// stored row only (Command.MarshalJSON).
	Succeeded bool `json:",omitempty"`
	// Outcome is the marshaled DeleteServerFilesOutcome of a succeeded
	// command.
	Outcome []byte `json:",omitempty"`
}

// storedCommand is a Command as its JSON row, without the methods below.
type storedCommand Command

// MarshalJSON writes the journal row. Every action but one is written as is.
//
// A file deletion that is unfinished or succeeded is written as if it had
// failed with operation_interrupted, for a daemon from before the action
// (v1.0.0-beta.1, a rollback target); UnmarshalJSON restores what it was.
//
// Unfinished: such a daemon reads an open command with an unknown action as a
// server failure: it retries that server's recovery forever and refuses every
// command for it. Finished, the row is harmless there, and true: that daemon
// never runs the deletion again. This daemon reads the real phase from
// OpenPhase, and the row's completed column stays 0, so its queries treat it as
// open.
//
// Succeeded: such a daemon does not know the outcome per path and would report
// a success without one, which the panel answers by closing the stream, on
// every reconnect. A failure is a valid report. The panel ignores it if it has
// the real result already.
//
// This can go when no supported rollback target predates the action.
func (c Command) MarshalJSON() ([]byte, error) {
	const failed, interrupted = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, "operation_interrupted"
	switch {
	case c.Action != ActionDeleteFiles:
	case c.Phase != "done":
		c.DeleteFiles = &DeleteFiles{OpenPhase: c.Phase}
		c.Phase, c.CompletedAt, c.Outcome, c.ErrorCode = "done", c.ReceivedAt, failed, interrupted
	case c.Outcome == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED:
		d := DeleteFiles{Succeeded: true}
		if c.DeleteFiles != nil {
			d.Outcome = c.DeleteFiles.Outcome
		}
		c.DeleteFiles, c.Outcome, c.ErrorCode = &d, failed, interrupted
	}
	return json.Marshal(storedCommand(c))
}

// UnmarshalJSON is the inverse of MarshalJSON.
func (c *Command) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, (*storedCommand)(c)); err != nil {
		return err
	}
	switch d := c.DeleteFiles; {
	case d == nil:
	case d.OpenPhase != "":
		c.Phase, c.CompletedAt, c.Outcome, c.ErrorCode, c.DeleteFiles = d.OpenPhase, time.Time{}, 0, "", nil
	case d.Succeeded:
		c.Outcome, c.ErrorCode, d.Succeeded = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, "", false
	}
	return nil
}

// deleteFilesOutcome returns the outcome of a succeeded DeleteServerFiles, or
// nil.
func (c *Command) deleteFilesOutcome() *daemonv1.DeleteServerFilesOutcome {
	if c.DeleteFiles == nil || c.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		return nil
	}
	var outcome daemonv1.DeleteServerFilesOutcome
	if proto.Unmarshal(c.DeleteFiles.Outcome, &outcome) != nil {
		return nil
	}
	return &outcome
}

// InstallOutcome is the journaled result of one install attempt (D13, D39).
type InstallOutcome struct {
	ExitCode     *int32   `json:",omitempty"`
	LogTail      []string `json:",omitempty"`
	LogTruncated bool     `json:",omitempty"`
}

// SetNodeSettings journals the answer to the node settings; nil removes it.
func (c *Command) SetNodeSettings(o *daemonv1.NodeSettingsOutcome) (err error) {
	c.NodeSettings, c.NodeSettingsRevision = nil, nil
	if o == nil {
		return nil
	}
	if c.NodeSettings, err = proto.Marshal(o); err != nil {
		return err
	}
	revision := o.GetSettingsRevision()
	c.NodeSettingsRevision = &revision
	return nil
}

func (c *Command) Result() *daemonv1.CommandResult {
	if c.Backup != nil && len(c.Backup.Result) > 0 {
		var result daemonv1.CommandResult
		if proto.Unmarshal(c.Backup.Result, &result) == nil {
			return &result
		}
	}
	if len(c.Transfer) > 0 && c.Phase == "done" {
		var result daemonv1.CommandResult
		if proto.Unmarshal(c.Transfer, &result) == nil {
			result.CommandId, result.Outcome, result.ErrorCode, result.CompletedAt = c.ID, c.Outcome, c.ErrorCode, timestamppb.New(c.CompletedAt)
			return &result
		}
	}
	r := &daemonv1.CommandResult{CommandId: c.ID, Outcome: c.Outcome, ErrorCode: c.ErrorCode, CompletedAt: timestamppb.New(c.CompletedAt)}
	if c.NodeSettingsRevision != nil && *c.NodeSettingsRevision == 0 && c.Outcome == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		// No settings are in force: those of the command are older than the stored
		// ones. The panel refuses revision 0, and every Hello with it.
		r.Outcome, r.ErrorCode = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, string(apierrors.NetworkUnavailable)
		return r
	}
	if c.NodeSettingsRevision != nil && c.Outcome == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		r.NodeSettings = &daemonv1.NodeSettingsOutcome{SettingsRevision: *c.NodeSettingsRevision}
		var outcome daemonv1.NodeSettingsOutcome
		if len(c.NodeSettings) > 0 && proto.Unmarshal(c.NodeSettings, &outcome) == nil {
			r.NodeSettings = &outcome
		}
	}
	if c.Console != nil {
		r.Console = &daemonv1.ConsoleCommandOutcome{State: c.Console.State, BytesWritten: c.Console.BytesWritten}
	}
	// SPEC-0005 D50: a successful RestartServer carries its start part's
	// outcome exactly like StartServer.
	if (c.Action == "start" || c.Action == "restart") && c.Outcome == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED && len(c.StartOutcome) > 0 {
		var start daemonv1.StartOutcome
		if proto.Unmarshal(c.StartOutcome, &start) == nil {
			r.Start = &start
		}
	}
	if c.Action == "update" && c.ResourceUpdate != nil && len(c.ResourceUpdate.Outcome) > 0 {
		var outcome daemonv1.ResourceUpdateOutcome
		if proto.Unmarshal(c.ResourceUpdate.Outcome, &outcome) == nil {
			r.ResourceUpdate = &outcome
		}
	}
	if c.Action == "update-daemon" && len(c.UpdateDaemon) > 0 {
		var outcome daemonv1.UpdateDaemonOutcome
		if proto.Unmarshal(c.UpdateDaemon, &outcome) == nil {
			r.UpdateDaemon = &outcome
		}
	}
	r.DeleteServerFiles = c.deleteFilesOutcome()
	if c.Action == "install" {
		r.Install = &daemonv1.InstallOutcome{}
		if c.Install != nil {
			r.Install.ExitCode = c.Install.ExitCode
			r.Install.LogTail = append([]string{}, c.Install.LogTail...)
			r.Install.LogTruncated = c.Install.LogTruncated
		}
	}
	return r
}

// Server persists the current spec, observation and readiness of this exact start.
type Server struct {
	ID                string
	Spec              []byte
	State             daemonv1.ServerState
	ContainerID       string
	StartedAt         time.Time
	ReadyAt           time.Time
	ObservationFailed bool
	RecoveryPending   bool
	// VolumeReady is the `ready` record of the server's data directory: since
	// SPEC-0004 it means quota.Provision completed (the name is kept for
	// stored rows; it meant the SPEC-0002 loop volume before).
	VolumeReady bool `json:",omitempty"`
	// DataDir marks a ready record written by a SPEC-0004 daemon (a data
	// directory, not a loop volume); a ready record without it is a
	// SPEC-0002 volume record (§ Behavior 4, detection c).
	DataDir bool `json:",omitempty"`
	// Ports are the bindings published for ContainerID (SPEC-0005 D44,
	// D60); the container holds them while it runs. They are written with
	// the container's create, before Docker starts it.
	Ports []Binding `json:",omitempty"`
	// SkippedMounts are the SPEC-0011 mounts refused for ContainerID (D19),
	// written with the container's create like Ports.
	SkippedMounts []SkippedMount `json:",omitempty"`
	// AppliedDisk is the disk limit in force (-1 unlimited, 0 unknown),
	// journaled with every record commit (TASK-0032 audit F04); the
	// daemon restores storage admission and policy from it at start.
	AppliedDisk int64 `json:",omitempty"`
	// Crash is the last crash and the restart decision after it (SPEC-0014
	// D1, D37, D63). It is journaled with the transition that observed the
	// exit, so the 60 s crash lock survives a daemon restart; an exit that
	// is no crash leaves it unchanged.
	Crash *Crash `json:",omitempty"`
	// IOWeight is the io_weight the current container was created with
	// (SPEC-0014 D23, D49); 0 when none was applied (unsupported node).
	IOWeight uint32 `json:",omitempty"`
	// BootID is the kernel boot ID of the host under which State was last
	// written (TASK-0557): another current ID means that the host itself
	// restarted since. "" in a record of an older daemon.
	BootID string `json:",omitempty"`
	// StartAfterBoot marks a server that was up when the host restarted and
	// that is not up again yet (TASK-0557). Accept clears it (EndsBootStart).
	StartAfterBoot bool `json:",omitempty"`
	// PulledDigests are the images pulled for references that name the digest
	// of a multi-arch index: that digest → the digest of the image for this
	// platform. Docker records only the latter, so nothing else connects the
	// image with the server (TASK-0581). A record of an older daemon has none.
	PulledDigests map[string]string `json:",omitempty"`
	// SpecStale: the panel was restored from an older dump since Spec came from
	// it (PanelRestored). An older halvod ignores it.
	SpecStale bool `json:",omitempty"`
	// restores is Store.restores when Spec came from the panel.
	restores uint64
}

// Crash is a server's last crash (SPEC-0014 D37): its time, exit code, OOM
// flag, the restart decision (restarted, crash_locked, policy_disabled) and
// whether the server is crash-locked now (cleared by a manual start).
type Crash struct {
	At       time.Time
	ExitCode int32
	OOM      bool   `json:",omitempty"`
	Decision string `json:",omitempty"`
	Locked   bool   `json:",omitempty"`
	// Backoff is the wait between this crash and its restart (SPEC-0017 D2,
	// lock_seconds 0); the next crash doubles it.
	Backoff time.Duration `json:",omitempty"`
	// Latest says that no other exit followed this crash. Excerpt are the
	// console lines before it; they exist only while Latest is set, and only
	// here and on the console WebSocket: output of a tenant, never logged
	// (SPEC-0017 D2, SPEC-0008 D39, S-13).
	Latest  bool     `json:",omitempty"`
	Excerpt []string `json:",omitempty"`
}

// RestoredDiskLimit is the disk limit to restore at start: the journaled
// applied limit, else the last fetched spec's.
func (s *Server) RestoredDiskLimit(specLimit int64) int64 {
	if s.AppliedDisk != 0 {
		return s.AppliedDisk
	}
	return specLimit
}

// Binding is one published port binding (SPEC-0005 D6, D12): the canonical
// host address, the host port and the container port.
type Binding struct {
	HostIP        string `json:"host_ip"`
	HostPort      uint32 `json:"host_port"`
	ContainerPort uint32 `json:"container_port"`
	Primary       bool   `json:"primary,omitempty"`
}

func (s *Server) ServerSpec() (*daemonv1.ServerSpec, error) {
	var spec daemonv1.ServerSpec
	if err := proto.Unmarshal(s.Spec, &spec); err != nil {
		return nil, err
	}
	return &spec, nil
}

// Store serializes transactions, including admission checks across server actors.
type Store struct {
	mu    sync.Mutex
	db    *sql.DB
	epoch uint64
	lock  *os.File // of the daemon (OpenEnrolled)
	Wake  chan struct{}

	fences fences // write_fences in memory, for Restoring

	restores uint64 // of the panel, noticed since open (PanelRestored)
}

// open opens the store and creates what is missing in it. A new store gets the
// number epoch; an existing one keeps its own, also in a table that is new to it.
func open(ctx context.Context, dir string, epoch uint64) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "daemon.db")
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile("daemon.db", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path}
	// A transaction takes the write lock when it begins and waits for it there. If
	// it took the lock at its first write, and a command beside the daemon had
	// written since its first read, SQLite would fail it at once, whatever
	// busy_timeout says. The driver leaves the lock out for sql.TxOptions{ReadOnly:
	// true}, but does not stop such a transaction from writing: only one that never
	// writes may say so.
	db, err := sql.Open("sqlite", u.String()+"?_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	// So a call of the store inside a transaction would wait for itself.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, epoch: epoch, Wake: make(chan struct{}, 1)}
	if err = s.initialize(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) initialize(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS meta (id INTEGER PRIMARY KEY CHECK(id=1),epoch INTEGER NOT NULL,seq INTEGER NOT NULL,ack INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS servers (id TEXT PRIMARY KEY,data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS commands (id TEXT PRIMARY KEY,data BLOB NOT NULL,admission INTEGER NOT NULL,completed INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS console_keys (server_id TEXT NOT NULL,key TEXT NOT NULL,command_id TEXT NOT NULL,PRIMARY KEY(server_id,key));
CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY,data BLOB NOT NULL);`)
	if err != nil {
		return err
	}
	if _, err = s.db.ExecContext(ctx, consoleAliasesSchema); err != nil {
		return err
	}
	if err = s.add(ctx, "SELECT EXISTS(SELECT 1"+missingAliases+")", "INSERT OR IGNORE INTO console_aliases(alias_id,canonical_id) SELECT id,json_extract(data,'$.Console.AliasOf')"+missingAliases); err != nil {
		return err
	}
	if err = s.add(ctx, "SELECT NOT EXISTS(SELECT 1 FROM meta)", "INSERT OR IGNORE INTO meta VALUES (1,?,0,0)", s.epoch); err != nil {
		return err
	}
	if err = s.initializeBackups(ctx); err != nil {
		return err
	}
	if err = s.initializeFences(ctx); err != nil {
		return err
	}
	if err = s.initializeFiles(ctx); err != nil {
		return err
	}
	if err = s.initializeResources(ctx); err != nil {
		return err
	}
	if _, err = s.db.ExecContext(ctx, deletionsSchema); err != nil {
		return err
	}
	if _, err = s.db.ExecContext(ctx, transfersSchema); err != nil {
		return err
	}
	if _, err = s.db.ExecContext(ctx, linkTokensSchema); err != nil {
		return err
	}
	if _, err = s.db.ExecContext(ctx, bridgeSubnetsSchema); err != nil {
		return err
	}
	return s.initializeActivity(ctx)
}

// add inserts rows if missing says so. An insert takes the lock of the writer
// even if it changes nothing, and the daemon waits for it. So a command that opens
// a complete store only reads (OpenBeside); the statements that create a table do
// the same if the table is there.
func (s *Store) add(ctx context.Context, missing, insert string, args ...any) error {
	var yes bool
	if err := s.db.QueryRowContext(ctx, missing).Scan(&yes); err != nil || !yes {
		return err
	}
	_, err := s.db.ExecContext(ctx, insert, args...)
	return err
}

func (s *Store) Close() error {
	err := s.db.Close()
	if s.lock != nil {
		err = errors.Join(err, unlockDir(s.lock))
	}
	return err
}

func (s *Store) Epoch() uint64 { return s.epoch }
func (s *Store) notify() {
	select {
	case s.Wake <- struct{}{}:
	default:
	}
}

// Accept checks dedup before expiry and reserves admission in the same transaction.
// A duplicate is returned unchanged, even after its delivery deadline expired.
func (s *Store) Accept(ctx context.Context, c *Command, expires time.Time) (*Command, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var data []byte
	err = tx.QueryRowContext(ctx, "SELECT data FROM commands WHERE id=?", c.ID).Scan(&data)
	if err == nil {
		var old Command
		if err = json.Unmarshal(data, &old); err != nil {
			return nil, false, err
		}
		return &old, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	if c.Console != nil {
		err = tx.QueryRowContext(ctx, "SELECT c.data FROM console_keys k JOIN commands c ON c.id=k.command_id WHERE k.server_id=? AND k.key=?", c.ServerID, c.Console.Key).Scan(&data)
		if err == nil {
			var old Command
			if err = json.Unmarshal(data, &old); err != nil {
				return nil, false, err
			}
			if old.Console == nil {
				return nil, false, errors.New("store: console effect has no outcome")
			}
			canonicalID := old.ID
			old.ID = c.ID
			old.ReceivedAt = c.ReceivedAt
			old.Console.AliasOf = canonicalID
			if old.Phase != "done" {
				old.Phase = "alias"
			}
			if err = writeCommand(ctx, tx, &old); err != nil {
				return nil, false, err
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO console_aliases(alias_id,canonical_id) VALUES (?,?)", old.ID, canonicalID); err != nil {
				return nil, false, err
			}
			if err = tx.Commit(); err != nil {
				return nil, false, err
			}
			return &old, false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, false, err
		}
	}
	if !c.ReceivedAt.Before(expires) {
		return nil, false, runtime.Failure("command_expired")
	}
	if c.Action == "create" || c.Action == "start" || c.Action == "install" {
		var n int
		if err = tx.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM events)+(SELECT coalesce(sum(admission),0) FROM commands)").Scan(&n); err != nil {
			return nil, false, err
		}
		if n >= AdmissionLimit {
			return nil, false, runtime.Failure("event_buffer_full")
		}
		c.Admission = true
	}
	c.Phase = "accepted"
	if err = writeCommand(ctx, tx, c); err != nil {
		return nil, false, err
	}
	if EndsBootStart(c.Action) {
		if err = clearBootStart(ctx, tx, c.ServerID); err != nil {
			return nil, false, err
		}
	}
	if c.Console != nil {
		if _, err = tx.ExecContext(ctx, "INSERT INTO console_keys VALUES (?,?,?) ON CONFLICT(server_id,key) DO UPDATE SET command_id=excluded.command_id", c.ServerID, c.Console.Key, c.ID); err != nil {
			return nil, false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, false, err
	}
	return c, true, nil
}

func writeCommand(ctx context.Context, tx *sql.Tx, c *Command) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	completed := int64(0)
	if !c.CompletedAt.IsZero() {
		completed = c.CompletedAt.Unix()
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO commands VALUES (?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data,admission=excluded.admission,completed=excluded.completed", c.ID, b, c.Admission, completed)
	return err
}

// EndsBootStart reports the commands that keep a server down which waits for
// its start after a host restart (Server.StartAfterBoot).
func EndsBootStart(action string) bool {
	switch action {
	case "stop", "kill", "install", "delete":
		return true
	}
	return false
}

// clearBootStart clears StartAfterBoot in the stored record, in the transaction
// that accepts the command: whatever fails afterwards, the command wins.
func clearBootStart(ctx context.Context, tx *sql.Tx, id string) error {
	var data []byte
	err := tx.QueryRowContext(ctx, "SELECT data FROM servers WHERE id=?", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var server Server
	if err = json.Unmarshal(data, &server); err != nil || !server.StartAfterBoot {
		return err
	}
	server.StartAfterBoot = false
	if data, err = json.Marshal(&server); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE servers SET data=? WHERE id=?", data, id)
	return err
}

// Commit atomically writes server observation, readiness, command phases/results
// and the next event position. A nil event changes no cursor.
func (s *Store) Commit(ctx context.Context, server *Server, commands []*Command, event *daemonv1.ServerStateChanged) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commit(ctx, server, commands, event, false)
}

// CommitRecovery admits an observation-only event from the normal D23 budget.
// When admission is full it persists recovery but defers its notification;
// reserved capacity remains available for accepted commands, stops and exits.
func (s *Store) CommitRecovery(ctx context.Context, server *Server, event *daemonv1.ServerStateChanged) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commit(ctx, server, nil, event, true)
}

func (s *Store) commit(ctx context.Context, server *Server, commands []*Command, event *daemonv1.ServerStateChanged, recovery bool) error {
	if err := s.commitWith(ctx, server, commands, event, recovery, nil); err != nil {
		return err
	}
	s.notify()
	return nil
}

// commitWith is commit without the notification; extra, if set, writes more
// rows in the same transaction (CommitActivity).
func (s *Store) commitWith(ctx context.Context, server *Server, commands []*Command, event *daemonv1.ServerStateChanged, recovery bool, extra func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if recovery {
		var budget int
		if err = tx.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM events)+(SELECT coalesce(sum(admission),0) FROM commands)").Scan(&budget); err != nil {
			return err
		}
		if budget >= AdmissionLimit {
			event = nil
		}
		server.RecoveryPending = event == nil
	}
	if server != nil {
		var count int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM servers WHERE id!=?", server.ID).Scan(&count); err != nil {
			return err
		}
		if count >= ServerLimit {
			return runtime.Failure("node_full")
		}
		if len(server.Spec) > 0 && server.restores < s.restores {
			server.SpecStale, server.restores = true, s.restores
		}
		b, e := json.Marshal(server)
		if e != nil {
			return e
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO servers VALUES (?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", server.ID, b); err != nil {
			return err
		}
	}
	if event != nil {
		var count int
		var seq uint64
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM events").Scan(&count); err != nil {
			return err
		}
		if count >= EventLimit {
			return runtime.Failure("event_buffer_full")
		}
		if err = tx.QueryRowContext(ctx, "UPDATE meta SET seq=seq+1 WHERE id=1 RETURNING seq").Scan(&seq); err != nil {
			return err
		}
		event.Seq = seq
		event.Epoch = s.epoch
		b, e := proto.Marshal(event)
		if e != nil {
			return e
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO events VALUES (?,?)", seq, b); err != nil {
			return err
		}
	}
	for _, c := range commands {
		if event != nil || c.Phase == "done" {
			c.Admission = false
		}
		if err = writeCommand(ctx, tx, c); err != nil {
			return err
		}
		if err = consoleAliases(ctx, tx, c); err != nil {
			return err
		}
	}
	if extra != nil {
		if err = extra(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Command(ctx context.Context, id string) (*Command, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b []byte
	err := s.db.QueryRowContext(ctx, "SELECT data FROM commands WHERE id=?", id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c Command
	err = json.Unmarshal(b, &c)
	return &c, err
}

func (s *Store) Servers(ctx context.Context) ([]*Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readServers(ctx, s.db)
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) readServers(ctx context.Context, db queryer) ([]*Server, error) {
	rows, err := db.QueryContext(ctx, "SELECT data FROM servers ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Server
	for rows.Next() {
		var b []byte
		var server Server
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &server); err != nil {
			return nil, err
		}
		server.restores = s.restores // SpecStale counts all of them
		out = append(out, &server)
	}
	return out, rows.Err()
}

func (s *Store) Commands(ctx context.Context, since time.Time, limit int) ([]*Command, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return readCommands(ctx, s.db, since, limit)
}

func readCommands(ctx context.Context, db queryer, since time.Time, limit int) ([]*Command, error) {
	rows, err := db.QueryContext(ctx, "SELECT data FROM commands WHERE completed=0 OR completed>=? ORDER BY (completed=0) DESC,completed DESC,id LIMIT ?", since.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Command
	for rows.Next() {
		var b []byte
		var c Command
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &c); err != nil {
			return nil, err
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

// LatestInHello reports whether Hello repeats the latest result of the action for
// each server for 7 days. A reinstallation is an installation.
func LatestInHello(action string) bool { return action == "update" || action == "install" }

// Snapshot binds Hello's observations, command results and event position to
// one SQLite snapshot, including while other actors commit transitions.
func (s *Store) Snapshot(ctx context.Context) (servers []*Server, commands []*Command, seq uint64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = tx.QueryRowContext(ctx, "SELECT seq FROM meta WHERE id=1").Scan(&seq); err != nil {
		return nil, nil, 0, err
	}
	servers, err = s.readServers(ctx, tx)
	if err != nil {
		return nil, nil, 0, err
	}
	commands, err = readCommands(ctx, tx, time.Now().Add(-time.Hour), 100000)
	if err != nil {
		return nil, nil, 0, err
	}
	// The latest UpdateResources result (SPEC-0004 D74) and the latest
	// installation of each server stay in Hello for the journal retention of 7
	// days, beyond the one-hour window: a panel that was away for longer, or was
	// restored, has none of them (TASK-0720).
	older, err := readCommands(ctx, tx, time.Now().Add(-7*24*time.Hour), 100000)
	if err != nil {
		return nil, nil, 0, err
	}
	type kind struct{ server, action string }
	listed := map[string]bool{}
	latest := map[kind]bool{}
	for _, c := range commands {
		listed[c.ID] = true
		latest[kind{c.ServerID, c.Action}] = true
	}
	for _, c := range older {
		if c.Phase != "done" || listed[c.ID] {
			continue
		}
		switch {
		case c.Action == "backup", strings.HasPrefix(c.Action, "transfer-"): // SPEC-0011 D35(2)
		case LatestInHello(c.Action) && !latest[kind{c.ServerID, c.Action}]:
			latest[kind{c.ServerID, c.Action}] = true
		default:
			continue
		}
		commands = append(commands, c)
	}
	err = tx.Commit()
	return
}

func (s *Store) Events(ctx context.Context, after uint64, limit int) ([]*daemonv1.ServerStateChanged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM events WHERE seq>? ORDER BY seq LIMIT ?", after, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*daemonv1.ServerStateChanged
	for rows.Next() {
		var b []byte
		var event daemonv1.ServerStateChanged
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = proto.Unmarshal(b, &event); err != nil {
			return nil, err
		}
		out = append(out, &event)
	}
	return out, rows.Err()
}

func (s *Store) Cursor(ctx context.Context) (seq, ack uint64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.db.QueryRowContext(ctx, "SELECT seq,ack FROM meta WHERE id=1").Scan(&seq, &ack)
	return
}

func (s *Store) Ack(ctx context.Context, epoch, seq uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch != s.epoch {
		return runtime.Failure("node_auth_failed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var last, ack uint64
	if err = tx.QueryRowContext(ctx, "SELECT seq,ack FROM meta WHERE id=1").Scan(&last, &ack); err != nil {
		return err
	}
	if seq > last {
		return fmt.Errorf("store: ack exceeds last event")
	}
	if seq <= ack {
		return nil
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM events WHERE seq<=?", seq); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE meta SET ack=? WHERE id=1", seq); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Prune(ctx context.Context, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// A failed publishing restore may retain its fence indefinitely. Its
	// command remains the restart/lease proof until completion or deletion.
	// An unreadable fence retains that server's evidence without poisoning
	// node-wide maintenance. CASE must guard JSON extraction explicitly.
	if _, err = tx.ExecContext(ctx, `DELETE FROM commands WHERE completed>0 AND completed<? AND NOT EXISTS (
SELECT 1 FROM write_fences f WHERE CASE
 WHEN NOT json_valid(f.data) THEN f.server_id=json_extract(commands.data,'$.ServerID')
 WHEN json_extract(f.data,'$.ServerID') IS NOT f.server_id OR json_type(f.data,'$.CommandID') IS NOT 'text' OR json_extract(f.data,'$.CommandID')=''
 THEN f.server_id=json_extract(commands.data,'$.ServerID')
 ELSE json_extract(f.data,'$.CommandID')=commands.id END)`, now.Add(-7*24*time.Hour).Unix()); err != nil {
		return err
	}
	if err = pruneFiles(ctx, tx, now); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM console_keys WHERE NOT EXISTS (SELECT 1 FROM commands WHERE commands.id=console_keys.command_id)"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM console_aliases WHERE NOT EXISTS (SELECT 1 FROM commands WHERE commands.id=console_aliases.alias_id) OR NOT EXISTS (SELECT 1 FROM commands WHERE commands.id=console_aliases.canonical_id)"); err != nil {
		return err
	}
	if err = pruneResources(ctx, tx, now); err != nil {
		return err
	}
	if err = pruneTransferTombstones(ctx, tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

var errExpired = runtime.Failure("command_expired")
