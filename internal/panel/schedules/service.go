// Package schedules manages durable cron schedules and their frozen executions.
package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/cron"
	"github.com/halvo/halvo/internal/shared/ids"
)

// maxSequence is the last place that a task of a schedule can have.
const maxSequence = 10

// Task is the validated effective task, including its discriminated payload.
type Task struct {
	ID       string          `json:"id"`
	Sequence int             `json:"sequence"`
	Action   string          `json:"action"`
	Payload  json.RawMessage `json:"payload"`
	Offset   int             `json:"offset_seconds"`
	Continue bool            `json:"continue_on_failure"`
}

// Schedule is the public read model. Version and ServerID are internal fences.
type Schedule struct {
	ID           string     `json:"id"`
	ServerID     string     `json:"-"`
	Name         string     `json:"name"`
	Cron         string     `json:"cron"`
	Timezone     string     `json:"timezone"`
	Active       bool       `json:"active"`
	OnlyOnline   bool       `json:"only_when_online"`
	Authority    string     `json:"authority_user_id"`
	Version      int64      `json:"-"`
	PausedReason *string    `json:"paused_reason"`
	Next         *time.Time `json:"next_run_at"`
	Last         *time.Time `json:"last_run_at"`
	LastState    *string    `json:"last_run_state"`
	Created      time.Time  `json:"created_at"`
	Updated      time.Time  `json:"updated_at"`
	Tasks        []Task     `json:"tasks"`
}

// Service dependencies are bound once by the composition root.
type Service struct {
	Pool      *pgxpool.Pool
	Clock     clock.Clock
	Authz     *authz.Authorizer
	TxGrants  func(db.DBTX) authz.GrantSource
	Servers   *servers.Service
	Backups   *backups.Service
	Inserter  servers.Inserter
	Logger    *slog.Logger
	TaskLimit func(context.Context, db.DBTX) (int64, error)
	// Recorder records the module's activity events in the change's
	// transaction (SPEC-0008 D6, D57); nil records nothing.
	Recorder genactivity.Recorder
}

type uncached struct{ context.Context }

func (uncached) Value(any) any { return nil }
func invalid(p string) error   { return problem.Validation(problem.Field(p, apierrors.ValidationFailed)) }
func missing() error           { return problem.New(apierrors.NotFound, "") }
func domain(err error) error {
	if db.IsNoRows(err) {
		return missing()
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return problem.New(apierrors.Conflict, "")
	}
	return err
}
func (s *Service) az(q db.DBTX) *authz.Authorizer {
	if s.TxGrants != nil {
		return authz.New(s.TxGrants(q))
	}
	return s.Authz
}

// CheckClient authorizes before HTTP reads a request body; writes repeat it
// under the server row lock, with current grants and without request caching.
func (s *Service) CheckClient(ctx context.Context, sub authz.Subject, server string, p permissions.Permission) error {
	return s.check(ctx, s.Pool, sub, server, p, false)
}
func (s *Service) check(ctx context.Context, q db.DBTX, sub authz.Subject, server string, p permissions.Permission, lock bool) error {
	var owner string
	var suspended, deleting bool
	suffix := ""
	if lock {
		suffix = " FOR UPDATE"
	}
	if err := q.QueryRow(ctx, `SELECT owner_id,suspended_at IS NOT NULL,deletion_state IS NOT NULL FROM servers.servers WHERE id=$1`+suffix, server).Scan(&owner, &suspended, &deleting); err != nil {
		return domain(err)
	}
	az := s.az(q)
	ctx = uncached{ctx}
	res := authz.ServerState(server, owner, suspended, deleting)
	if err := az.Check(ctx, sub, permissions.ServerDetailsRead, res); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return missing()
		}
		return err
	}
	if deleting {
		return missing()
	}
	if suspended {
		return problem.New(apierrors.ServerSuspended, "")
	}
	if err := az.Check(ctx, sub, p, res); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return problem.New(apierrors.Forbidden, "")
		}
		return err
	}
	return nil
}

