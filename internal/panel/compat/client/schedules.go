package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/schedules"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/cron"
)

// The actions of a task. The payload of one is a text for the clients: the
// power action, the command, or a path or pattern per line.
const (
	taskPower   = "power"
	taskCommand = "command"
	taskBackup  = "backup"
)

// ListSchedules is C41, GET /api/client/servers/{server}/schedules. It has no
// pages, so it is written as it is read: the native limits allow a list that
// no answer could hold.
func (h *Handler) ListSchedules(ctx context.Context, call *core.Call) (core.Reply, error) {
	running, err := h.running(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{List: &core.List{Each: func(write func(any) error) error {
		return h.Schedules.List(ctx, call.Subject, call.Server.ID, func(s schedules.Schedule) error {
			item, err := h.scheduleItem(ctx, s, running)
			if err != nil {
				return err
			}
			return write(item)
		})
	}}}, nil
}

// CreateSchedule is C42, POST /api/client/servers/{server}/schedules.
func (h *Handler) CreateSchedule(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := scheduleInput(call)
	if err != nil {
		return core.Reply{}, err
	}
	created, err := h.Schedules.Save(ctx, call.Subject, call.Server.ID, "", in)
	return h.schedule(ctx, call, created, err)
}

// GetSchedule is C43, GET /api/client/servers/{server}/schedules/{schedule}.
func (h *Handler) GetSchedule(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, identity.Schedule, call.Params["schedule"])
	if err != nil {
		return core.Reply{}, err
	}
	s, err := h.Schedules.Get(ctx, call.Subject, call.Server.ID, id)
	return h.schedule(ctx, call, s, err)
}

// UpdateSchedule is C44, POST /api/client/servers/{server}/schedules/{schedule}.
// The time zone, which the clients do not know, stays.
func (h *Handler) UpdateSchedule(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := scheduleInput(call)
	if err != nil {
		return core.Reply{}, err
	}
	id, err := h.nativeID(ctx, identity.Schedule, call.Params["schedule"])
	if err != nil {
		return core.Reply{}, err
	}
	changed, err := h.Schedules.Save(ctx, call.Subject, call.Server.ID, id, in)
	return h.schedule(ctx, call, changed, err)
}

// ExecuteSchedule is C45, POST /api/client/servers/{server}/schedules/{schedule}/execute.
func (h *Handler) ExecuteSchedule(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, identity.Schedule, call.Params["schedule"])
	if err != nil {
		return core.Reply{}, err
	}
	_, err = h.Schedules.Execute(ctx, call.Subject, call.Server.ID, id)
	return core.Reply{Body: compat.EmptyArray{}}, err
}

// DeleteSchedule is C46, DELETE /api/client/servers/{server}/schedules/{schedule}.
func (h *Handler) DeleteSchedule(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, identity.Schedule, call.Params["schedule"])
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{}, h.Schedules.Delete(ctx, call.Subject, call.Server.ID, id)
}

// CreateScheduleTask is C47, POST /api/client/servers/{server}/schedules/{schedule}/tasks.
// Without a sequence_id the task becomes the last one.
func (h *Handler) CreateScheduleTask(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := taskInput(call)
	if err != nil {
		return core.Reply{}, err
	}
	id, err := h.nativeID(ctx, identity.Schedule, call.Params["schedule"])
	if err != nil {
		return core.Reply{}, err
	}
	var s schedules.Schedule
	var created schedules.Task
	if _, ok := in["sequence"]; ok {
		s, created, err = h.Schedules.ChangeTask(ctx, call.Subject, call.Server.ID, id, "", in, false)
	} else {
		s, created, err = h.Schedules.AppendTask(ctx, call.Subject, call.Server.ID, id, in)
	}
	if problem.CodeOf(err) == apierrors.ScheduleTaskLimitReached {
		limit, limitErr := h.Schedules.TaskLimit(ctx, h.Schedules.Pool)
		if limitErr != nil {
			return core.Reply{}, limitErr
		}
		err = core.Fail(err, "", compat.ErrorValues{Limit: strconv.FormatInt(limit, 10)})
	}
	return h.task(ctx, s, created, err)
}

// UpdateScheduleTask is C48, POST /api/client/servers/{server}/schedules/{schedule}/tasks/{task}.
func (h *Handler) UpdateScheduleTask(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := taskInput(call)
	if err != nil {
		return core.Reply{}, err
	}
	schedule, task, err := h.taskOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	s, changed, err := h.Schedules.ChangeTask(ctx, call.Subject, call.Server.ID, schedule, task, in, false)
	return h.task(ctx, s, changed, err)
}

