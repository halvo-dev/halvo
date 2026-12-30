package schedules

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/cron"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Run is the public execution history, never the frozen authority or payload.
type Run struct {
	ID                          string     `json:"id"`
	Kind                        string     `json:"kind"`
	State                       string     `json:"state"`
	ScheduledFor                *time.Time `json:"scheduled_for"`
	Started                     *time.Time `json:"started_at"`
	Finished                    *time.Time `json:"finished_at"`
	Steps                       []Step     `json:"steps"`
	server, authority, schedule string
	online                      bool
	deadline                    time.Time
}

// Step is the public status of a frozen task; private fields carry its intent.
type Step struct {
	Sequence        int        `json:"sequence"`
	State           string     `json:"state"`
	Started         *time.Time `json:"started_at"`
	Finished        *time.Time `json:"finished_at"`
	ErrorType       *string    `json:"error_type"`
	task            Task
	effect          string
	linked          bool
	ready, deadline time.Time
	code            *string
}

func effectID(run string, seq int, backup bool) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s/%d", run, seq)))
	u, _ := ids.Parse(ids.ScheduleRun, run)
	copy(sum[:6], u[:6])
	sum[6] = sum[6]&15 | 0x70
	sum[8] = sum[8]&63 | 0x80
	n := new(big.Int).SetBytes(sum[:16])
	mask := big.NewInt(31)
	var out [26]byte
	for i := 25; i >= 0; i-- {
		v := new(big.Int).And(n, mask).Int64()
		out[i] = "0123456789abcdefghjkmnpqrstvwxyz"[v]
		n.Rsh(n, 5)
	}
	prefix := "cmd_"
	if backup {
		prefix = "bkp_"
	}
	return prefix + string(out[:])
}