const scheduleSelect = `SELECT s.id,s.server_id,s.name,s.cron,s.timezone,s.active,s.only_when_online,s.authority_user_id,s.version,s.paused_reason,s.next_run_at,s.last_run_at,s.last_run_state,s.created_at,s.updated_at,coalesce((SELECT jsonb_agg(to_jsonb(t)-'schedule_id' ORDER BY sequence) FROM schedules.tasks t WHERE t.schedule_id=s.id),'[]'::jsonb) FROM schedules.schedules s `

func scanSchedule(row pgx.Row) (Schedule, error) {
	var v Schedule
	var tasks []byte
	err := row.Scan(&v.ID, &v.ServerID, &v.Name, &v.Cron, &v.Timezone, &v.Active, &v.OnlyOnline, &v.Authority, &v.Version, &v.PausedReason, &v.Next, &v.Last, &v.LastState, &v.Created, &v.Updated, &tasks)
	if err == nil {
		err = json.Unmarshal(tasks, &v.Tasks)
		v.Next, v.Last = utc(v.Next), utc(v.Last)
		v.Created, v.Updated = v.Created.UTC(), v.Updated.UTC()
	}
	return v, domain(err)
}

func utc(v *time.Time) *time.Time {
	if v == nil {
		return nil
	}
	value := v.UTC()
	return &value
}
func get(ctx context.Context, q db.DBTX, server, id string, lock bool) (Schedule, error) {
	suffix := ""
	if lock {
		suffix = " FOR UPDATE OF s"
	}
	return scanSchedule(q.QueryRow(ctx, scheduleSelect+`WHERE s.server_id=$1 AND s.id=$2`+suffix, server, id))
}

// Get returns one schedule scoped to its visible server.
func (s *Service) Get(ctx context.Context, sub authz.Subject, server, id string) (Schedule, error) {
	if err := s.CheckClient(ctx, sub, server, permissions.ServerSchedulesRead); err != nil {
		return Schedule{}, err
	}
	return get(ctx, s.Pool, server, id, false)
}

// listBatch is how many schedules List has in memory.
const listBatch = 2

