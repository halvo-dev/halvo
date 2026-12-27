package backups

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/profile"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/version"
)

// Panel profile writer, SPEC-0006 D118–D122 (TASK-0415).
const (
	// ProfileDebounce is D119's minimum distance between two writes to
	// one location; ProfileMaxAge forces a daily write.
	ProfileDebounce = 10 * time.Minute
	ProfileMaxAge   = 24 * time.Hour
	// ProfileKeep is D119's retention: the newest files plus the oldest.
	ProfileKeep = 30
	// ProfileChunkBytes bounds one WriteProfileChunk (D122).
	ProfileChunkBytes = 768 << 10
	// profileCommandLifetime is a profile command's expires_at.
	profileCommandLifetime = 2 * time.Minute
	profileBackoffBase     = time.Minute
	profileBackoffMax      = time.Hour
)

// ProfileContracts are the NodeLink contract versions whose daemons know
// WriteProfileChunk and RemoveProfileFile (D122, D123). A node on any other
// contract is skipped without a failure. All negotiated minors implement
// the profile commands.
var ProfileContracts = infra.SupportedContractVersions

// D120's closed set of failure codes (never text, never plaintext).
const (
	profileTooLarge          = "profile_too_large"
	profileTargetUnavailable = "target_unavailable"
	profileNodeRefused       = "node_refused"
	profileInternal          = "internal"
)

// ProfileBackend writes and removes D118 files on gateway targets. Both
// methods address exactly <root>/.halvo-profile/<name>; name is validated.
type ProfileBackend interface {
	WriteProfile(ctx context.Context, t Target, name string, data []byte) error
	RemoveProfile(ctx context.Context, t Target, name string) error
}

// ProfileArgs is the one-minute profile job (D119). It carries no data.
type ProfileArgs struct{}

// Kind implements river.JobArgs.
func (ProfileArgs) Kind() string { return "backups.profile" }

// ProfileWorker runs WriteProfiles.
type ProfileWorker struct {
	river.WorkerDefaults[ProfileArgs]
	Service *Service
}

// Work implements river.Worker.
func (w *ProfileWorker) Work(ctx context.Context, _ *river.Job[ProfileArgs]) error {
	return w.Service.WriteProfiles(ctx)
}

var profileUnique = &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
	rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
}}}

func profilePeriodic() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) {
		return ProfileArgs{}, profileUnique
	}, nil)
}

type profileLocation struct {
	location       string
	targetID       string
	nodeID         *string
	lastDigest     []byte
	lastWrittenAt  *time.Time
	nextAttemptAt  *time.Time
	pendingFile    bool
	pendingRemove  *string
	pendingCommand *string
	outdated       bool
}

// InstanceID returns the panel's D116 instance ID, generating it once.
func (s *Service) InstanceID(ctx context.Context) (string, error) {
	// ids has no instance prefix; the UUIDv7 encoding of a fresh ID is
	// reused under D116's own "ins" prefix.
	_, encoded, _ := strings.Cut(ids.New(ids.Command), "_")
	if _, err := s.Pool.Exec(ctx, `INSERT INTO backups.profile_instance(instance_id,created_at) VALUES($1,$2) ON CONFLICT (singleton) DO NOTHING`, "ins_"+encoded, s.Clock.Now()); err != nil {
		return "", err
	}
	var id string
	err := s.Pool.QueryRow(ctx, `SELECT instance_id FROM backups.profile_instance`).Scan(&id)
	return id, err
}

