package http

import (
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

func (h *Handlers) client(w http.ResponseWriter, r *http.Request, id string, p permissions.Permission) bool {
	if h.svc == nil {
		return !h.fail(w, r, problem.New(apierrors.Internal, "Backup service unavailable."))
	}
	return !h.fail(w, r, h.svc.CheckClient(r.Context(), authz.SubjectFrom(r.Context()), id, p))
}

// ListBackups returns the server's bounded backup history.
func (h *Handlers) ListBackups(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	if !h.client(w, r, server, permissions.ServerBackupsRead) {
		return
	}
	jsonbody.List(w, r, h.logger, func(each func(openapi.Backup) error) error {
		return h.svc.List(r.Context(), authz.SubjectFrom(r.Context()), server, each)
	}, func(err error) { h.fail(w, r, err) })
}

// CreateBackup accepts only public fields; rotation remains an internal API.
func (h *Handlers) CreateBackup(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	if !h.client(w, r, server, permissions.ServerBackupsCreate) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "name", "ignored", "locked")
	in := backups.CreateInput{}
	if _, ok := obj["name"]; ok {
		in.Name, _ = f.String("", obj, "name", true)
		if in.Name == "" {
			f.Add("/name", apierrors.ValidationFailed)
		}
	}
	if x, ok := obj["locked"]; ok {
		if x == true && !h.client(w, r, server, permissions.ServerBackupsDelete) {
			return
		}
		var valid bool
		in.Locked, valid = x.(bool)
		if !valid {
			f.Add("/locked", apierrors.ValidationFailed)
		}
	}
	if x, ok := obj["ignored"]; ok {
		values, valid := x.([]any)
		if !valid || len(values) > 1000 {
			f.Add("/ignored", apierrors.ValidationFailed)
		} else {
			in.Ignored = []string{}
			for _, v := range values {
				p, valid := v.(string)
				if !valid {
					f.Add("/ignored", apierrors.ValidationFailed)
					break
				}
				in.Ignored = append(in.Ignored, p)
			}
		}
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	out, err := h.svc.Create(r.Context(), authz.SubjectFrom(r.Context()), server, in, backups.CreateOptions{})
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 202, out)
	}
}

// GetBackup exposes only public fields and the latest persisted progress.
func (h *Handlers) GetBackup(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.BackupID) {
	if !h.client(w, r, server, permissions.ServerBackupsRead) {
		return
	}
	out, err := h.svc.Get(r.Context(), authz.SubjectFrom(r.Context()), server, id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

func (h *Handlers) update(w http.ResponseWriter, r *http.Request, server, id string, admin bool) {
	if admin {
		if !h.admin(w, r, permissions.AdminBackupsManage) {
			return
		}
	} else if !h.client(w, r, server, permissions.ServerBackupsDelete) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "name", "locked")
	var name *string
	var locked *bool
	if _, ok := obj["name"]; ok {
		v, _ := f.String("", obj, "name", true)
		name = &v
	}
	if x, ok := obj["locked"]; ok {
		v, valid := x.(bool)
		if !valid {
			f.Add("/locked", apierrors.ValidationFailed)
		} else {
			locked = &v
		}
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	out, err := h.svc.Update(r.Context(), authz.SubjectFrom(r.Context()), server, id, name, locked, admin)
	if h.fail(w, r, err) {
		return
	}
	if admin {
		view, err := h.svc.AdminBackup(r.Context(), authz.SubjectFrom(r.Context()), id)
		if !h.fail(w, r, err) {
			jsonbody.Write(w, 200, view)
		}
	} else {
		jsonbody.Write(w, 200, out)
	}
}

// UpdateBackup requires delete permission for every rename/lock mutation.
func (h *Handlers) UpdateBackup(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.BackupID) {
	h.update(w, r, server, id, false)
}

// UpdateAdminBackup also permits explicit orphan unlock.
func (h *Handlers) UpdateAdminBackup(w http.ResponseWriter, r *http.Request, id openapi.BackupID) {
	h.update(w, r, "", id, true)
}

// DeleteBackup refuses active attempts and queues known-ID forget.
func (h *Handlers) DeleteBackup(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.BackupID) {
	if !h.client(w, r, server, permissions.ServerBackupsDelete) {
		return
	}
	if !h.fail(w, r, h.svc.Delete(r.Context(), authz.SubjectFrom(r.Context()), server, id, false)) {
		w.WriteHeader(202)
	}
}

// DeleteAllServerBackups accepts a batch only if all its backups can be deleted.
func (h *Handlers) DeleteAllServerBackups(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	if !h.fail(w, r, h.svc.DeleteAll(r.Context(), authz.SubjectFrom(r.Context()), server)) {
		w.WriteHeader(202)
	}
}

// DeleteAdminBackup applies the same lock and process-end rules to orphans.
func (h *Handlers) DeleteAdminBackup(w http.ResponseWriter, r *http.Request, id openapi.BackupID) {
	if !h.admin(w, r, permissions.AdminBackupsManage) {
		return
	}
	if !h.fail(w, r, h.svc.Delete(r.Context(), authz.SubjectFrom(r.Context()), "", id, true)) {
		w.WriteHeader(202)
	}
}

func (h *Handlers) restore(w http.ResponseWriter, r *http.Request, server, backup string, admin bool) {
	if admin {
		if !h.admin(w, r, permissions.AdminBackupsManage) || !h.admin(w, r, permissions.AdminServersRead) {
			return
		}
	} else if !h.client(w, r, server, permissions.ServerBackupsRestore) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	if admin {
		f.Only("", obj, "mode", "server_id")
		server, _ = f.String("", obj, "server_id", true)
	} else {
		f.Only("", obj, "mode")
	}
	mode, _ := f.String("", obj, "mode", true)
	if h.fail(w, r, f.Err()) {
		return
	}
	out, err := h.svc.Restore(r.Context(), authz.SubjectFrom(r.Context()), server, backup, mode, admin)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 202, out)
	}
}

