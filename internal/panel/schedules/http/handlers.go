// Package http implements the schedules REST contract.
package http

import (
	"log/slog"
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/schedules"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Handlers adapts validated HTTP requests to the schedule service.
type Handlers struct {
	logger *slog.Logger
	svc    *schedules.Service
}

// New returns the handler group. WithService binds its domain implementation.
func New(logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{logger: logger}
}

// WithService binds the service at startup.
func (h *Handlers) WithService(s *schedules.Service) *Handlers { h.svc = s; return h }
func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	problem.Write(w, r, h.logger, err)
	return true
}
func (h *Handlers) check(w http.ResponseWriter, r *http.Request, server string, p permissions.Permission) bool {
	return !h.fail(w, r, h.svc.CheckClient(r.Context(), authz.SubjectFrom(r.Context()), server, p))
}
func (h *Handlers) body(w http.ResponseWriter, r *http.Request) (jsonbody.Object, bool) {
	v, err := jsonbody.Read(r)
	return v, !h.fail(w, r, err)
}
func validID(w http.ResponseWriter, r *http.Request, h *Handlers, p ids.Prefix, id string) bool {
	if ids.Valid(p, id) {
		return true
	}
	h.fail(w, r, problem.New(apierrors.NotFound, ""))
	return false
}

// ListSchedules lists the schedules of a visible server.
func (h *Handlers) ListSchedules(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	jsonbody.List(w, r, h.logger, func(each func(schedules.Schedule) error) error {
		return h.svc.List(r.Context(), authz.SubjectFrom(r.Context()), server, each)
	}, func(err error) { h.fail(w, r, err) })
}

// CreateSchedule creates the complete validated task set atomically.
func (h *Handlers) CreateSchedule(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	if !h.check(w, r, server, permissions.ServerSchedulesCreate) {
		return
	}
	obj, ok := h.body(w, r)
	if !ok {
		return
	}
	out, err := h.svc.Save(r.Context(), authz.SubjectFrom(r.Context()), server, "", obj)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 201, out)
	}
}

// GetSchedule retrieves a scoped schedule.
func (h *Handlers) GetSchedule(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.ScheduleID) {
	if !h.check(w, r, server, permissions.ServerSchedulesRead) || !validID(w, r, h, ids.Schedule, id) {
		return
	}
	out, err := h.svc.Get(r.Context(), authz.SubjectFrom(r.Context()), server, id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

// ExportSchedule returns the versioned schedule document.
func (h *Handlers) ExportSchedule(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.ScheduleID) {
	if !h.check(w, r, server, permissions.ServerSchedulesRead) || !validID(w, r, h, ids.Schedule, id) {
		return
	}
	out, err := h.svc.Export(r.Context(), authz.SubjectFrom(r.Context()), server, id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

// ImportSchedule creates a schedule and all of its tasks from a document.
func (h *Handlers) ImportSchedule(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	if !h.check(w, r, server, permissions.ServerSchedulesCreate) {
		return
	}
	obj, ok := h.body(w, r)
	if !ok {
		return
	}
	out, err := h.svc.Import(r.Context(), authz.SubjectFrom(r.Context()), server, obj)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 201, out)
	}
}

// UpdateSchedule merges a partial update and checks every resulting task.
func (h *Handlers) UpdateSchedule(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.ScheduleID) {
	if !h.check(w, r, server, permissions.ServerSchedulesUpdate) || !validID(w, r, h, ids.Schedule, id) {
		return
	}
	obj, ok := h.body(w, r)
	if !ok {
		return
	}
	out, err := h.svc.Save(r.Context(), authz.SubjectFrom(r.Context()), server, id, obj)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

// DeleteSchedule removes a schedule.
func (h *Handlers) DeleteSchedule(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.ScheduleID) {
	if !h.check(w, r, server, permissions.ServerSchedulesDelete) || !validID(w, r, h, ids.Schedule, id) {
		return
	}
	if !h.fail(w, r, h.svc.Delete(r.Context(), authz.SubjectFrom(r.Context()), server, id)) {
		w.WriteHeader(204)
	}
}
func (h *Handlers) task(w http.ResponseWriter, r *http.Request, server, id, task string, remove bool) {
	if !h.check(w, r, server, permissions.ServerSchedulesUpdate) || !validID(w, r, h, ids.Schedule, id) {
		return
	}
	if task != "" && !validID(w, r, h, ids.Task, task) {
		return
	}
	var obj jsonbody.Object
	if !remove {
		var ok bool
		obj, ok = h.body(w, r)
		if !ok {
			return
		}
	}
	_, out, err := h.svc.ChangeTask(r.Context(), authz.SubjectFrom(r.Context()), server, id, task, obj, remove)
	if h.fail(w, r, err) {
		return
	}
	if remove {
		w.WriteHeader(204)
		return
	}
	status := 200
	if task == "" {
		status = 201
	}
	jsonbody.Write(w, status, out)
}

// CreateScheduleTask appends a task under the parent quota lock.
func (h *Handlers) CreateScheduleTask(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.ScheduleID) {
	h.task(w, r, server, id, "", false)
}

// UpdateScheduleTask validates the merged task and all sibling permissions.
func (h *Handlers) UpdateScheduleTask(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.ScheduleID, task openapi.TaskID) {
	h.task(w, r, server, id, task, false)
}

// DeleteScheduleTask removes a task and takes authority for the resulting set.
func (h *Handlers) DeleteScheduleTask(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.ScheduleID, task openapi.TaskID) {
	h.task(w, r, server, id, task, true)
}

// ExecuteSchedule reserves a manual run without changing its next due slot.
func (h *Handlers) ExecuteSchedule(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.ScheduleID) {
	if !h.check(w, r, server, permissions.ServerSchedulesUpdate) || !validID(w, r, h, ids.Schedule, id) {
		return
	}
	out, err := h.svc.Execute(r.Context(), authz.SubjectFrom(r.Context()), server, id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 202, out)
	}
}

// ListScheduleRuns returns the latest fifty executions.
func (h *Handlers) ListScheduleRuns(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.ScheduleID) {
	if !h.check(w, r, server, permissions.ServerSchedulesRead) || !validID(w, r, h, ids.Schedule, id) {
		return
	}
	out, err := h.svc.Runs(r.Context(), authz.SubjectFrom(r.Context()), server, id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, map[string]any{"data": out})
	}
}

// PreviewCron previews the next five UTC instants for an unsaved form.
func (h *Handlers) PreviewCron(w http.ResponseWriter, r *http.Request) {
	sub := authz.SubjectFrom(r.Context())
	if !sub.Authenticated() {
		h.fail(w, r, problem.New(apierrors.Unauthorized, ""))
		return
	}
	obj, ok := h.body(w, r)
	if !ok {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "cron", "timezone")
	expr, _ := f.String("", obj, "cron", true)
	zone, ok := f.String("", obj, "timezone", false)
	if !ok {
		zone = "UTC"
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	out, err := h.svc.Preview(r.Context(), sub, expr, zone)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, map[string]any{"timezone": zone, "next": out})
	}
}