// syncProfileLocations makes sure every current location has a row: each
// gateway target, and each enrolled node whose effective target (binding,
// else the default, D2) is node_local.
func (s *Service) syncProfileLocations(ctx context.Context) error {
	now := s.Clock.Now()
	if _, err := s.Pool.Exec(ctx, `INSERT INTO backups.profile_locations(location,target_id,created_at)
		SELECT id,id,$1 FROM backups.targets WHERE kind<>'node_local' ON CONFLICT DO NOTHING`, now); err != nil {
		return err
	}
	// The nodes of new locations are locked in ID order and before the
	// target, whose foreign key would otherwise come first (doc.go).
	_, err := s.Pool.Exec(ctx, `INSERT INTO backups.profile_locations(location,target_id,node_id,created_at)
		SELECT t.id||'/'||n.id,t.id,n.id,$1 FROM infra.nodes n
		JOIN backups.targets t ON t.id=coalesce((SELECT b.target_id FROM backups.target_nodes b WHERE b.node_id=n.id),(SELECT d.id FROM backups.targets d WHERE d.is_default))
		WHERE t.kind='node_local' AND n.enrollment_epoch>0 AND n.decommissioned_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM backups.profile_locations l WHERE l.location=t.id||'/'||n.id)
		ORDER BY n.id FOR KEY SHARE OF n
		ON CONFLICT DO NOTHING`, now)
	if err != nil {
		return err
	}
	// A location that is no longer written (node rebound, target kind
	// changed) no longer warns (D120); its file records stay for retention.
	_, err = s.Pool.Exec(ctx, `UPDATE backups.profile_locations l SET failures=0,error_code=NULL,next_attempt_at=NULL,daemon_outdated=false,
		pending_name=NULL,pending_file=NULL,pending_digest=NULL,pending_offset=NULL,pending_sent=NULL,pending_remove=NULL,
		pending_command=NULL,pending_epoch=NULL,pending_expires_at=NULL
		FROM backups.targets t WHERE t.id=l.target_id AND (l.failures>0 OR l.daemon_outdated) AND NOT `+profileCurrent)
	return err
}

// profileCurrent selects location rows (l, joined with their target t) that
// are still a write location: a gateway target, or a node_local target that
// is the effective target of its enrolled node.
const profileCurrent = `((l.node_id IS NULL AND t.kind<>'node_local')
	OR (l.node_id IS NOT NULL AND t.kind='node_local' AND EXISTS (
		SELECT 1 FROM infra.nodes n WHERE n.id=l.node_id AND n.enrollment_epoch>0 AND n.decommissioned_at IS NULL
		AND t.id=coalesce((SELECT b.target_id FROM backups.target_nodes b WHERE b.node_id=n.id),(SELECT d.id FROM backups.targets d WHERE d.is_default)))))`

// currentProfileLocations lists the rows whose location is still current.
func (s *Service) currentProfileLocations(ctx context.Context) ([]profileLocation, error) {
	rows, err := s.Pool.Query(ctx, `SELECT l.location,l.target_id,l.node_id,l.last_digest,l.last_written_at,l.next_attempt_at,l.pending_file IS NOT NULL,l.pending_remove,l.pending_command,
		l.node_id IS NOT NULL AND NOT coalesce((SELECT n.contract_version FROM infra.nodes n WHERE n.id=l.node_id)=ANY($1::text[]),false)
		FROM backups.profile_locations l JOIN backups.targets t ON t.id=l.target_id WHERE `+profileCurrent+` ORDER BY l.location`, ProfileContracts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (profileLocation, error) {
		var l profileLocation
		err := r.Scan(&l.location, &l.targetID, &l.nodeID, &l.lastDigest, &l.lastWrittenAt, &l.nextAttemptAt, &l.pendingFile, &l.pendingRemove, &l.pendingCommand, &l.outdated)
		return l, err
	})
}

// profileDue is D119's write rule.
func profileDue(now time.Time, l profileLocation, digest [32]byte) bool {
	if l.nextAttemptAt != nil && now.Before(*l.nextAttemptAt) {
		return false
	}
	if l.lastWrittenAt == nil {
		return true
	}
	age := now.Sub(*l.lastWrittenAt)
	return age >= ProfileMaxAge || age >= ProfileDebounce && string(l.lastDigest) != string(digest[:])
}

// profileBackoff is D120's delay after the given number of failures.
func profileBackoff(failures int) time.Duration {
	d := profileBackoffBase
	for i := 1; i < failures && d < profileBackoffMax; i++ {
		d *= 2
	}
	return min(d, profileBackoffMax)
}

// profileExtras is D119's retention: names sorted newest first; the newest
// ProfileKeep and the oldest stay, the rest are returned for deletion.
func profileExtras(newestFirst []string) []string {
	if len(newestFirst) <= ProfileKeep+1 {
		return nil
	}
	return slices.Clone(newestFirst[ProfileKeep : len(newestFirst)-1])
}

