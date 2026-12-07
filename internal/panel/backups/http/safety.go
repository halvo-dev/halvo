package http

import (
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
)

// CreateBackupComparison starts a bounded metadata comparison on the own node.
func (h *Handlers) CreateBackupComparison(w http.ResponseWriter, r *http.Request, server openapi.ServerID, backup openapi.BackupID) {
	if !h.client(w, r, server, permissions.ServerBackupsRestore) {
		return
	}
	out, err := h.svc.CreateComparison(r.Context(), authz.SubjectFrom(r.Context()), server, backup)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusAccepted, out)
	}
}

// GetBackupComparison returns the latest result for fifteen minutes.
func (h *Handlers) GetBackupComparison(w http.ResponseWriter, r *http.Request, server openapi.ServerID, backup openapi.BackupID) {
	if !h.client(w, r, server, permissions.ServerBackupsRestore) {
		return
	}
	out, err := h.svc.Comparison(r.Context(), authz.SubjectFrom(r.Context()), server, backup)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

// RestoreBackupWithSafetyBackup checks each permission before dependent input.
func (h *Handlers) RestoreBackupWithSafetyBackup(w http.ResponseWriter, r *http.Request, server openapi.ServerID, backup openapi.BackupID) {
	if !h.client(w, r, server, permissions.ServerBackupsRestore) || !h.client(w, r, server, permissions.ServerBackupsCreate) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "mode", "pre_backup_locked")
	mode, _ := f.String("", obj, "mode", true)
	locked := false
	if value, ok := obj["pre_backup_locked"]; ok {
		if value == true && !h.client(w, r, server, permissions.ServerBackupsDelete) {
			return
		}
		var valid bool
		locked, valid = value.(bool)
		if !valid {
			f.Add("/pre_backup_locked", apierrors.ValidationFailed)
		}
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	out, err := h.svc.RestoreWithSafetyBackup(r.Context(), authz.SubjectFrom(r.Context()), server, backup, mode, locked)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusAccepted, out)
	}
}