func (s *Service) reserve(ctx context.Context, tx pgx.Tx, v Schedule, kind, state string, slot *time.Time) (Run, error) {
	now := s.Clock.Now().UTC()
	r := Run{ID: ids.New(ids.ScheduleRun), Kind: kind, State: state, ScheduledFor: slot, Steps: []Step{}}
	total := time.Duration(0)
	for _, t := range v.Tasks {
		total += time.Duration(t.Offset) * time.Second
	}
	deadline := now.Add(total + time.Hour)
	var finished *time.Time
	if state != "queued" {
		finished = &now
	}
	r.Finished = finished
	_, err := tx.Exec(ctx, `INSERT INTO schedules.runs(id,schedule_id,schedule_ref,server_id,authority_user_id,schedule_version,only_when_online,kind,state,scheduled_for,created_at,deadline,finished_at) VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, r.ID, v.ID, v.ServerID, v.Authority, v.Version, v.OnlyOnline, kind, state, slot, now, deadline, finished)
	if err != nil {
		return r, err
	}
	if state != "queued" {
		if _, err = tx.Exec(ctx, `UPDATE schedules.schedules SET last_run_at=$2,last_run_state=$3 WHERE id=$1`, v.ID, now, state); err != nil {
			return r, err
		}
		// A run reserved in a terminal state (skipped) is finished at once.
		return r, s.recordRun(ctx, tx, v.ServerID, v.ID, r.ID, kind, state)
	}
	for i, t := range v.Tasks {
		// settle sets the times of a later step when it is its turn.
		ready, limit := deadline, deadline
		if i == 0 {
			ready = now.Add(time.Duration(t.Offset) * time.Second)
			bound, err := stepBound(ctx, tx, v.ServerID, t.Action, t.Payload)
			if err != nil {
				return r, err
			}
			limit = minTime(ready.Add(bound), deadline)
		}
		_, err := tx.Exec(ctx, `INSERT INTO schedules.run_steps(run_id,sequence,action,payload,offset_seconds,continue_on_failure,state,effect_id,ready_at,deadline) VALUES($1,$2,$3,$4,$5,$6,'waiting',$7,$8,$9)`, r.ID, t.Sequence, t.Action, t.Payload, t.Offset, t.Continue, effectID(r.ID, t.Sequence, t.Action == "backup"), ready, limit)
		if err != nil {
			return r, err
		}
		r.Steps = append(r.Steps, Step{Sequence: t.Sequence, State: "waiting"})
	}
	seq := 0
	ready := now
	if len(v.Tasks) > 0 {
		seq = v.Tasks[0].Sequence
		ready = now.Add(time.Duration(v.Tasks[0].Offset) * time.Second)
	}
	if err := s.enqueue(ctx, tx, r.ID, seq, ready); err != nil {
		return r, err
	}
	return r, nil
}

// Bounds of a step (SPEC-0007 D81).
const (
	minStepBound = 10 * time.Minute
	powerMargin  = 5 * time.Minute
)

// stepBound is how long a step may take before the run gives up on it. A power
// step gets the timeouts of the egg that apply to it, so that a server that
// uses them in full does not fail the step.
func stepBound(ctx context.Context, tx pgx.Tx, server, action string, payload []byte) (time.Duration, error) {
	if action != "power" {
		return minStepBound, nil
	}
	var p struct {
		Power string `json:"power"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return 0, err
	}
	var stop, start int
	err := tx.QueryRow(ctx, `SELECT coalesce((e.definition->>'stop_timeout_seconds')::int,0),coalesce((e.definition->>'startup_timeout_seconds')::int,0) FROM servers.servers s JOIN eggs.eggs e ON e.id=s.egg_id WHERE s.id=$1`, server).Scan(&stop, &start)
	if db.IsNoRows(err) {
		return minStepBound, nil
	}
	if err != nil {
		return 0, err
	}
	bound := powerMargin
	if p.Power == servers.ActionStop || p.Power == servers.ActionRestart {
		bound += time.Duration(stop) * time.Second
	}
	if p.Power == servers.ActionStart || p.Power == servers.ActionRestart {
		bound += time.Duration(start) * time.Second
	}
	return max(bound, minStepBound), nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
func (s *Service) enqueue(ctx context.Context, tx pgx.Tx, id string, seq int, at time.Time) error {
	return s.Inserter.InsertTx(ctx, tx, RunArgs{RunID: id, Sequence: seq}, &river.InsertOpts{ScheduledAt: at, MaxAttempts: 10000})
}

// Execute reserves a manual run, checking the caller's complete effective task
// set while retaining the saved schedule authority for subsequent execution.
func (s *Service) Execute(ctx context.Context, sub authz.Subject, server, id string) (Run, error) {
	var out Run
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.check(ctx, tx, sub, server, permissions.ServerSchedulesUpdate, true); err != nil {
			return err
		}
		v, err := get(ctx, tx, server, id, true)
		if err != nil {
			return err
		}
		if err := s.actionChecks(ctx, tx, sub, server, v.Tasks); err != nil {
			return err
		}
		// SPEC-0014 D70: no manual run while the node is in maintenance mode.
		if err := nodemaint.Check(ctx, tx, server); err != nil {
			return err
		}
		var busy bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schedules.runs WHERE schedule_id=$1 AND state IN ('queued','waiting','running'))`, id).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return problem.New(apierrors.ScheduleRunning, "")
		}
		if out, err = s.reserve(ctx, tx, v, "manual", "queued", nil); err != nil {
			return err
		}
		return s.record(ctx, tx, sub, server, genactivity.ServerScheduleExecute, map[string]any{"run_id": out.ID}, scheduleSubject(id))
	})
	return out, domain(err)
}

// Dispatch advances the clock before execution and reserves at most one latest
// missed slot. SKIP LOCKED and the partial unique index protect every instance.
func (s *Service) Dispatch(ctx context.Context) error {
	now := s.Clock.Now()
	var cursor time.Time
	cursorID := ""
	var failures error
	for {
		rows, err := s.Pool.Query(ctx, `SELECT id,next_run_at FROM schedules.schedules WHERE active AND next_run_at<=$1 AND ($2='' OR (next_run_at,id)>($3,$2)) ORDER BY next_run_at,id LIMIT 100`, now, cursorID, cursor)
		if err != nil {
			return errors.Join(failures, err)
		}
		type dueRow struct {
			id string
			at time.Time
		}
		var due []dueRow
		for rows.Next() {
			var row dueRow
			if err := rows.Scan(&row.id, &row.at); err != nil {
				rows.Close()
				return errors.Join(failures, err)
			}
			due = append(due, row)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return errors.Join(failures, err)
		}
		for _, row := range due {
			if err := ctx.Err(); err != nil {
				return errors.Join(failures, err)
			}
			// Cursor progress also excludes locked or unrepairable rows from
			// this tick; neither can starve healthy rows in a later batch.
			cursor, cursorID = row.at, row.id
			failures = errors.Join(failures, s.dispatchSchedule(ctx, row.id, now))
		}
		if len(due) < 100 {
			return failures
		}
	}
}

var errCronSearch = errors.New("schedules: cron search needs retry")

func (s *Service) dispatchSchedule(ctx context.Context, id string, now time.Time) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var server string
		err := tx.QueryRow(ctx, `SELECT server_id FROM schedules.schedules WHERE id=$1 AND active AND next_run_at<=$2 FOR UPDATE SKIP LOCKED`, id, now).Scan(&server)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		// The parent lock survives rollback of a failing row's savepoint.
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		err = s.dispatchDue(ctx, sp, server, id, now)
		if err == nil {
			return sp.Commit(ctx)
		}
		if rollback := sp.Rollback(ctx); rollback != nil {
			return errors.Join(err, rollback)
		}
		code := problem.CodeOf(err)
		urn := "urn:halvo:problem:" + string(code)
		retry := errors.Is(err, errCronSearch)
		if s.Logger != nil {
			s.Logger.ErrorContext(ctx, "schedule dispatch failed", "schedule_id", id, "error_type", urn, "retry", retry)
		}
		if _, err := tx.Exec(ctx, `UPDATE schedules.schedules SET active=$4,next_run_at=CASE WHEN $4 THEN $3::timestamptz+interval '1 minute' ELSE next_run_at END,paused_reason=NULL,dispatch_error_type=$2,last_run_state='failed',last_run_at=$3,updated_at=$3 WHERE id=$1`, id, urn, now, retry); err != nil {
			return err
		}
		if retry {
			return nil
		}
		// SPEC-0008 D5: a dispatch failure that cannot heal deactivates
		// the schedule; the reason is the error code.
		return s.record(ctx, tx, authz.Subject{}, server, genactivity.ServerSchedulePaused, map[string]any{"reason": string(code)}, scheduleSubject(id))
	})
}

func (s *Service) dispatchDue(ctx context.Context, tx pgx.Tx, server, id string, now time.Time) error {
	// Re-read after locking: task and parent snapshots must agree even when
	// the initial READ COMMITTED lock rechecked a concurrently updated row.
	v, err := get(ctx, tx, server, id, false)
	if err != nil {
		return err
	}
	e, err := cron.Parse(v.Cron)
	if err != nil {
		return cronInvalid()
	}
	if v.Timezone == "Local" {
		return invalid("/timezone")
	}
	loc, err := time.LoadLocation(v.Timezone)
	if err != nil {
		return invalid("/timezone")
	}
	next, ok := e.Next(now, loc)
	if !ok {
		return errors.Join(errCronSearch, cronInvalid())
	}
	slot, ok := e.Prev(now, loc)
	if !ok {
		return errors.Join(errCronSearch, cronInvalid())
	}
	if _, err := tx.Exec(ctx, `UPDATE schedules.schedules SET next_run_at=$2,dispatch_error_type=NULL WHERE id=$1`, id, next); err != nil {
		return err
	}
	var exists, busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schedules.runs WHERE schedule_ref=$1 AND kind='due' AND scheduled_for=$2),EXISTS(SELECT 1 FROM schedules.runs WHERE schedule_id=$1 AND state IN ('queued','waiting','running'))`, id, slot).Scan(&exists, &busy); err != nil {
		return err
	}
	if exists {
		return nil
	}
	state := "queued"
	if busy {
		state = "skipped_overlap"
	} else if now.Sub(slot) > 15*time.Minute {
		state = "skipped_missed"
	}
	_, err = s.reserve(ctx, tx, v, "due", state, &slot)
	return err
}