// WriteProfiles is one D119 pass: it builds the plaintext once, writes due
// gateway locations directly and advances node_local transfers by one
// command each. A failure is recorded per location and never returned, so
// the job (and every change that caused it) is never blocked (D120).
func (s *Service) WriteProfiles(ctx context.Context) error {
	var pub []byte
	err := s.Pool.QueryRow(ctx, `SELECT public_key FROM backups.recovery_config WHERE singleton`).Scan(&pub)
	if db.IsNoRows(err) {
		return nil // no recovery key: nothing can be encrypted; the recovery_key check warns
	}
	if err != nil {
		return err
	}
	instance, err := s.InstanceID(ctx)
	if err != nil {
		return err
	}
	if err := s.syncProfileLocations(ctx); err != nil {
		return err
	}
	locations, err := s.currentProfileLocations(ctx)
	if err != nil {
		return err
	}
	if len(locations) == 0 {
		return nil
	}
	sections, err := s.readProfileSections(ctx)
	if err != nil {
		return err
	}
	digest, err := sections.Digest()
	if err != nil {
		return err
	}
	now := s.Clock.Now()
	var file []byte
	var name string
	var buildErr error
	build := func() ([]byte, string, error) {
		if file != nil || buildErr != nil {
			return file, name, buildErr
		}
		plain, err := profile.Plaintext(sections, instance, now, profileHalvoVersion())
		if err != nil {
			buildErr = err
			return nil, "", err
		}
		f, err := recovery.SealProfile(recovery.PublicKey(pub), instance, now, profileHalvoVersion(), plain)
		clear(plain)
		if err != nil {
			buildErr = err
			return nil, "", err
		}
		if name, err = f.Name(); err != nil {
			buildErr = err
			return nil, "", err
		}
		file, buildErr = json.Marshal(f)
		return file, name, buildErr
	}
	for _, l := range locations {
		if err := ctx.Err(); err != nil {
			return err
		}
		if l.nodeID != nil {
			// D123: a daemon on an older contract gets no profile command,
			// and nothing fails or backs off until it reconnects newer.
			if _, err := s.Pool.Exec(ctx, `UPDATE backups.profile_locations SET daemon_outdated=$2 WHERE location=$1 AND daemon_outdated<>$2`, l.location, l.outdated); err != nil {
				return err
			}
			if l.outdated {
				if l.pendingFile || l.pendingRemove != nil || l.pendingCommand != nil || l.nextAttemptAt != nil {
					if _, err := s.Pool.Exec(ctx, `UPDATE backups.profile_locations SET failures=0,error_code=NULL,next_attempt_at=NULL,
						pending_name=NULL,pending_file=NULL,pending_digest=NULL,pending_offset=NULL,pending_sent=NULL,pending_remove=NULL,
						pending_command=NULL,pending_epoch=NULL,pending_expires_at=NULL WHERE location=$1`, l.location); err != nil {
						return err
					}
				}
				continue
			}
		}
		if l.nodeID != nil && (l.pendingFile || l.pendingRemove != nil || l.pendingCommand != nil) {
			s.driveProfileNode(ctx, l)
			continue
		}
		if l.nodeID == nil && l.pendingFile {
			// A gateway write without a recorded outcome (failure, crash or
			// lost acknowledgement): retry the same identity first.
			if l.nextAttemptAt == nil || !now.Before(*l.nextAttemptAt) {
				s.retryProfileGateway(ctx, l)
			}
			continue
		}
		if !profileDue(now, l, digest) {
			continue
		}
		data, fileName, err := build()
		if err != nil {
			s.profileFailure(ctx, l.location, nil, profileCode(err))
			continue
		}
		if l.nodeID == nil {
			// The identity is durable before the external write (D119).
			tag, err := s.Pool.Exec(ctx, `UPDATE backups.profile_locations SET pending_name=$2,pending_file=$3,pending_digest=$4,pending_offset=0
				WHERE location=$1 AND pending_file IS NULL`, l.location, fileName, data, digest[:])
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				s.writeProfileGateway(ctx, l, fileName, data, digest[:])
			}
			continue
		}
		if _, err := s.Pool.Exec(ctx, `UPDATE backups.profile_locations SET pending_name=$2,pending_file=$3,pending_digest=$4,pending_offset=0
			WHERE location=$1 AND pending_file IS NULL AND pending_remove IS NULL AND pending_command IS NULL`, l.location, fileName, data, digest[:]); err != nil {
			return err
		}
		l.pendingFile = true
		s.driveProfileNode(ctx, l)
	}
	return nil
}

