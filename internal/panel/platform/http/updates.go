package http

import (
	"context"
	"errors"
	"net/http"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/updates"
)

// Updates are the services of the SPEC-0012 update operations (TASK-0114).
type Updates struct {
	Service *updates.Service
	// Enqueue queues the channel index check job (checkForUpdates).
	Enqueue func(ctx context.Context) error
	// CheckLimit allows one check per minute per instance (429 otherwise).
	CheckLimit func(ctx context.Context) (bool, time.Duration, error)
}

// WithUpdates replaces the five update stubs with the TASK-0114 handlers.
func (h *Handlers) WithUpdates(u Updates) *Handlers {
	h.updates = &u
	return h
}

func (h *Handlers) updatesSvc(w http.ResponseWriter, r *http.Request) *Updates {
	if h.updates == nil || h.updates.Service == nil {
		h.spec0012Unavailable(w, r)
		return nil
	}
	return h.updates
}

// GetUpdates implements GET /api/application/updates (admin.updates.read).
func (h *Handlers) GetUpdates(w http.ResponseWriter, r *http.Request) {
	u := h.updatesSvc(w, r)
	if u == nil {
		return
	}
	out, err := u.Service.Overview(r.Context(), authz.SubjectFrom(r.Context()))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// CheckForUpdates implements POST /api/application/updates/check
// (admin.updates.manage): enqueues the index check and answers 202.
func (h *Handlers) CheckForUpdates(w http.ResponseWriter, r *http.Request) {
	u := h.updatesSvc(w, r)
	if u == nil {
		return
	}
	ctx := r.Context()
	if err := nodescope.Independent(ctx, u.Service.Authz, authz.SubjectFrom(ctx), permissions.AdminUpdatesManage); err != nil {
		if errors.Is(err, nodescope.ErrDenied) {
			err = problem.New(apierrors.Forbidden, "Missing permission admin.updates.manage.")
		}
		problem.Write(w, r, h.logger, err)
		return
	}
	if u.CheckLimit != nil {
		ok, retry, err := u.CheckLimit(ctx)
		if err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
		if !ok {
			problem.Write(w, r, h.logger, problem.RateLimited(retry))
			return
		}
	}
	if u.Enqueue != nil {
		if err := u.Enqueue(ctx); err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

// StartPanelUpdate implements POST /api/application/updates/panel
// (admin.updates.manage, sudo mode).
func (h *Handlers) StartPanelUpdate(w http.ResponseWriter, r *http.Request) {
	u := h.updatesSvc(w, r)
	if u == nil {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "version")
	version, _ := f.String("", obj, "version", true)
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	run, err := u.Service.StartPanel(r.Context(), authz.SubjectFrom(r.Context()), version)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusAccepted, run)
}

// StartNodeUpdates implements POST /api/application/updates/nodes
// (admin.updates.manage, sudo mode).
func (h *Handlers) StartNodeUpdates(w http.ResponseWriter, r *http.Request) {
	u := h.updatesSvc(w, r)
	if u == nil {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "node_ids", "version")
	version, _ := f.String("", obj, "version", true)
	var nodes []string
	switch arr, ok := obj["node_ids"].([]any); {
	case !ok:
		f.Add("/node_ids", apierrors.ValidationFailed)
	default:
		for _, v := range arr {
			s, ok := v.(string)
			if !ok {
				f.Add("/node_ids", apierrors.ValidationFailed)
				break
			}
			nodes = append(nodes, s)
		}
	}
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	runs, err := u.Service.StartNodes(r.Context(), authz.SubjectFrom(r.Context()), nodes, version)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusAccepted, openapi.UpdateRunList{Data: runs})
}

// GetUpdateRun implements GET /api/application/updates/runs/{run_id}
// (admin.updates.read).
func (h *Handlers) GetUpdateRun(w http.ResponseWriter, r *http.Request, runID openapi.UpdateRunID) {
	u := h.updatesSvc(w, r)
	if u == nil {
		return
	}
	run, err := u.Service.Run(r.Context(), authz.SubjectFrom(r.Context()), runID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, run)
}