const runSelect = `SELECT id,kind,state,scheduled_for,started_at,finished_at,server_id,authority_user_id,schedule_ref,only_when_online,deadline FROM schedules.runs `

func scanRun(row pgx.Row) (Run, error) {
	var r Run
	r.Steps = []Step{}
	err := row.Scan(&r.ID, &r.Kind, &r.State, &r.ScheduledFor, &r.Started, &r.Finished, &r.server, &r.authority, &r.schedule, &r.online, &r.deadline)
	r.ScheduledFor, r.Started, r.Finished = utc(r.ScheduledFor), utc(r.Started), utc(r.Finished)
	return r, err
}

// steps reads the steps of a run, for a list without their payloads, which can
// be large.
func steps(ctx context.Context, q db.DBTX, id string, payloads bool) ([]Step, error) {
	rows, err := q.Query(ctx, `SELECT sequence,state,started_at,finished_at,error_code,action,CASE WHEN $2 THEN payload END,offset_seconds,continue_on_failure,effect_id,effect_linked,ready_at,deadline FROM schedules.run_steps WHERE run_id=$1 ORDER BY sequence`, id, payloads)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Step{}
	for rows.Next() {
		var v Step
		err := rows.Scan(&v.Sequence, &v.State, &v.Started, &v.Finished, &v.code, &v.task.Action, &v.task.Payload, &v.task.Offset, &v.task.Continue, &v.effect, &v.linked, &v.ready, &v.deadline)
		if err != nil {
			return nil, err
		}
		v.task.Sequence = v.Sequence
		v.Started, v.Finished = utc(v.Started), utc(v.Finished)
		if v.code != nil {
			urn := "urn:halvo:problem:" + *v.code
			v.ErrorType = &urn
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Processing returns the IDs of the schedules of a server that have a run which
// has not ended (server.schedules.read).
func (s *Service) Processing(ctx context.Context, sub authz.Subject, server string) ([]string, error) {
	if err := s.CheckClient(ctx, sub, server, permissions.ServerSchedulesRead); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT r.schedule_id FROM schedules.runs r JOIN schedules.schedules s ON s.id=r.schedule_id
		WHERE s.server_id=$1 AND r.state IN ('queued','waiting','running') ORDER BY r.schedule_id`, server)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Runs lists the latest fifty runs and their public status, in one snapshot.
func (s *Service) Runs(ctx context.Context, sub authz.Subject, server, id string) ([]Run, error) {
	if err := s.CheckClient(ctx, sub, server, permissions.ServerSchedulesRead); err != nil {
		return nil, err
	}
	var there bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schedules.schedules WHERE server_id=$1 AND id=$2)`, server, id).Scan(&there); err != nil {
		return nil, err
	}
	if !there {
		return nil, missing()
	}
	out := []Run{}
	err := db.InReadSnapshot(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, runSelect+`WHERE schedule_ref=$1 ORDER BY created_at DESC,id DESC LIMIT 50`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			r, err := scanRun(rows)
			if err != nil {
				rows.Close()
				return err
			}
			out = append(out, r)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for i := range out {
			out[i].Steps, err = steps(ctx, tx, out[i].ID, false)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

var errSettled = errors.New("schedules: effect already linked or step fenced")

func (s *Service) authority(ctx context.Context, tx pgx.Tx, r Run, t Task) (authz.Subject, error) {
	sub := authz.Subject{UserID: r.authority}
	var owner, runtime, install string
	var suspended, deleting, restoring bool
	err := tx.QueryRow(ctx, `SELECT owner_id,runtime_state,coalesce(install_state,''),suspended_at IS NOT NULL,deletion_state IS NOT NULL,restore_state IS NOT NULL FROM servers.servers WHERE id=$1`, r.server).Scan(&owner, &runtime, &install, &suspended, &deleting, &restoring)
	if db.IsNoRows(err) {
		return sub, missing()
	}
	if err != nil {
		return sub, err
	}
	switch {
	case deleting:
		return sub, missing()
	case suspended:
		return sub, problem.New(apierrors.ServerSuspended, "")
	case restoring:
		return sub, problem.New(apierrors.ServerRestoring, "")
	case install == "pending" || install == "running":
		return sub, problem.New(apierrors.ServerInstalling, "")
	}
	// SPEC-0011 D29: the server's tasks are skipped with server_transferring.
	if err := transferstate.Conflict(ctx, tx, r.server); err != nil {
		return sub, err
	}
	// SPEC-0014 D70: and with node_maintenance while the node is in
	// maintenance mode (read per step, so a run after it ends proceeds).
	if err := nodemaint.Check(ctx, tx, r.server); err != nil {
		return sub, err
	}
	// A missing or suspended authority has lost its authority (SPEC-0007
	// D9; suspension refuses every way of acting, SPEC-0010 D33, SPEC-0009
	// D51): the step fails with schedule_authority_lost and the schedule
	// pauses until someone with the permissions re-saves it.
	var userSuspended bool
	err = tx.QueryRow(ctx, `SELECT root_admin,suspended_at IS NOT NULL FROM auth.users WHERE id=$1`, sub.UserID).Scan(&sub.RootAdmin, &userSuspended)
	if db.IsNoRows(err) {
		return sub, problem.New(apierrors.ScheduleAuthorityLost, "")
	}
	if err != nil {
		return sub, err
	}
	if userSuspended {
		return sub, problem.New(apierrors.ScheduleAuthorityLost, "")
	}
	if err := s.az(tx).Check(uncached{ctx}, sub, actionPermission(t), authz.Server(r.server, owner)); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return sub, problem.New(apierrors.ScheduleAuthorityLost, "")
		}
		return sub, err
	}
	return sub, nil
}

// Advance performs one durable state-machine transition. A positive duration
// asks River to snooze for an acknowledgement; offsets use ScheduledAt jobs.
func (s *Service) Advance(ctx context.Context, id string) (time.Duration, error) {
	var run Run
	var step Step
	effect := false
	wait := time.Duration(0)
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// Parent first matches dispatcher/CRUD ordering; no server/daemon work
		// occurs while holding these locks.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM schedules.schedules WHERE id=(SELECT schedule_ref FROM schedules.runs WHERE id=$1) FOR UPDATE`, id); err != nil {
			return err
		}
		var err error
		run, err = scanRun(tx.QueryRow(ctx, runSelect+`WHERE id=$1 FOR UPDATE`, id))
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if run.State == "skipped_deleted" {
			wait, err = s.deletedEffects(ctx, tx, run)
			return err
		}
		if terminalRun(run.State) {
			return nil
		}
		all, err := steps(ctx, tx, id, true)
		if err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM servers.servers WHERE id=$1 AND deletion_state IS NULL)`, run.server).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return s.finish(ctx, tx, run, "skipped_deleted")
		}
		index := -1
		for i, v := range all {
			if !terminalStep(v.State) {
				index = i
				step = v
				break
			}
		}
		if index < 0 {
			state := "succeeded"
			for _, v := range all {
				if v.State != "succeeded" {
					state = "failed"
				}
			}
			return s.finish(ctx, tx, run, state)
		}
		now := s.Clock.Now()
		if !now.Before(run.deadline) || !now.Before(step.deadline) {
			if step.linked && step.task.Action == "backup" && now.Before(run.deadline) {
				state, code, err := s.backupAtDeadline(ctx, tx, step)
				if err != nil {
					return err
				}
				return s.settle(ctx, tx, run, step, state, code)
			}
			return s.settle(ctx, tx, run, step, "timed_out", apierrors.ScheduleStepTimeout)
		}
		if now.Before(step.ready) {
			wait = step.ready.Sub(now)
			return nil
		}
		if run.Started == nil {
			if run.online {
				online, err := servers.Online(ctx, tx, run.server)
				if err != nil {
					return err
				}
				if !online {
					return s.finish(ctx, tx, run, "skipped_offline")
				}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE schedules.runs SET state='running',started_at=coalesce(started_at,$2) WHERE id=$1`, id, now); err != nil {
			return err
		}
		if step.linked {
			state, code, done, err := s.effectState(ctx, tx, step)
			if err != nil {
				return err
			}
			if done {
				return s.settle(ctx, tx, run, step, state, code)
			}
			wait = min(5*time.Second, step.deadline.Sub(now))
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE schedules.run_steps SET intent=true,state='running',started_at=coalesce(started_at,$3) WHERE run_id=$1 AND sequence=$2`, id, step.Sequence, now); err != nil {
			return err
		}
		effect = true
		return nil
	})
	if err != nil || !effect {
		return wait, err
	}
	// No schedule/run transaction is open here. The service takes its normal
	// node/server locks and executes this link before its effect, atomically.
	link := func(tx pgx.Tx) error {
		var linked bool
		var state string
		var deadline time.Time
		if err := tx.QueryRow(ctx, `SELECT effect_linked,state,deadline FROM schedules.run_steps WHERE run_id=$1 AND sequence=$2 FOR UPDATE`, id, step.Sequence).Scan(&linked, &state, &deadline); err != nil {
			return err
		}
		if linked || terminalStep(state) || !s.Clock.Now().Before(deadline) {
			return errSettled
		}
		if _, err := s.authority(ctx, tx, run, step.task); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE schedules.run_steps SET effect_linked=true WHERE run_id=$1 AND sequence=$2`, id, step.Sequence)
		return err
	}
	var sub authz.Subject
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error { var err error; sub, err = s.authority(ctx, tx, run, step.task); return err })
	if err == nil {
		var payload struct {
			Power   string `json:"power"`
			Command string `json:"command"`
			Backup  struct {
				Ignored []string `json:"ignored"`
			} `json:"backup"`
			DeleteFiles []string `json:"delete_files"`
		}
		if err = json.Unmarshal(step.task.Payload, &payload); err != nil {
			return 0, err
		}
		switch step.task.Action {
		case "power":
			err = s.Servers.ScheduledPower(ctx, sub, run.server, payload.Power, step.effect, link)
		case "command":
			err = s.Servers.ScheduledConsole(ctx, sub, run.server, payload.Command, step.effect, link)
		case "backup":
			_, err = s.Backups.CreateScheduled(ctx, sub, run.server, step.effect, backups.CreateInput{Ignored: payload.Backup.Ignored}, link)
		case servers.ActionDeleteFiles:
			err = s.Servers.ScheduledDeleteFiles(ctx, sub, run.server, payload.DeleteFiles, step.effect, link)
		}
	}
	if errors.Is(err, errSettled) {
		return s.Advance(ctx, id)
	}
	if err == nil {
		return 5 * time.Second, nil
	}
	code := problem.CodeOf(err)
	if code == apierrors.Internal {
		return 0, err
	}
	// A removal can win between the preflight and the normal service's early
	// authorization. Classify against the current server/authority again.
	if code == apierrors.Forbidden || code == apierrors.NotFound {
		check := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error { _, err := s.authority(ctx, tx, run, step.task); return err })
		if check != nil {
			code = problem.CodeOf(check)
		}
	}
	if code == apierrors.CrashLocked {
		// SPEC-0014 D67 (TASK-0136): skipped, never sent.
		return 0, s.endStep(ctx, run, step, "skipped", code)
	}
	return 0, s.failStep(ctx, run, step, code)
}

