package updates

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
)

// MaxConcurrentNodes is how many node runs are running at once (D15); the
// rest wait in requested.
const MaxConcurrentNodes = 3

// CommandTTL bounds an UpdateDaemon command: the fetch (10 min artifact
// timeout), the swap and the 5 min reconnect check of D16 with margin.
const CommandTTL = time.Hour

// compatibility is a node's NodeUpdateState.compatibility (D41): previous is
// every older version that the panel still accepts.
func compatibility(contract *string) openapi.NodeUpdateStateCompatibility {
	switch {
	case contract == nil:
		return openapi.NodeContractUnknown
	case *contract == infra.ContractVersion:
		return openapi.NodeContractCurrent
	case infra.SupportedContract(*contract):
		return openapi.NodeContractPrevious
	default:
		return openapi.NodeContractOutdated
	}
}

var validContract = func(s string) bool {
	if len(s) > 16 || !strings.HasPrefix(s, "v") {
		return false
	}
	a, b, ok := strings.Cut(s[1:], ".")
	return ok && digits(a) && digits(b)
}

func digits(s string) bool {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// nodeStates lists every node the caller can read (admin.nodes.read),
// sorted by name, with its latest run.
func (s *Service) nodeStates(ctx context.Context, subj authz.Subject) ([]openapi.NodeUpdateState, error) {
	out := []openapi.NodeUpdateState{}
	sc, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminNodesRead)
	if errors.Is(err, nodescope.ErrDenied) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	filter, args := authz.NodeFilterSQL(sc, "n.id", 1)
	rows, err := s.Pool.Query(ctx, `SELECT n.id, n.name, n.daemon_version, n.contract_version, n.enrollment_epoch, n.last_seen_at,
		(SELECT r.id FROM updates.runs r WHERE r.node_id = n.id ORDER BY r.created_at DESC, r.id DESC LIMIT 1)
		FROM infra.nodes n WHERE `+filter+` ORDER BY n.name, n.id LIMIT 1000`, args...)
	if err != nil {
		return nil, err
	}
	type row struct {
		st    openapi.NodeUpdateState
		runID *string
	}
	var list []row
	now := s.Clock.Now()
	for rows.Next() {
		var r row
		var version, contract *string
		var epoch int64
		var seen *time.Time
		if err := rows.Scan(&r.st.NodeId, &r.st.Name, &version, &contract, &epoch, &seen, &r.runID); err != nil {
			rows.Close()
			return nil, err
		}
		if version != nil {
			r.st.Version = ptr(Plain(*version))
		}
		if contract != nil && validContract(*contract) {
			r.st.ContractVersion = contract
		}
		r.st.Compatibility = compatibility(contract)
		r.st.Online = infra.Node{Epoch: epoch, LastSeenAt: seen, ContractVersion: contract}.Online(now)
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, r := range list {
		if r.runID != nil {
			run, err := getRun(ctx, s.Pool, *r.runID)
			if err != nil {
				return nil, err
			}
			api := run.API()
			r.st.Run = &api
		}
		out = append(out, r.st)
	}
	return out, nil
}

// StartNodes implements startNodeUpdates (D15–D17, D41, D49(2)): atomic,
// one run per node in node_ids order; the dispatcher sends UpdateDaemon to
// at most MaxConcurrentNodes at a time, in the order of the run IDs. The node
// rows are locked in ID order (lock order, internal/panel/doc.go).
func (s *Service) StartNodes(ctx context.Context, subj authz.Subject, nodeIDs []string, version string) ([]openapi.UpdateRun, error) {
	if err := s.check(ctx, subj, permissions.AdminUpdatesManage); err != nil {
		return nil, err
	}
	if err := s.requireSudoSession(ctx); err != nil {
		return nil, err
	}
	if ValidVersion(version) != nil {
		return nil, problem.Validation(problem.Field("/version", apierrors.ValidationFailed))
	}
	if len(nodeIDs) == 0 || len(nodeIDs) > 100 || !unique(nodeIDs) {
		return nil, problem.Validation(problem.Field("/node_ids", apierrors.ValidationFailed))
	}
	for _, id := range nodeIDs {
		if !ids.Valid(ids.Node, id) {
			return nil, problem.New(apierrors.NotFound, "No such node.")
		}
		if err := nodescope.CheckNode(ctx, s.Authz, subj, permissions.AdminNodesRead, id); err != nil {
			if errors.Is(err, nodescope.ErrDenied) || errors.Is(err, nodescope.ErrOtherNode) {
				return nil, problem.New(apierrors.NotFound, "No such node.")
			}
			return nil, err
		}
	}
	ch, err := s.channel(ctx)
	if err != nil {
		return nil, err
	}
	m, err := s.recheck(ctx, ch, version)
	if err != nil {
		return nil, err
	}
	// D17: a release whose contract is newer than the panel's waits for the
	// panel update.
	if newerContract(m.ContractVersion, s.Contract) {
		return nil, problem.New(apierrors.UpdatePanelFirst, "This release needs a newer panel; update the panel first.")
	}
	now := s.Clock.Now().UTC().Truncate(time.Microsecond)
	runs, order := make([]Run, len(nodeIDs)), make([]int, len(nodeIDs))
	for i := range nodeIDs {
		runs[i].ID, order[i] = newRunID(), i
	}
	slices.SortFunc(order, func(a, b int) int { return strings.Compare(nodeIDs[a], nodeIDs[b]) })
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		for _, i := range order {
			id := nodeIDs[i]
			var name string
			var version, contract, deployment *string
			err := tx.QueryRow(ctx, `SELECT name, daemon_version, contract_version, deployment FROM infra.nodes WHERE id = $1 FOR SHARE`, id).Scan(&name, &version, &contract, &deployment)
			if db.IsNoRows(err) {
				return problem.New(apierrors.NotFound, "No such node.")
			}
			if err != nil {
				return err
			}
			// D41: only a node whose contract knows UpdateDaemon (v1.9 and
			// later: both supported minors, SPEC-0014 D55).
			if contract == nil || !infra.SupportedContract(*contract) {
				return problem.New(apierrors.Conflict, "Node "+name+" runs an older contract without self-update; re-run node.sh on it.")
			}
			if inImage(deployment) {
				return problem.New(apierrors.FeatureUnavailable, "Node "+name+" runs as a Docker image; update it with Docker Compose on its host.")
			}
			r := Run{ID: runs[i].ID, Target: "node", NodeID: ptr(id), ToVersion: Plain(m.Version), Channel: ch, State: StateRequested,
				CreatedAt: now, UpdatedAt: now}
			if version != nil {
				r.FromVersion = ptr(Plain(*version))
			}
			if subj.UserID != "" {
				r.RequestedBy = ptr(subj.UserID)
			}
			if err := insertRun(ctx, tx, r); err != nil {
				if db.IsUniqueViolation(err) {
					return problem.New(apierrors.UpdateInProgress, "Node "+name+" has an update in progress.")
				}
				return err
			}
			p, err := activity.Properties(genactivity.AdminUpdateNodeStartProperties{ToVersion: r.ToVersion})
			if err != nil {
				return err
			}
			if err := s.record(ctx, tx, activity.With(activity.Origin(ctx, subj), adminUpdateNodeStart, p, subject("node", id), subject("update_run", r.ID))); err != nil {
				return err
			}
			runs[i] = r
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.Dispatch(ctx); err != nil {
		s.Logger.WarnContext(ctx, "Node update dispatch deferred", "error", err.Error())
	}
	out := make([]openapi.UpdateRun, 0, len(runs))
	for _, r := range runs {
		if fresh, err := getRun(ctx, s.Pool, r.ID); err == nil {
			r = fresh
		}
		out = append(out, r.API())
	}
	return out, nil
}

// inImage reports whether a node said that its daemon runs from the container
// image. Such a daemon refuses UpdateDaemon (SPEC-0017 D14). A node that
// reported nothing gets its request, and answers it.
func inImage(deployment *string) bool {
	return deployment != nil && *deployment == infra.DeploymentImage
}

// newerContract reports whether contract a is newer than b ("vMAJOR.MINOR").
func newerContract(a, b string) bool {
	pa, pb := contractParts(a), contractParts(b)
	if pa == nil || pb == nil {
		return a != b
	}
	if pa[0] != pb[0] {
		return pa[0] > pb[0]
	}
	return pa[1] > pb[1]
}

func contractParts(s string) []int {
	if !validContract(s) {
		return nil
	}
	a, b, _ := strings.Cut(s[1:], ".")
	var x, y int
	if _, err := fmt.Sscan(a, &x); err != nil {
		return nil
	}
	if _, err := fmt.Sscan(b, &y); err != nil {
		return nil
	}
	return []int{x, y}
}

var channelEnum = map[string]daemonv1.ReleaseChannel{
	release.ChannelStable: daemonv1.ReleaseChannel_RELEASE_CHANNEL_STABLE,
	release.ChannelBeta:   daemonv1.ReleaseChannel_RELEASE_CHANNEL_BETA,
}

// Dispatch sends UpdateDaemon to requested node runs while fewer than
// MaxConcurrentNodes run (D15): oldest first, only to online v1.9 nodes on
// their current epoch; a node that is offline keeps its run requested, and a
// run whose node runs from the container image by now fails (inImage). It
// is idempotent (the periodic job and every start call it).
func (s *Service) Dispatch(ctx context.Context) error {
	if s.Send == nil {
		return nil
	}
	type pending struct {
		run   Run
		epoch int64
	}
	var send []pending
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		send = send[:0]
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('updates.dispatch', 0))`); err != nil {
			return err
		}
		var running int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM updates.runs WHERE target = 'node' AND state = 'running'`).Scan(&running); err != nil {
			return err
		}
		if running >= MaxConcurrentNodes {
			return nil
		}
		candidates, err := queryRuns(ctx, tx, `WHERE target = 'node' AND state = 'requested' ORDER BY created_at, id LIMIT 100 FOR UPDATE`)
		if err != nil {
			return err
		}
		now := s.Clock.Now()
		for _, r := range candidates {
			if running >= MaxConcurrentNodes {
				break
			}
			var epoch int64
			var seen *time.Time
			var contract, deployment *string
			if err := tx.QueryRow(ctx, `SELECT enrollment_epoch, last_seen_at, contract_version, deployment FROM infra.nodes WHERE id = $1`, *r.NodeID).Scan(&epoch, &seen, &contract, &deployment); err != nil {
				return err
			}
			if inImage(deployment) {
				// The node changed to the image while its run waited.
				if _, err := tx.Exec(ctx, `UPDATE updates.runs SET state = 'failed', step = 'fetch', failed_step = 'fetch', error_code = $2, detail = $3, updated_at = $4, finished_at = $4 WHERE id = $1`,
					r.ID, string(apierrors.FeatureUnavailable), "the node runs as a Docker image; update it with Docker Compose on its host", now.UTC().Truncate(time.Microsecond)); err != nil {
					return err
				}
				continue
			}
			n := infra.Node{Epoch: epoch, LastSeenAt: seen, ContractVersion: contract}
			if !n.Online(now) || !n.Supported() {
				continue
			}
			cmd := ids.New(ids.Command)
			step := "fetch"
			r.CommandID, r.Epoch, r.State, r.Step = &cmd, &epoch, StateRunning, &step
			if _, err := tx.Exec(ctx, `UPDATE updates.runs SET state = 'running', step = 'fetch', command_id = $2, epoch = $3, updated_at = $4 WHERE id = $1`,
				r.ID, cmd, epoch, now.UTC().Truncate(time.Microsecond)); err != nil {
				return err
			}
			send = append(send, pending{r, epoch})
			running++
		}
		return nil
	})
	if err != nil {
		return err
	}
	// After the commit (no network call in the transaction): a send that
	// does not reach the stream leaves the command to the daemon's Hello or
	// the expiry below.
	for _, p := range send {
		cmd := &daemonv1.Command{CommandId: *p.run.CommandID, ExpiresAt: timestamppb.New(s.Clock.Now().Add(CommandTTL)),
			Action: &daemonv1.Command_UpdateDaemon{UpdateDaemon: &daemonv1.UpdateDaemon{RunId: p.run.ID, Version: p.run.ToVersion, Channel: channelEnum[p.run.Channel]}}}
		if err := s.Send(ctx, *p.run.NodeID, p.epoch, cmd); err != nil {
			s.Logger.WarnContext(ctx, "UpdateDaemon not delivered; the run fails at its expiry unless the node reports it", "node_id", *p.run.NodeID, "run_id", p.run.ID, "error", err.Error())
		}
	}
	return s.expire(ctx)
}