// List calls each with the schedules of the server, oldest first. The patterns
// of their tasks can be large, so it reads a few schedules at a time. It holds
// no connection while each runs, which may wait for a slow client. A schedule
// that is deleted meanwhile is left out.
func (s *Service) List(ctx context.Context, sub authz.Subject, server string, each func(Schedule) error) error {
	if err := s.CheckClient(ctx, sub, server, permissions.ServerSchedulesRead); err != nil {
		return err
	}
	rows, err := s.Pool.Query(ctx, `SELECT id FROM schedules.schedules WHERE server_id=$1 ORDER BY created_at,id`, server)
	if err != nil {
		return err
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for batch := range slices.Chunk(all, listBatch) {
		rows, err := s.Pool.Query(ctx, scheduleSelect+`WHERE s.server_id=$1 AND s.id=ANY($2) ORDER BY s.created_at,s.id`, server, batch)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Schedule, error) { return scanSchedule(row) })
		if err != nil {
			return err
		}
		for _, v := range list {
			if err := each(v); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) actionChecks(ctx context.Context, tx pgx.Tx, sub authz.Subject, server string, tasks []Task) error {
	for _, t := range tasks {
		p := actionPermission(t)
		if err := s.check(ctx, tx, sub, server, p, false); err != nil {
			return err
		}
	}
	return nil
}
func actionPermission(t Task) permissions.Permission {
	switch t.Action {
	case "command":
		return permissions.ServerConsoleCommand
	case "backup":
		return permissions.ServerBackupsCreate
	case servers.ActionDeleteFiles:
		return permissions.ServerFilesDelete
	default:
		var p struct {
			Power string `json:"power"`
		}
		_ = json.Unmarshal(t.Payload, &p)
		perm, _ := servers.PowerPermission(p.Power)
		return perm
	}
}

// parseTask applies obj to old. deleteFiles reports whether the server's node
// can run a delete_files task; without it the action is as unknown as any
// other. It is called for that action only.
func parseTask(obj jsonbody.Object, old Task, create bool, prefix string, deleteFiles func() (bool, error)) (Task, error) {
	var f jsonbody.Fields
	f.Only(prefix, obj, "action", "payload", "sequence", "offset_seconds", "continue_on_failure")
	if v, ok := f.String(prefix, obj, "action", create); ok {
		old.Action = v
	}
	if _, ok := obj["sequence"]; ok || create {
		v, _ := f.Int(prefix, obj, "sequence", 1, maxSequence)
		old.Sequence = int(v)
	}
	if _, ok := obj["offset_seconds"]; ok {
		v, _ := f.Int(prefix, obj, "offset_seconds", 0, 900)
		old.Offset = int(v)
	}
	if v, ok := boolean(&f, prefix, obj, "continue_on_failure"); ok {
		old.Continue = v
	}
	if v, exists := obj["payload"]; exists {
		if _, ok := v.(jsonbody.Object); !ok {
			f.Add(prefix+"/payload", apierrors.ValidationFailed)
		} else {
			old.Payload, _ = json.Marshal(v)
		}
	}
	if err := f.Err(); err != nil {
		return old, err
	}
	p, err := jsonbody.Parse(old.Payload)
	if err != nil {
		return old, invalid(prefix + "/payload")
	}
	action := old.Action
	if action == servers.ActionDeleteFiles {
		ok, err := deleteFiles()
		if err != nil {
			return old, err
		}
		if !ok {
			action = ""
		}
	}
	switch action {
	case "power":
		f.Only(prefix+"/payload", p, "power")
		v, ok := f.String(prefix+"/payload", p, "power", true)
		if _, valid := servers.PowerPermission(v); !ok || !valid {
			f.Add(prefix+"/payload/power", apierrors.ValidationFailed)
		}
	case "command":
		f.Only(prefix+"/payload", p, "command")
		v, ok := f.String(prefix+"/payload", p, "command", true)
		if !ok || !ValidCommand(v) {
			f.Add(prefix+"/payload/command", apierrors.ValidationFailed)
		}
	case "backup":
		f.Only(prefix+"/payload", p, "backup")
		b, ok := f.Object(prefix+"/payload", p, "backup")
		if ok {
			f.Only(prefix+"/payload/backup", b, "ignored")
			if raw, exists := b["ignored"]; exists {
				a, ok := raw.([]any)
				if !ok || len(a) > 1000 {
					f.Add(prefix+"/payload/backup/ignored", apierrors.ValidationFailed)
				} else {
					for i, v := range a {
						pattern, ok := v.(string)
						if !ok || len(pattern) > 512 || !utf8.ValidString(pattern) || strings.ContainsRune(pattern, 0) {
							f.Add(fmt.Sprintf("%s/payload/backup/ignored/%d", prefix, i), apierrors.ValidationFailed)
						}
					}
				}
			}
		}
	case servers.ActionDeleteFiles:
		f.Only(prefix+"/payload", p, "delete_files")
		paths, ok := p["delete_files"].([]any)
		if !ok || len(paths) < 1 || len(paths) > servers.MaxDeletePaths {
			f.Add(prefix+"/payload/delete_files", apierrors.ValidationFailed)
			break
		}
		seen := map[string]bool{}
		for i, v := range paths {
			path, ok := v.(string)
			if !ok || !servers.ValidDeletePath(path) || seen[path] {
				f.Add(fmt.Sprintf("%s/payload/delete_files/%d", prefix, i), apierrors.ValidationFailed)
			}
			seen[path] = true
		}
	default:
		f.Add(prefix+"/action", apierrors.ValidationFailed)
	}
	return old, f.Err()
}

// deleteFilesSupport returns the check of parseTask for the node of server, as
// of tx.
func (s *Service) deleteFilesSupport(ctx context.Context, tx pgx.Tx, server string) func() (bool, error) {
	return func() (bool, error) {
		var node string
		if err := tx.QueryRow(ctx, `SELECT node_id FROM servers.servers WHERE id=$1`, server).Scan(&node); err != nil {
			return false, err
		}
		n, err := s.Servers.Infra.GetNode(ctx, tx, node)
		return err == nil && n.SupportsDeleteFiles(), err
	}
}

// ValidCommand enforces the console byte and control-character limits.
func ValidCommand(v string) bool {
	return len(v) > 0 && len(v) <= 1024 && utf8.ValidString(v) && !strings.ContainsFunc(v, unicode.IsControl)
}

func parseSchedule(obj jsonbody.Object, v Schedule, create bool, deleteFiles func() (bool, error)) (Schedule, error) {
	var f jsonbody.Fields
	f.Only("", obj, "name", "cron", "timezone", "active", "only_when_online", "tasks")
	if name, ok := f.String("", obj, "name", create); ok {
		if !utf8.ValidString(name) || utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 191 || strings.ContainsRune(name, 0) {
			f.Add("/name", apierrors.ValidationFailed)
		}
		v.Name = name
	}
	if val, ok := f.String("", obj, "cron", create); ok {
		v.Cron = val
	}
	if val, ok := f.String("", obj, "timezone", false); ok {
		if len(val) == 0 || len(val) > 64 || val == "Local" {
			f.Add("/timezone", apierrors.ValidationFailed)
		} else if _, err := time.LoadLocation(val); err != nil {
			f.Add("/timezone", apierrors.ValidationFailed)
		}
		v.Timezone = val
	}
	if val, ok := boolean(&f, "", obj, "active"); ok {
		v.Active = val
	}
	if val, ok := boolean(&f, "", obj, "only_when_online"); ok {
		v.OnlyOnline = val
	}
	if raw, exists := obj["tasks"]; exists {
		a, ok := raw.([]any)
		if !ok || len(a) > 10 {
			f.Add("/tasks", apierrors.ValidationFailed)
		} else {
			v.Tasks = []Task{}
			seen := map[int]bool{}
			for i, x := range a {
				p := fmt.Sprintf("/tasks/%d", i)
				o, ok := x.(jsonbody.Object)
				if !ok {
					return v, invalid(p)
				}
				t, err := parseTask(o, Task{ID: ids.New(ids.Task)}, true, p, deleteFiles)
				if err != nil {
					return v, err
				}
				if seen[t.Sequence] {
					return v, invalid(p + "/sequence")
				}
				seen[t.Sequence] = true
				v.Tasks = append(v.Tasks, t)
			}
		}
	}
	return v, f.Err()
}

func next(cronText, zone string, now time.Time) (time.Time, error) {
	if len(zone) == 0 || len(zone) > 64 || zone == "Local" {
		return time.Time{}, invalid("/timezone")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, invalid("/timezone")
	}
	e, err := cron.Parse(cronText)
	if err != nil {
		return time.Time{}, cronInvalid()
	}
	v, ok := e.Next(now, loc)
	if !ok {
		return time.Time{}, cronInvalid()
	}
	return v, nil
}
func cronInvalid() error {
	return &problem.Error{Code: apierrors.CronInvalid, Fields: []problem.FieldError{problem.Field("/cron", apierrors.CronInvalid)}}
}

// maxPayloads bounds the payloads of all tasks of a schedule (S-07): it is in
// memory as a whole for every change and every run. Ten tasks that each fill a
// request body of the native API stay below it.
const maxPayloads = 1 << 20

// storeTasks replaces the tasks of a schedule. One that has more than
// maxPayloads already can still be changed, as long as it does not grow; field
// is named otherwise.
func storeTasks(ctx context.Context, tx pgx.Tx, id string, tasks []Task, field string) error {
	size := func() (n int64, err error) {
		err = tx.QueryRow(ctx, `SELECT coalesce(sum(octet_length(payload::text)),0) FROM schedules.tasks WHERE schedule_id=$1`, id).Scan(&n)
		return n, err
	}
	before, err := size()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM schedules.tasks WHERE schedule_id=$1`, id); err != nil {
		return err
	}
	for _, t := range tasks {
		if _, err := tx.Exec(ctx, `INSERT INTO schedules.tasks(id,schedule_id,sequence,action,payload,offset_seconds,continue_on_failure) VALUES($1,$2,$3,$4,$5,$6,$7)`, t.ID, id, t.Sequence, t.Action, t.Payload, t.Offset, t.Continue); err != nil {
			return domain(err)
		}
	}
	after, err := size()
	if err == nil && after > max(before, maxPayloads) {
		err = invalid(field)
	}
	return err
}

// Save atomically replaces the effective schedule after all action checks.
func (s *Service) Save(ctx context.Context, sub authz.Subject, server, id string, obj jsonbody.Object) (Schedule, error) {
	return s.save(ctx, sub, server, id, obj, false)
}

func (s *Service) checkTaskLimit(ctx context.Context, tx pgx.Tx, count int) error {
	limit := int64(10)
	if s.TaskLimit != nil {
		var err error
		limit, err = s.TaskLimit(ctx, tx)
		if err != nil {
			return err
		}
	}
	if int64(count) > limit {
		return problem.New(apierrors.ScheduleTaskLimitReached, "")
	}
	return nil
}

func (s *Service) save(ctx context.Context, sub authz.Subject, server, id string, obj jsonbody.Object, importing bool) (Schedule, error) {
	create := id == ""
	perm := permissions.ServerSchedulesUpdate
	if create {
		perm = permissions.ServerSchedulesCreate
		id = ids.New(ids.Schedule)
	}
	var out Schedule
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.check(ctx, tx, sub, server, perm, true); err != nil {
			return err
		}
		if importing {
			if err := transferstate.Conflict(ctx, tx, server); err != nil {
				return err
			}
		}
		v := Schedule{ID: id, ServerID: server, Active: true, Timezone: "UTC", Tasks: []Task{}, Version: 1, Created: s.Clock.Now().UTC()}
		if !create {
			var err error
			v, err = get(ctx, tx, server, id, true)
			if err != nil {
				return err
			}
			v.Version++
		}
		before := v
		before.Tasks = slices.Clone(v.Tasks)
		previousCron, previousZone, previousActive := v.Cron, v.Timezone, v.Active
		var err error
		v, err = parseSchedule(obj, v, create, s.deleteFilesSupport(ctx, tx, server))
		if err != nil {
			return err
		}
		recompute := create || v.Cron != previousCron || v.Timezone != previousZone || v.Active != previousActive
		if recompute {
			n, err := next(v.Cron, v.Timezone, s.Clock.Now())
			if err != nil {
				return err
			}
			v.Next = &n
		}
		if err := s.actionChecks(ctx, tx, sub, server, v.Tasks); err != nil {
			return err
		}
		_, replaceTasks := obj["tasks"]
		if create || replaceTasks {
			if err := s.checkTaskLimit(ctx, tx, len(v.Tasks)); err != nil {
				return err
			}
		}
		if create {
			var count int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM schedules.schedules WHERE server_id=$1`, server).Scan(&count); err != nil {
				return err
			}
			if count >= 20 {
				return problem.New(apierrors.ScheduleLimitReached, "")
			}
			limit, err := ratelimit.New(tx, s.Clock, "schedule.create", 2, time.Minute)
			if err != nil {
				return err
			}
			ok, retry, err := limit.Allow(ctx, server)
			if err != nil {
				return err
			}
			if !ok {
				return problem.RateLimited(retry)
			}
		}
		v.Authority = sub.UserID
		v.PausedReason = nil
		v.Updated = s.Clock.Now().UTC()
		_, err = tx.Exec(ctx, `INSERT INTO schedules.schedules(id,server_id,name,cron,timezone,active,only_when_online,authority_user_id,version,next_run_at,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name,cron=EXCLUDED.cron,timezone=EXCLUDED.timezone,active=EXCLUDED.active,only_when_online=EXCLUDED.only_when_online,authority_user_id=EXCLUDED.authority_user_id,version=EXCLUDED.version,next_run_at=EXCLUDED.next_run_at,paused_reason=NULL,dispatch_error_type=CASE WHEN $13 THEN NULL ELSE schedules.schedules.dispatch_error_type END,updated_at=EXCLUDED.updated_at`, v.ID, server, v.Name, v.Cron, v.Timezone, v.Active, v.OnlyOnline, v.Authority, v.Version, v.Next, v.Created, v.Updated, recompute)
		if err != nil {
			return err
		}
		if replaceTasks {
			if err := storeTasks(ctx, tx, id, v.Tasks, "/tasks"); err != nil {
				return err
			}
		}
		slices.SortFunc(v.Tasks, func(a, b Task) int { return a.Sequence - b.Sequence })
		out = v
		// SPEC-0008 D3, D5: create with the name, update with the names of
		// the changed fields (a no-op update records nothing).
		if create {
			return s.record(ctx, tx, sub, server, genactivity.ServerScheduleCreate, map[string]any{"name": v.Name}, scheduleSubject(v.ID))
		}
		slices.SortFunc(before.Tasks, func(a, b Task) int { return a.Sequence - b.Sequence })
		if changed := scheduleChanged(before, v); len(changed) > 0 {
			return s.record(ctx, tx, sub, server, genactivity.ServerScheduleUpdate, map[string]any{"changed": changed}, scheduleSubject(v.ID))
		}
		return nil
	})
	return out, domain(err)
}