// RestoreBackup admits a restore of this server's snapshot.
func (h *Handlers) RestoreBackup(w http.ResponseWriter, r *http.Request, server openapi.ServerID, backup openapi.BackupID) {
	h.restore(w, r, server, backup, false)
}

// RestoreAdminBackup additionally permits another server on the same node.
func (h *Handlers) RestoreAdminBackup(w http.ResponseWriter, r *http.Request, backup openapi.BackupID) {
	h.restore(w, r, "", backup, true)
}

// CreateBackupDownload returns a preparing grant without disclosing its token.
func (h *Handlers) CreateBackupDownload(w http.ResponseWriter, r *http.Request, server openapi.ServerID, backup openapi.BackupID) {
	if !h.client(w, r, server, permissions.ServerBackupsDownload) {
		return
	}
	out, err := h.svc.CreateDownload(r.Context(), authz.SubjectFrom(r.Context()), server, backup)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 202, out)
	}
}

// GetBackupDownload returns a token only while a prepared grant is ready.
func (h *Handlers) GetBackupDownload(w http.ResponseWriter, r *http.Request, server openapi.ServerID, backup openapi.BackupID, id openapi.DownloadID) {
	if !h.client(w, r, server, permissions.ServerBackupsDownload) {
		return
	}
	out, err := h.svc.Download(r.Context(), authz.SubjectFrom(r.Context()), server, backup, id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

// CancelBackupDownload ends the caller's own grant.
func (h *Handlers) CancelBackupDownload(w http.ResponseWriter, r *http.Request, server openapi.ServerID, backup openapi.BackupID, id openapi.DownloadID) {
	if !h.client(w, r, server, permissions.ServerBackupsDownload) {
		return
	}
	if !h.fail(w, r, h.svc.CancelDownload(r.Context(), authz.SubjectFrom(r.Context()), server, backup, id)) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// GetBackupDescription returns the bounded description captured at backup time.
func (h *Handlers) GetBackupDescription(w http.ResponseWriter, r *http.Request, id openapi.BackupID) {
	if !h.admin(w, r, permissions.AdminBackupsManage) {
		return
	}
	out, err := h.svc.Description(r.Context(), authz.SubjectFrom(r.Context()), id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

// ForceFailBackup requires durable terminal/fenced/lease-expiry evidence.
func (h *Handlers) ForceFailBackup(w http.ResponseWriter, r *http.Request, id openapi.BackupID) {
	if !h.admin(w, r, permissions.AdminBackupsManage) {
		return
	}
	if h.fail(w, r, h.svc.ForceFail(r.Context(), authz.SubjectFrom(r.Context()), id)) {
		return
	}
	out, err := h.svc.AdminBackup(r.Context(), authz.SubjectFrom(r.Context()), id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, 200, out)
	}
}

// UpdateServerFeatureLimits shares the create transaction's server lock.
func (h *Handlers) UpdateServerFeatureLimits(w http.ResponseWriter, r *http.Request, id openapi.ServerID) {
	if !h.admin(w, r, permissions.AdminServersResources) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "backup_limit", "database_limit")
	limit, ok := f.Int("", obj, "backup_limit", 0, 1000)
	if !ok {
		f.Add("/backup_limit", apierrors.ValidationFailed)
	}
	// SPEC-0007: absent keeps the database limit; null is invalid.
	var database *int
	if _, present := obj["database_limit"]; present {
		if v, ok := f.Int("", obj, "database_limit", 0, 100); ok {
			n := int(v)
			database = &n
		}
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	stored, err := h.svc.UpdateFeatureLimits(r.Context(), authz.SubjectFrom(r.Context()), id, int(limit), database)
	if !h.fail(w, r, err) {
		dl := int64(stored)
		jsonbody.Write(w, 200, openapi.FeatureLimits{BackupLimit: limit, DatabaseLimit: &dl})
	}
}