func terminalRun(v string) bool { return v != "queued" && v != "waiting" && v != "running" }
func terminalStep(v string) bool {
	return v == "succeeded" || v == "failed" || v == "uncertain" || v == "timed_out" || v == "skipped"
}
func (s *Service) finish(ctx context.Context, tx pgx.Tx, r Run, state string) error {
	now := s.Clock.Now()
	if _, err := tx.Exec(ctx, `UPDATE schedules.run_steps SET state='skipped',finished_at=$2 WHERE run_id=$1 AND state IN ('pending','waiting','running')`, r.ID, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE schedules.runs SET state=$2,finished_at=$3 WHERE id=$1`, r.ID, state, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE schedules.schedules SET last_run_at=$2,last_run_state=$3 WHERE id=$1`, r.schedule, now, state); err != nil {
		return err
	}
	return s.recordRun(ctx, tx, r.server, r.schedule, r.ID, r.Kind, state)
}
func (s *Service) settle(ctx context.Context, tx pgx.Tx, r Run, step Step, state string, code apierrors.Code) error {
	now := s.Clock.Now()
	var stored *string
	if code != "" {
		v := string(code)
		stored = &v
	}
	if _, err := tx.Exec(ctx, `UPDATE schedules.run_steps SET state=$3,error_code=$4,finished_at=$5 WHERE run_id=$1 AND sequence=$2 AND state IN ('waiting','running','pending')`, r.ID, step.Sequence, state, stored, now); err != nil {
		return err
	}
	if code == apierrors.ScheduleAuthorityLost {
		tag, err := tx.Exec(ctx, `UPDATE schedules.schedules SET active=false,paused_reason='schedule_authority_lost',updated_at=$2 WHERE id=$1 AND authority_user_id=$3`, r.schedule, now, r.authority)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			if err := s.record(ctx, tx, authz.Subject{}, r.server, genactivity.ServerSchedulePaused, map[string]any{"reason": "schedule_authority_lost"}, scheduleSubject(r.schedule)); err != nil {
				return err
			}
		}
	}
	if code == apierrors.NotFound {
		var deleted bool
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM servers.servers WHERE id=$1 AND deletion_state IS NULL)`, r.server).Scan(&deleted); err != nil {
			return err
		}
		if deleted {
			return s.finish(ctx, tx, r, "skipped_deleted")
		}
	}
	if state != "succeeded" && (!step.task.Continue || code == apierrors.ScheduleAuthorityLost) {
		return s.finish(ctx, tx, r, "failed")
	}
	if !now.Before(r.deadline) {
		return s.finish(ctx, tx, r, "failed")
	}
	var seq, offset int
	var action string
	var payload []byte
	err := tx.QueryRow(ctx, `SELECT sequence,offset_seconds,action,payload FROM schedules.run_steps WHERE run_id=$1 AND sequence>$2 ORDER BY sequence LIMIT 1`, r.ID, step.Sequence).Scan(&seq, &offset, &action, &payload)
	if db.IsNoRows(err) {
		state := "succeeded"
		var failed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schedules.run_steps WHERE run_id=$1 AND state<>'succeeded')`, r.ID).Scan(&failed); err != nil {
			return err
		}
		if failed {
			state = "failed"
		}
		return s.finish(ctx, tx, r, state)
	}
	if err != nil {
		return err
	}
	bound, err := stepBound(ctx, tx, r.server, action, payload)
	if err != nil {
		return err
	}
	ready := now.Add(time.Duration(offset) * time.Second)
	if _, err := tx.Exec(ctx, `UPDATE schedules.run_steps SET ready_at=$3,deadline=$4 WHERE run_id=$1 AND sequence=$2`, r.ID, seq, ready, minTime(ready.Add(bound), r.deadline)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE schedules.runs SET state='waiting' WHERE id=$1`, r.ID); err != nil {
		return err
	}
	return s.enqueue(ctx, tx, r.ID, seq, ready)
}

// backupAtDeadline preserves D8's monotonic running-backup acceptance: a
// completion immediately after the boundary cannot make acceptance worse.
func (s *Service) backupAtDeadline(ctx context.Context, tx pgx.Tx, step Step) (string, apierrors.Code, error) {
	var state string
	var code *string
	var started, finished *time.Time
	err := tx.QueryRow(ctx, `SELECT state,error_code,started_at,finished_at FROM backups.backups WHERE id=$1`, step.effect).Scan(&state, &code, &started, &finished)
	if db.IsNoRows(err) {
		return "failed", apierrors.NotFound, nil
	}
	if err != nil {
		return "", "", err
	}
	if state == "failed" {
		value := apierrors.Internal
		if code != nil {
			value = apierrors.Code(*code)
		}
		return "failed", value, nil
	}
	if state == "succeeded" && finished != nil && !finished.After(step.deadline) {
		return "succeeded", "", nil
	}
	if (state == "running" || state == "succeeded") && started != nil && !started.After(step.deadline) && (finished == nil || !finished.Before(step.deadline)) {
		return "succeeded", "", nil
	}
	return "timed_out", apierrors.ScheduleStepTimeout, nil
}

// deletedEffects records already-linked outcomes without starting another
// effect or changing the deleted run's terminal state (D66).
func (s *Service) deletedEffects(ctx context.Context, tx pgx.Tx, r Run) (time.Duration, error) {
	all, err := steps(ctx, tx, r.ID, true)
	if err != nil {
		return 0, err
	}
	wait := time.Duration(0)
	now := s.Clock.Now()
	for _, step := range all {
		if step.State != "skipped" || !step.linked {
			continue
		}
		var state string
		var code apierrors.Code
		done := true
		if !now.Before(step.deadline) {
			if step.task.Action == "backup" {
				state, code, err = s.backupAtDeadline(ctx, tx, step)
			} else {
				state, code = "timed_out", apierrors.ScheduleStepTimeout
			}
		} else {
			state, code, done, err = s.effectState(ctx, tx, step)
		}
		if db.IsNoRows(err) {
			state, code, done, err = "failed", apierrors.NotFound, true, nil
		}
		if err != nil {
			return 0, err
		}
		if !done {
			delay := min(5*time.Second, step.deadline.Sub(now))
			if wait == 0 || delay < wait {
				wait = delay
			}
			continue
		}
		var stored *string
		if code != "" {
			value := string(code)
			stored = &value
		}
		if _, err := tx.Exec(ctx, `UPDATE schedules.run_steps SET state=$3,error_code=$4,finished_at=$5 WHERE run_id=$1 AND sequence=$2 AND state='skipped' AND effect_linked`, r.ID, step.Sequence, state, stored, now); err != nil {
			return 0, err
		}
	}
	return wait, nil
}

func (s *Service) failStep(ctx context.Context, r Run, step Step, code apierrors.Code) error {
	return s.endStep(ctx, r, step, "failed", code)
}

// endStep settles an unlinked step in state with code.
func (s *Service) endStep(ctx context.Context, r Run, step Step, endState string, code apierrors.Code) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM schedules.schedules WHERE id=$1 FOR UPDATE`, r.schedule); err != nil {
			return err
		}
		cur, err := scanRun(tx.QueryRow(ctx, runSelect+`WHERE id=$1 FOR UPDATE`, r.ID))
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if terminalRun(cur.State) {
			return nil
		}
		var state string
		var linked bool
		if err := tx.QueryRow(ctx, `SELECT state,effect_linked FROM schedules.run_steps WHERE run_id=$1 AND sequence=$2 FOR UPDATE`, r.ID, step.Sequence).Scan(&state, &linked); err != nil {
			return err
		}
		if terminalStep(state) || linked {
			return nil
		}
		return s.settle(ctx, tx, cur, step, endState, code)
	})
}