// expire fails running node runs whose command expired without any report
// (command_expired).
func (s *Service) expire(ctx context.Context) error {
	now := s.Clock.Now().UTC().Truncate(time.Microsecond)
	_, err := s.Pool.Exec(ctx, `UPDATE updates.runs SET state = 'failed', failed_step = step, error_code = 'command_expired', updated_at = $1, finished_at = $1
		WHERE target = 'node' AND state = 'running' AND updated_at < $2`, now, now.Add(-CommandTTL))
	return err
}

// phaseStep maps an UpdatePhase to the UpdateStep of a node run.
func phaseStep(p daemonv1.UpdatePhase) string {
	switch p {
	case daemonv1.UpdatePhase_UPDATE_PHASE_FETCHING:
		return "fetch"
	case daemonv1.UpdatePhase_UPDATE_PHASE_VERIFYING:
		return "verify"
	case daemonv1.UpdatePhase_UPDATE_PHASE_STAGED:
		return "stage"
	case daemonv1.UpdatePhase_UPDATE_PHASE_INSTALLING:
		return "install"
	case daemonv1.UpdatePhase_UPDATE_PHASE_RESTARTING:
		return "restart"
	case daemonv1.UpdatePhase_UPDATE_PHASE_CHECKING, daemonv1.UpdatePhase_UPDATE_PHASE_SUCCEEDED:
		return "check"
	case daemonv1.UpdatePhase_UPDATE_PHASE_ROLLING_BACK, daemonv1.UpdatePhase_UPDATE_PHASE_ROLLED_BACK, daemonv1.UpdatePhase_UPDATE_PHASE_ROLLBACK_FAILED:
		return "rollback"
	default:
		return ""
	}
}