func profileHalvoVersion() string {
	v := version.Version
	if v == "" || len(v) > 64 || strings.Trim(v, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz.+_-") != "" || strings.ContainsAny(v[:1], ".+_-") {
		return "dev"
	}
	return v
}

func profileCode(err error) string {
	if errors.Is(err, recovery.ErrProfileTooLarge) {
		return profileTooLarge
	}
	return profileInternal
}

// readProfileSections reads every section in one read-only snapshot.
func (s *Service) readProfileSections(ctx context.Context) (profile.Sections, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return profile.Sections{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return profile.Read(ctx, tx)
}

// profileFailure records D120's failure state. When command is set, only a
// row still waiting for that command is changed. Errors are logged with IDs
// and codes only.
func (s *Service) profileFailure(ctx context.Context, location string, command *string, code string) {
	var failures int
	err := s.Pool.QueryRow(ctx, `UPDATE backups.profile_locations SET failures=failures+1 WHERE location=$1 AND ($2::text IS NULL OR pending_command=$2) RETURNING failures`, location, command).Scan(&failures)
	if err == nil {
		// A gateway location keeps its pending file: the retry publishes the
		// same name and bytes, so a write whose acknowledgement was lost is
		// recorded instead of orphaned. A node transfer restarts from a new
		// build.
		_, err = s.Pool.Exec(ctx, `UPDATE backups.profile_locations SET error_code=$2,next_attempt_at=$3,
			pending_name=CASE WHEN node_id IS NULL THEN pending_name END,pending_file=CASE WHEN node_id IS NULL THEN pending_file END,
			pending_digest=CASE WHEN node_id IS NULL THEN pending_digest END,pending_offset=CASE WHEN node_id IS NULL THEN pending_offset END,
			pending_sent=NULL,pending_remove=NULL,pending_command=NULL,pending_epoch=NULL,pending_expires_at=NULL WHERE location=$1`, location, code, s.Clock.Now().Add(profileBackoff(failures)))
	}
	if err != nil && !db.IsNoRows(err) {
		s.Logger.Error("backups: profile failure not recorded", "location", location, "code", code, "error_class", "database")
		return
	}
	s.Logger.Warn("backups: panel profile write failed", "location", location, "code", code)
}

// retryProfileGateway publishes a gateway location's pending file again.
func (s *Service) retryProfileGateway(ctx context.Context, l profileLocation) {
	var name string
	var data, digest []byte
	if err := s.Pool.QueryRow(ctx, `SELECT pending_name,pending_file,pending_digest FROM backups.profile_locations WHERE location=$1 AND node_id IS NULL AND pending_file IS NOT NULL`, l.location).
		Scan(&name, &data, &digest); err != nil {
		if !db.IsNoRows(err) {
			s.Logger.Error("backups: pending profile not read", "location", l.location, "error_class", "database")
		}
		return
	}
	s.writeProfileGateway(ctx, l, name, data, digest)
}

// writeProfileGateway publishes the pending file of a gateway location,
// records it and applies retention (D118, D119). The pending identity was
// stored before; it is cleared only when the write is recorded. The network
// effects run outside every database transaction.
func (s *Service) writeProfileGateway(ctx context.Context, l profileLocation, name string, data, digest []byte) {
	_, created, ok := recovery.ParseProfileName(name)
	if !ok {
		s.profileFailure(ctx, l.location, nil, profileInternal)
		return
	}
	pb, ok := s.Backend.(ProfileBackend)
	if !ok || s.Backend == nil {
		s.profileFailure(ctx, l.location, nil, profileTargetUnavailable)
		return
	}
	t, err := s.Target(ctx, nil, l.targetID)
	if err != nil {
		s.profileFailure(ctx, l.location, nil, profileTargetUnavailable)
		return
	}
	if err := pb.WriteProfile(ctx, t, name, data); err != nil {
		s.profileFailure(ctx, l.location, nil, profileTargetUnavailable)
		return
	}
	var extras []string
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := profileWrittenTx(ctx, tx, l.location, name, digest, created); err != nil {
			return err
		}
		extras, err = profileExtrasTx(ctx, tx, l.location)
		return err
	})
	if err != nil {
		s.Logger.Error("backups: profile write not recorded", "location", l.location, "error_class", "database")
		return
	}
	for _, extra := range extras {
		if err := pb.RemoveProfile(ctx, t, extra); err != nil {
			s.Logger.Warn("backups: old panel profile not removed", "location", l.location, "code", profileTargetUnavailable)
			return // retried after the next write
		}
		if _, err := s.Pool.Exec(ctx, `DELETE FROM backups.profile_files WHERE location=$1 AND name=$2`, l.location, extra); err != nil {
			return
		}
	}
}

