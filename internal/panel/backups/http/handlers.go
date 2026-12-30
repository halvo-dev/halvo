// Package http implements the backup infrastructure and operation APIs.
package http

import (
	"errors"
	"log/slog"
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Handlers implements infrastructure and client backup operations.
type Handlers struct {
	logger *slog.Logger
	svc    *backups.Service
}

// New constructs the handler group; WithService wires it at composition time.
func New(logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{logger: logger}
}

// WithService binds the service before the handlers are served.
func (h *Handlers) WithService(s *backups.Service) *Handlers { h.svc = s; return h }

func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	problem.Write(w, r, h.logger, err)
	return true
}
func (h *Handlers) admin(w http.ResponseWriter, r *http.Request, p permissions.Permission) bool {
	if h.svc == nil {
		h.fail(w, r, problem.New(apierrors.Internal, "Backup service unavailable."))
		return false
	}
	// SPEC-0010 D4, D27 (TASK-0092): a node-scoped key held on at least one
	// node, a node-independent key unrestricted; the service decides the
	// resource's own node (404 for another node).
	err := nodescope.Held(r.Context(), h.svc.Authz, authz.SubjectFrom(r.Context()), p)
	if errors.Is(err, nodescope.ErrDenied) {
		err = problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	return !h.fail(w, r, err)
}

// ListBackupTargets returns public target views only.
func (h *Handlers) ListBackupTargets(w http.ResponseWriter, r *http.Request) {
	if !h.admin(w, r, permissions.AdminBackupTargetsRead) {
		return
	}
	data, err := h.svc.ListTargets(r.Context(), authz.SubjectFrom(r.Context()))
	if h.fail(w, r, err) {
		return
	}
	jsonbody.Write(w, 200, openapi.BackupTargetList{Data: data})
}

// CreateBackupTarget stores a target and queues its gateway configuration.
func (h *Handlers) CreateBackupTarget(w http.ResponseWriter, r *http.Request) {
	if !h.admin(w, r, permissions.AdminBackupTargetsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	in, err := ParseTarget(obj, nil)
	if h.fail(w, r, err) {
		return
	}
	out, err := h.svc.SaveTarget(r.Context(), authz.SubjectFrom(r.Context()), "", in)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 201, out)
	}
}

// GetBackupTarget reads one target with no secret material.
func (h *Handlers) GetBackupTarget(w http.ResponseWriter, r *http.Request, id openapi.BackupTargetID) {
	if !h.admin(w, r, permissions.AdminBackupTargetsRead) {
		return
	}
	out, err := h.svc.GetTarget(r.Context(), authz.SubjectFrom(r.Context()), id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out.View)
	}
}