// DeleteScheduleTask is C49, DELETE /api/client/servers/{server}/schedules/{schedule}/tasks/{task}.
func (h *Handler) DeleteScheduleTask(ctx context.Context, call *core.Call) (core.Reply, error) {
	schedule, task, err := h.taskOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	_, _, err = h.Schedules.ChangeTask(ctx, call.Subject, call.Server.ID, schedule, task, nil, true)
	return core.Reply{}, err
}

// taskOf are the native IDs of the schedule and the task that the path names.
// The native service decides whether they belong together.
func (h *Handler) taskOf(ctx context.Context, call *core.Call) (schedule, task string, err error) {
	if schedule, err = h.nativeID(ctx, identity.Schedule, call.Params["schedule"]); err != nil {
		return "", "", err
	}
	task, err = h.nativeID(ctx, identity.Task, call.Params["task"])
	return schedule, task, err
}

// scheduleInput is the request of a client as the native service takes it.
func scheduleInput(call *core.Call) (jsonbody.Object, error) {
	var expression string
	in, err := core.Decode(call, func(in compat.ScheduleRequest) (refused []core.Invalid) {
		names := []string{"minute", "hour", "day_of_month", "month", "day_of_week"}
		fields := []compat.Optional[string]{in.Minute, in.Hour, in.DayOfMonth, in.Month, in.DayOfWeek}
		var values []string
		for i, f := range fields {
			// One field is one field: a space would move the others. An empty one
			// has its error from core.Decode.
			if strings.ContainsFunc(f.Value, unicode.IsSpace) {
				refused = append(refused, invalid(names[i])...)
			}
			if values = append(values, f.Value); !f.Set {
				return refused // the missing field is refused already
			}
		}
		expression = strings.Join(values, " ")
		var wrong *cron.ParseError
		if _, err := cron.Parse(expression); len(refused) == 0 && errors.As(err, &wrong) {
			refused = invalid(names[wrong.Field])
		}
		return refused
	})
	if err != nil {
		return nil, err
	}
	out := jsonbody.Object{"name": in.Name.Value, "cron": expression}
	if active, ok := in.IsActive.Get(); ok {
		out["active"] = active
	}
	if online, ok := in.OnlyWhenOnline.Get(); ok {
		out["only_when_online"] = online
	}
	return out, nil
}