func profileWrittenTx(ctx context.Context, tx pgx.Tx, location, name string, digest []byte, created string) error {
	at, err := time.Parse(time.RFC3339, created)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.profile_locations SET last_digest=$2,last_written_at=$3,failures=0,error_code=NULL,next_attempt_at=NULL,
		pending_name=NULL,pending_file=NULL,pending_digest=NULL,pending_offset=NULL,pending_sent=NULL WHERE location=$1`, location, digest, at); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO backups.profile_files(location,name,created_at) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, location, name, at)
	return err
}

func profileExtrasTx(ctx context.Context, q db.DBTX, location string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT name FROM backups.profile_files WHERE location=$1 ORDER BY created_at DESC,name DESC`, location)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	return profileExtras(names), nil
}

// driveProfileNode sends the next D122 command of a node_local location:
// one chunk of the pending file, else one retention removal. At most one
// command per location is in flight; an expired one counts as a failure.
func (s *Service) driveProfileNode(ctx context.Context, l profileLocation) {
	if s.Sender == nil || l.nodeID == nil {
		s.profileFailure(ctx, l.location, nil, profileTargetUnavailable)
		return
	}
	now := s.Clock.Now()
	var cmd *daemonv1.Command
	var epoch int64
	var expired *string
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var name, remove, command *string
		var file []byte
		var offset *int64
		var expires *time.Time
		// The node before its location: the deletion of a node cascades to
		// its locations.
		var decommissioned bool
		if err := tx.QueryRow(ctx, `SELECT enrollment_epoch,decommissioned_at IS NOT NULL FROM infra.nodes WHERE id=$1 FOR SHARE`, *l.nodeID).Scan(&epoch, &decommissioned); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT pending_name,pending_file,pending_offset,pending_remove,pending_command,pending_expires_at FROM backups.profile_locations WHERE location=$1 FOR UPDATE`, l.location).
			Scan(&name, &file, &offset, &remove, &command, &expires)
		if err != nil {
			return err
		}
		if command != nil {
			if expires != nil && now.After(expires.Add(ClockAllowance)) {
				expired = command
			}
			return nil
		}
		if decommissioned {
			return errors.New("backups: the node of the profile location is decommissioned")
		}
		id := ids.New(ids.Command)
		cmd = &daemonv1.Command{CommandId: id, ExpiresAt: timestamppb.New(now.Add(profileCommandLifetime).Truncate(time.Microsecond))}
		var sent int64
		switch {
		case file != nil && name != nil && offset != nil:
			start := int(*offset)
			if start < 0 || start >= len(file) {
				return errors.New("backups: profile offset out of range")
			}
			end := min(start+ProfileChunkBytes, len(file))
			sum := sha256.Sum256(file)
			cmd.Action = &daemonv1.Command_WriteProfileChunk{WriteProfileChunk: &daemonv1.WriteProfileChunk{
				Name: *name, Offset: uint64(len(file[:start])), Data: file[start:end], TotalSize: uint64(len(file)), Sha256: sum[:]}}
			sent = int64(end - start)
		case remove != nil:
			cmd.Action = &daemonv1.Command_RemoveProfileFile{RemoveProfileFile: &daemonv1.RemoveProfileFile{Name: *remove}}
		default:
			cmd = nil
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE backups.profile_locations SET pending_command=$2,pending_epoch=$3,pending_expires_at=$4,pending_sent=$5 WHERE location=$1`,
			l.location, id, epoch, cmd.ExpiresAt.AsTime(), sent)
		return err
	})
	if expired != nil {
		s.profileFailure(ctx, l.location, expired, profileNodeRefused)
		return
	}
	if err != nil {
		s.profileFailure(ctx, l.location, nil, profileTargetUnavailable)
		return
	}
	if cmd == nil {
		return
	}
	if err := s.Sender.SendEpoch(ctx, *l.nodeID, epoch, cmd); err != nil {
		s.profileFailure(ctx, l.location, &cmd.CommandId, profileTargetUnavailable)
	}
}