// UpdateBackupTarget applies strict partial updates.
func (h *Handlers) UpdateBackupTarget(w http.ResponseWriter, r *http.Request, id openapi.BackupTargetID) {
	if !h.admin(w, r, permissions.AdminBackupTargetsManage) {
		return
	}
	// The update's own read: admin.backup_targets.manage was checked above.
	old, err := h.svc.Target(r.Context(), nil, id)
	if h.fail(w, r, err) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	in, err := ParseTarget(obj, &old)
	if h.fail(w, r, err) {
		return
	}
	out, err := h.svc.SaveTarget(r.Context(), authz.SubjectFrom(r.Context()), id, in)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

// DeleteBackupTarget refuses targets referenced by any repository.
func (h *Handlers) DeleteBackupTarget(w http.ResponseWriter, r *http.Request, id openapi.BackupTargetID) {
	if !h.admin(w, r, permissions.AdminBackupTargetsManage) {
		return
	}
	if !h.fail(w, r, h.svc.DeleteTarget(r.Context(), authz.SubjectFrom(r.Context()), id)) {
		w.WriteHeader(204)
	}
}

// TestBackupTarget performs the probe outside any database transaction.
func (h *Handlers) TestBackupTarget(w http.ResponseWriter, r *http.Request, id openapi.BackupTargetID) {
	if !h.admin(w, r, permissions.AdminBackupTargetsManage) {
		return
	}
	out, err := h.svc.TestTarget(r.Context(), authz.SubjectFrom(r.Context()), id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

// SetNodeBackupTarget binds future repositories, preserving existing ones.
func (h *Handlers) SetNodeBackupTarget(w http.ResponseWriter, r *http.Request, id openapi.NodeID) {
	if !h.admin(w, r, permissions.AdminBackupTargetsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "target_id")
	var target *string
	if x, present := obj["target_id"]; !present {
		f.Add("/target_id", apierrors.ValidationFailed)
	} else if x != nil {
		v, ok := f.String("", obj, "target_id", true)
		if ok {
			target = &v
		}
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	if !h.fail(w, r, h.svc.BindTarget(r.Context(), authz.SubjectFrom(r.Context()), id, target)) {
		jsonbody.Write(w, 200, openapi.NodeBackupTarget{TargetId: target})
	}
}

// RotateBackupRepositoryCredential queues a rotation after exclusive admission.
func (h *Handlers) RotateBackupRepositoryCredential(w http.ResponseWriter, r *http.Request, id openapi.BackupRepositoryID) {
	if !h.admin(w, r, permissions.AdminBackupTargetsManage) {
		return
	}
	if !h.fail(w, r, h.svc.RotateCredential(r.Context(), authz.SubjectFrom(r.Context()), id)) {
		w.WriteHeader(202)
	}
}

// MoveBackupRepository rebinds an orphaned gateway repository of a lost
// node to another node (SPEC-0006 D115). The route class (auth_trust)
// admits only a human root admin in sudo mode.
func (h *Handlers) MoveBackupRepository(w http.ResponseWriter, r *http.Request, id openapi.BackupRepositoryID) {
	if !h.admin(w, r, permissions.AdminBackupsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "node_id")
	node, _ := f.String("", obj, "node_id", true)
	if h.fail(w, r, f.Err()) {
		return
	}
	res, err := h.svc.MoveRepository(r.Context(), authz.SubjectFrom(r.Context()), id, node)
	if h.fail(w, r, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.BackupRepositoryMoveResult{RepositoryId: res.RepositoryID, TargetId: res.TargetID,
		NodeId: res.NodeID, PreviousNodeId: res.PreviousNodeID})
}

// ListAdminBackups includes orphaned repositories and supports filters/cursors.
func (h *Handlers) ListAdminBackups(w http.ResponseWriter, r *http.Request, f openapi.ListAdminBackupsParams) {
	if !h.admin(w, r, permissions.AdminBackupsRead) {
		return
	}
	jsonbody.Page(w, r, h.logger, func(each func(openapi.AdminBackup) error) (*string, error) {
		return h.svc.ListAdminBackups(r.Context(), authz.SubjectFrom(r.Context()), f, each)
	}, func(err error) { h.fail(w, r, err) })
}

// ListSuspiciousBackups lists both snapshot and path evidence.
func (h *Handlers) ListSuspiciousBackups(w http.ResponseWriter, r *http.Request, f openapi.ListSuspiciousBackupsParams) {
	if !h.admin(w, r, permissions.AdminBackupsRead) {
		return
	}
	out, err := h.svc.ListSuspicious(r.Context(), authz.SubjectFrom(r.Context()), f)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

// ReviewSuspiciousBackup records an explicit admin decision by evidence ID.
func (h *Handlers) ReviewSuspiciousBackup(w http.ResponseWriter, r *http.Request, id openapi.SuspiciousID) {
	if !h.admin(w, r, permissions.AdminBackupsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "action")
	action, _ := f.String("", obj, "action", true)
	if h.fail(w, r, f.Err()) {
		return
	}
	if !h.fail(w, r, h.svc.ReviewSuspicious(r.Context(), authz.SubjectFrom(r.Context()), id, openapi.SuspiciousReviewAction(action))) {
		w.WriteHeader(200)
	}
}

// GetRecoveryStatus returns global counts and a rotation-bound repository page.
func (h *Handlers) GetRecoveryStatus(w http.ResponseWriter, r *http.Request, f openapi.GetRecoveryStatusParams) {
	if !h.admin(w, r, permissions.AdminBackupsRead) {
		return
	}
	out, err := h.svc.RecoveryStatus(r.Context(), authz.SubjectFrom(r.Context()), f)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

// ListNodeServerTombstones implements SPEC-0005 D74 with admin.servers.read.
func (h *Handlers) ListNodeServerTombstones(w http.ResponseWriter, r *http.Request, id openapi.NodeID, f openapi.ListNodeServerTombstonesParams) {
	if !h.admin(w, r, permissions.AdminServersRead) {
		return
	}
	out, err := h.svc.NodeTombstones(r.Context(), authz.SubjectFrom(r.Context()), id, f)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}