// Delete removes a schedule while retaining run history for bounded retention.
func (s *Service) Delete(ctx context.Context, sub authz.Subject, server, id string) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.check(ctx, tx, sub, server, permissions.ServerSchedulesDelete, true); err != nil {
			return err
		}
		v, err := get(ctx, tx, server, id, true)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, runSelect+`WHERE schedule_id=$1 AND state IN ('queued','waiting','running') ORDER BY id FOR UPDATE`, id)
		if err != nil {
			return err
		}
		var active []Run
		for rows.Next() {
			run, err := scanRun(rows)
			if err != nil {
				rows.Close()
				return err
			}
			active = append(active, run)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, run := range active {
			if err := s.finish(ctx, tx, run, "skipped_deleted"); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `DELETE FROM schedules.schedules WHERE id=$1`, id); err != nil {
			return err
		}
		return s.record(ctx, tx, sub, server, genactivity.ServerScheduleDelete, map[string]any{"name": v.Name}, scheduleSubject(id))
	})
}

// ChangeTask creates, patches or deletes a task under the parent/server locks.
func (s *Service) ChangeTask(ctx context.Context, sub authz.Subject, server, id, taskID string, obj jsonbody.Object, remove bool) (Schedule, Task, error) {
	return s.changeTask(ctx, sub, server, id, taskID, obj, remove, false)
}