// ApplyProfileResultTx consumes a D122 result of this node and epoch. It
// reports false for a command that is not a profile command; a profile
// command of another node or epoch is dropped (S-04).
func (s *Service) ApplyProfileResultTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, res *daemonv1.CommandResult) (bool, error) {
	if res == nil || !ids.Valid(ids.Command, res.GetCommandId()) {
		return false, nil
	}
	var location string
	var owner *string
	var pendingEpoch, size, offset, sent *int64
	var name, remove *string
	var digest []byte
	err := tx.QueryRow(ctx, `SELECT location,node_id,pending_epoch,octet_length(pending_file),pending_offset,pending_sent,pending_name,pending_remove,pending_digest
		FROM backups.profile_locations WHERE pending_command=$1 FOR UPDATE`, res.GetCommandId()).
		Scan(&location, &owner, &pendingEpoch, &size, &offset, &sent, &name, &remove, &digest)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if owner == nil || *owner != node || pendingEpoch == nil || *pendingEpoch != epoch {
		return true, nil
	}
	if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		var failures int
		if err := tx.QueryRow(ctx, `UPDATE backups.profile_locations SET failures=failures+1 WHERE location=$1 RETURNING failures`, location).Scan(&failures); err != nil {
			return true, err
		}
		_, err := tx.Exec(ctx, `UPDATE backups.profile_locations SET error_code=$2,next_attempt_at=$3,
			pending_name=NULL,pending_file=NULL,pending_digest=NULL,pending_offset=NULL,pending_sent=NULL,pending_remove=NULL,
			pending_command=NULL,pending_epoch=NULL,pending_expires_at=NULL WHERE location=$1`, location, profileNodeRefused, s.Clock.Now().Add(profileBackoff(failures)))
		return true, err
	}
	clearCommand := `UPDATE backups.profile_locations SET pending_command=NULL,pending_epoch=NULL,pending_expires_at=NULL,pending_sent=NULL WHERE location=$1`
	switch {
	case size != nil && offset != nil && sent != nil && name != nil:
		next := *offset + *sent
		if next < *size {
			if _, err := tx.Exec(ctx, `UPDATE backups.profile_locations SET pending_offset=$2 WHERE location=$1`, location, next); err != nil {
				return true, err
			}
			break
		}
		_, created, ok := recovery.ParseProfileName(*name)
		if !ok {
			return true, fmt.Errorf("backups: invalid pending profile name")
		}
		if err := profileWrittenTx(ctx, tx, location, *name, digest, created); err != nil {
			return true, err
		}
		if err := s.nextProfileRemovalTx(ctx, tx, location); err != nil {
			return true, err
		}
	case remove != nil:
		if _, err := tx.Exec(ctx, `DELETE FROM backups.profile_files WHERE location=$1 AND name=$2`, location, *remove); err != nil {
			return true, err
		}
		if err := s.nextProfileRemovalTx(ctx, tx, location); err != nil {
			return true, err
		}
	}
	if _, err := tx.Exec(ctx, clearCommand, location); err != nil {
		return true, err
	}
	if s.Inserter != nil {
		return true, s.Inserter.InsertTx(ctx, tx, ProfileArgs{}, profileUnique)
	}
	return true, nil
}

func (s *Service) nextProfileRemovalTx(ctx context.Context, tx pgx.Tx, location string) error {
	extras, err := profileExtrasTx(ctx, tx, location)
	if err != nil {
		return err
	}
	var next *string
	if len(extras) > 0 {
		next = &extras[0]
	}
	_, err = tx.Exec(ctx, `UPDATE backups.profile_locations SET pending_remove=$2 WHERE location=$1`, location, next)
	return err
}