// taskInput is the request of a client as the native service takes it.
func taskInput(call *core.Call) (jsonbody.Object, error) {
	in, err := core.Decode(call, func(in compat.ScheduleTaskRequest) []core.Invalid {
		if in.Action.Value == servers.ActionDeleteFiles && call.Dialect != compat.Pelican {
			return []core.Invalid{{Field: "action", Rule: "in", Detail: "The selected action is invalid."}}
		}
		if payload, ok := in.Payload.Get(); in.Action.Value != taskBackup && (!ok || payload == "") {
			return []core.Invalid{{Field: "payload", Rule: "required", Detail: "The payload field is required."}}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := jsonbody.Object{"action": in.Action.Value, "offset_seconds": number(in.TimeOffset.Value)}
	switch text := in.Payload.Value; in.Action.Value {
	case taskBackup:
		out["payload"] = jsonbody.Object{taskBackup: jsonbody.Object{"ignored": lines(text)}}
	case servers.ActionDeleteFiles:
		out["payload"] = jsonbody.Object{servers.ActionDeleteFiles: lines(text)}
	default:
		out["payload"] = jsonbody.Object{in.Action.Value: text}
	}
	if sequence, ok := in.SequenceID.Get(); ok {
		out["sequence"] = number(sequence)
	}
	if on, ok := in.ContinueOnFailure.Get(); ok {
		out["continue_on_failure"] = on
	}
	return out, nil
}

func number(n int64) json.Number { return json.Number(strconv.FormatInt(n, 10)) }

// lines are the lines of a text that have something in them.
func lines(text string) []any {
	out := []any{}
	for line := range strings.Lines(text) {
		if line = strings.TrimRight(line, "\r\n"); strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// scheduleFields are the fields of a request by those of the native service. An
// expression whose fields are all fine names a day that never comes.
var scheduleFields = map[string]string{
	"active": "is_active", "cron": "day_of_month", "offset_seconds": "time_offset", "sequence": "sequence_id",
}

// scheduleRefused gives a validation error of the native service the fields of
// the request. A payload is one field for the clients.
func scheduleRefused(err error) error {
	var p *problem.Error
	if !errors.As(err, &p) {
		return err
	}
	names := map[string]string{}
	for _, f := range p.Fields {
		first, _, _ := strings.Cut(strings.TrimPrefix(f.Pointer, "/"), "/")
		if name, ok := scheduleFields[first]; ok {
			first = name
		}
		names[f.Pointer] = first
	}
	return core.RefuseField(err, names)
}

// schedule is the answer with one schedule, or err.
func (h *Handler) schedule(ctx context.Context, call *core.Call, s schedules.Schedule, err error) (core.Reply, error) {
	if err != nil {
		return core.Reply{}, scheduleRefused(err)
	}
	for _, t := range s.Tasks {
		if err := call.Count(len(t.Payload)); err != nil {
			return core.Reply{}, err
		}
	}
	running, err := h.running(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	item, err := h.scheduleItem(ctx, s, running)
	return core.Reply{Body: item}, err
}

// running are the schedules of the server that run now. A key that may only
// change schedules does not learn what runs.
func (h *Handler) running(ctx context.Context, call *core.Call) ([]string, error) {
	err := call.Require(ctx, permissions.ServerSchedulesRead)
	switch {
	case err == nil:
		return h.Schedules.Processing(ctx, call.Subject, call.Server.ID)
	case problem.CodeOf(err) == apierrors.Forbidden:
		return nil, nil
	}
	return nil, err
}

func (h *Handler) scheduleItem(ctx context.Context, s schedules.Schedule, running []string) (compat.ScheduleItem, error) {
	var out compat.ScheduleItem
	numbers, err := h.Identity.Assign(ctx, identity.Schedule, s.ID)
	if err != nil {
		return out, err
	}
	var taskIDs []string
	for _, t := range s.Tasks {
		taskIDs = append(taskIDs, t.ID)
	}
	taskNumbers, err := h.Identity.Assign(ctx, identity.Task, taskIDs...)
	if err != nil {
		return out, err
	}
	fields := cron.Fields(s.Cron)
	if len(fields) != 5 {
		return out, fmt.Errorf("compat: cron of schedule %s has %d fields", s.ID, len(fields))
	}
	tasks := compat.ScheduleTaskList{Data: []compat.ScheduleTaskItem{}}
	for _, t := range s.Tasks {
		item, err := taskItem(s, t, taskNumbers[t.ID])
		if err != nil {
			return out, err
		}
		tasks.Data = append(tasks.Data, item)
	}
	out.Attributes = compat.Schedule{
		ID: numbers[s.ID].Number, Name: s.Name,
		Cron:     compat.ScheduleCron{Minute: fields[0], Hour: fields[1], DayOfMonth: fields[2], Month: fields[3], DayOfWeek: fields[4]},
		IsActive: s.Active, IsProcessing: slices.Contains(running, s.ID), OnlyWhenOnline: s.OnlyOnline,
		LastRunAt: s.Last, NextRunAt: s.Next, CreatedAt: s.Created, UpdatedAt: s.Updated,
		Relationships: compat.ScheduleRelationships{Tasks: tasks},
	}
	return out, nil
}

// task is the answer with one task of s, or err.
func (h *Handler) task(ctx context.Context, s schedules.Schedule, t schedules.Task, err error) (core.Reply, error) {
	if err != nil {
		return core.Reply{}, scheduleRefused(err)
	}
	numbers, err := h.Identity.Assign(ctx, identity.Task, t.ID)
	if err != nil {
		return core.Reply{}, err
	}
	item, err := taskItem(s, t, numbers[t.ID])
	return core.Reply{Body: item}, err
}

// taskItem is a task as the clients show it. Natively it has no times of its
// own: they are those of its schedule.
func taskItem(s schedules.Schedule, t schedules.Task, id identity.ID) (compat.ScheduleTaskItem, error) {
	var payload struct {
		Power, Command string
		Backup         struct{ Ignored []string }
		DeleteFiles    []string `json:"delete_files"`
	}
	if err := json.Unmarshal(t.Payload, &payload); err != nil {
		return compat.ScheduleTaskItem{}, fmt.Errorf("compat: payload of task %s: %w", t.ID, err)
	}
	text := map[string]string{
		taskPower: payload.Power, taskCommand: payload.Command, taskBackup: strings.Join(payload.Backup.Ignored, "\n"),
		servers.ActionDeleteFiles: strings.Join(payload.DeleteFiles, "\n"),
	}[t.Action]
	return compat.ScheduleTaskItem{Attributes: compat.ScheduleTask{
		ID: id.Number, SequenceID: int64(t.Sequence), Action: t.Action, Payload: text, TimeOffset: int64(t.Offset),
		ContinueOnFailure: t.Continue, CreatedAt: s.Created, UpdatedAt: s.Updated,
	}}, nil
}