// AppendTask is ChangeTask for a new task without a sequence: it becomes the
// last one, as of the locked schedule, so two at the same time do not collide.
// When the last place is taken but an earlier one is free, the tasks move up
// (SPEC-0016 C47, TASK-0531).
func (s *Service) AppendTask(ctx context.Context, sub authz.Subject, server, id string, obj jsonbody.Object) (Schedule, Task, error) {
	return s.changeTask(ctx, sub, server, id, "", obj, false, true)
}

// afterLast makes room behind tasks, which are in their order and at most nine,
// and returns the sequence of the next one.
func afterLast(tasks []Task) int {
	last := 0
	if len(tasks) > 0 {
		last = tasks[len(tasks)-1].Sequence
	}
	if last < maxSequence {
		return last + 1
	}
	for i := range tasks {
		tasks[i].Sequence = i + 1
	}
	return len(tasks) + 1
}

func (s *Service) changeTask(ctx context.Context, sub authz.Subject, server, id, taskID string, obj jsonbody.Object, remove, last bool) (Schedule, Task, error) {
	var out Schedule
	var changed Task
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.check(ctx, tx, sub, server, permissions.ServerSchedulesUpdate, true); err != nil {
			return err
		}
		v, err := get(ctx, tx, server, id, true)
		if err != nil {
			return err
		}
		index := slices.IndexFunc(v.Tasks, func(t Task) bool { return t.ID == taskID })
		create := taskID == ""
		if !create && index < 0 {
			return missing()
		}
		if create {
			if err := s.checkTaskLimit(ctx, tx, len(v.Tasks)+1); err != nil {
				return err
			}
			if last {
				obj = maps.Clone(obj)
				obj["sequence"] = json.Number(strconv.Itoa(afterLast(v.Tasks)))
			}
		}
		var previous Task
		if remove {
			previous = v.Tasks[index]
			v.Tasks = slices.Delete(v.Tasks, index, index+1)
		} else {
			old := Task{ID: ids.New(ids.Task)}
			if !create {
				old = v.Tasks[index]
			}
			previous = old
			changed, err = parseTask(obj, old, create, "", s.deleteFilesSupport(ctx, tx, server))
			if err != nil {
				return err
			}
			for i, t := range v.Tasks {
				if i != index && t.Sequence == changed.Sequence {
					return problem.New(apierrors.Conflict, "")
				}
			}
			if create {
				v.Tasks = append(v.Tasks, changed)
			} else {
				v.Tasks[index] = changed
			}
		}
		if err := s.actionChecks(ctx, tx, sub, server, v.Tasks); err != nil {
			return err
		}
		if err := storeTasks(ctx, tx, id, v.Tasks, "/payload"); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE schedules.schedules SET authority_user_id=$2,version=version+1,paused_reason=NULL,updated_at=$3 WHERE id=$1`, id, sub.UserID, s.Clock.Now())
		if err != nil {
			return err
		}
		switch {
		case remove:
			err = s.recordTask(ctx, tx, sub, server, id, genactivity.ServerTaskDelete, previous, nil)
		case create:
			err = s.recordTask(ctx, tx, sub, server, id, genactivity.ServerTaskCreate, changed, nil)
		default:
			if c := taskChanged(previous, changed); len(c) > 0 {
				err = s.recordTask(ctx, tx, sub, server, id, genactivity.ServerTaskUpdate, changed, c)
			}
		}
		if err != nil {
			return err
		}
		out, err = get(ctx, tx, server, id, false)
		return err
	})
	return out, changed, domain(err)
}

// Preview validates unsaved forms and returns five UTC instants, rate limited
// per authenticated user. It never normalizes an IANA zone name.
func (s *Service) Preview(ctx context.Context, sub authz.Subject, expr, zone string) ([]time.Time, error) {
	if !sub.Authenticated() {
		return nil, problem.New(apierrors.Unauthorized, "")
	}
	limiter, err := ratelimit.New(s.Pool, s.Clock, "cron.preview", 30, time.Minute)
	if err != nil {
		return nil, err
	}
	ok, retry, err := limiter.Allow(ctx, sub.UserID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, problem.RateLimited(retry)
	}
	out := make([]time.Time, 0, 5)
	at := s.Clock.Now()
	for range 5 {
		at, err = next(expr, zone, at)
		if err != nil {
			return nil, err
		}
		out = append(out, at)
	}
	return out, nil
}

func boolean(f *jsonbody.Fields, prefix string, obj jsonbody.Object, key string) (bool, bool) {
	raw, present := obj[key]
	if !present {
		return false, false
	}
	v, ok := raw.(bool)
	if !ok {
		f.Add(prefix+"/"+key, apierrors.ValidationFailed)
	}
	return v, ok
}

// CountsTx counts the schedules of each of servers in q in one statement
// (Server.schedule_count of a list page, read by the servers module
// through this bridge; review N2, TASK-0228); a server without schedules
// is absent.
func (s *Service) CountsTx(ctx context.Context, q db.DBTX, servers []string) (map[string]int64, error) {
	out := map[string]int64{}
	if len(servers) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT server_id, count(*) FROM schedules.schedules WHERE server_id = ANY($1::text[]) GROUP BY server_id`, servers)
	if err != nil {
		return nil, fmt.Errorf("schedules: counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("schedules: counts: %w", err)
		}
		out[id] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("schedules: counts: %w", err)
	}
	return out, nil
}