func (s *Service) effectState(ctx context.Context, tx pgx.Tx, step Step) (string, apierrors.Code, bool, error) {
	var state string
	var code *string
	var console *string
	var deleted []byte
	if step.task.Action == "backup" {
		err := tx.QueryRow(ctx, `SELECT state,error_code FROM backups.backups WHERE id=$1`, step.effect).Scan(&state, &code)
		if err != nil {
			return "", "", false, err
		}
		if state == "succeeded" {
			return "succeeded", "", true, nil
		}
		if state == "failed" {
			c := apierrors.Internal
			if code != nil {
				c = apierrors.Code(*code)
			}
			return "failed", c, true, nil
		}
		return "", "", false, nil
	}
	err := tx.QueryRow(ctx, `SELECT status,error_code,console_state,delete_results FROM servers.commands WHERE id=$1`, step.effect).Scan(&state, &code, &console, &deleted)
	if err != nil {
		return "", "", false, err
	}
	if step.task.Action == "command" {
		if console != nil {
			switch *console {
			case "written":
				return "succeeded", "", true, nil
			case "uncertain":
				return "uncertain", apierrors.ConsoleWriteUncertain, true, nil
			case "not_written":
				c := apierrors.Internal
				if code != nil {
					c = apierrors.Code(*code)
				}
				return "failed", c, true, nil
			}
		}
		if code != nil && *code == "command_lost" {
			return "uncertain", apierrors.CommandLost, true, nil
		}
	}
	if state == "succeeded" && step.task.Action == servers.ActionDeleteFiles {
		// The command succeeds once every path was handled; the step only
		// when none of them was refused. Without a stored outcome (a rolled
		// back panel took the result) nobody knows what was deleted.
		if deleted == nil {
			return "failed", apierrors.OperationInterrupted, true, nil
		}
		var results []servers.DeletedPath
		if err := json.Unmarshal(deleted, &results); err != nil {
			return "", "", false, err
		}
		if code := servers.DeleteFilesFailure(results); code != "" {
			return "failed", code, true, nil
		}
	}
	if state == "succeeded" {
		return "succeeded", "", true, nil
	}
	if state == "failed" || state == "expired" {
		c := apierrors.Internal
		if code != nil {
			c = apierrors.Code(*code)
		}
		return "failed", c, true, nil
	}
	return "", "", false, nil
}