// ApplyUpdateStatusTx consumes a ConnectRequest.update_status sample of
// nodeID (D16): only for a running run sent to that node in its epoch
// (S-04); anything else is dropped. Samples never settle a run.
func (s *Service) ApplyUpdateStatusTx(ctx context.Context, tx pgx.Tx, nodeID string, epoch int64, st *daemonv1.UpdateStatus) error {
	if !ids.Valid(ids.UpdateRun, st.GetRunId()) {
		return nil
	}
	step := phaseStep(st.GetPhase())
	if step == "" || step == "rollback" && st.GetPhase() != daemonv1.UpdatePhase_UPDATE_PHASE_ROLLING_BACK {
		return nil
	}
	done, total := st.GetBytesDone(), st.GetBytesTotal()
	if done > 1<<40 || total > 1<<40 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE updates.runs SET step = $4, bytes_done = $5, bytes_total = $6, updated_at = $7
		WHERE id = $1 AND node_id = $2 AND epoch = $3 AND state = 'running'`,
		st.GetRunId(), nodeID, epoch, step, int64(done), int64(total), s.Clock.Now().UTC().Truncate(time.Microsecond))
	return err
}

// ApplyResultTx settles the run of an UpdateDaemon result of nodeID (the
// stream's CommandResult or Hello's CommandStatus.result): found is false
// for a command that is not a node run of that node (S-04). The binding is
// node and command (node identity, S-04); the epoch is not compared, so a
// result a re-enrolled node reports for its old command still settles it.
func (s *Service) ApplyResultTx(ctx context.Context, tx pgx.Tx, nodeID string, _ int64, res *daemonv1.CommandResult) (bool, error) {
	if !ids.Valid(ids.Command, res.GetCommandId()) {
		return false, nil
	}
	var id, state string
	err := tx.QueryRow(ctx, `SELECT id, state FROM updates.runs WHERE command_id = $1 AND node_id = $2 AND target = 'node' FOR UPDATE`,
		res.GetCommandId(), nodeID).Scan(&id, &state)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if Finished(state) {
		return true, nil
	}
	o := res.GetUpdateDaemon()
	final := StateSucceeded
	var failed, code *string
	switch {
	case res.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED && o.GetPhaseReached() == daemonv1.UpdatePhase_UPDATE_PHASE_SUCCEEDED:
	case res.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED:
		final, code = StateFailed, ptr(string(apierrors.Internal))
	default:
		code = ptr(res.GetErrorCode())
		if *code == "" {
			code = ptr(string(apierrors.Internal))
		}
		switch o.GetPhaseReached() {
		case daemonv1.UpdatePhase_UPDATE_PHASE_ROLLED_BACK:
			final = StateRolledBack
		case daemonv1.UpdatePhase_UPDATE_PHASE_ROLLBACK_FAILED:
			final = StateRollbackFailed
		default:
			final = StateFailed
		}
		if f := phaseStep(o.GetFailedPhase()); f != "" {
			failed = &f
		}
	}
	var detail *string
	if d := o.GetDetail(); d != "" {
		d = truncateUTF8(detailRedactor.String(d), 4096)
		detail = &d
	}
	step := phaseStep(o.GetPhaseReached())
	now := s.Clock.Now().UTC().Truncate(time.Microsecond)
	_, err = tx.Exec(ctx, `UPDATE updates.runs SET state = $2, step = coalesce(nullif($3, ''), step), failed_step = $4, error_code = $5, detail = $6,
		updated_at = $7, finished_at = $7 WHERE id = $1`, id, final, step, failed, code, detail, now)
	return true, err
}

// ApplyStatusTx applies a Hello CommandStatus of nodeID: an open entry of a
// node run keeps it running, a settled one is ApplyResultTx (D16: a result
// missed during the daemon's restart is settled from Hello).
func (s *Service) ApplyStatusTx(ctx context.Context, tx pgx.Tx, nodeID string, epoch int64, st *daemonv1.CommandStatus) (bool, error) {
	if res := st.GetResult(); res != nil && res.GetCommandId() == st.GetCommandId() {
		return s.ApplyResultTx(ctx, tx, nodeID, epoch, res)
	}
	if !ids.Valid(ids.Command, st.GetCommandId()) {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE updates.runs SET updated_at = $3 WHERE command_id = $1 AND node_id = $2 AND target = 'node' AND state = 'running'`,
		st.GetCommandId(), nodeID, s.Clock.Now().UTC().Truncate(time.Microsecond))
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() > 0 {
		return true, nil
	}
	var exists bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM updates.runs WHERE command_id = $1 AND node_id = $2)`, st.GetCommandId(), nodeID).Scan(&exists)
	return exists, err
}
