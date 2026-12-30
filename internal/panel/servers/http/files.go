package http

import (
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// ParseFilesToken reads a FilesTokenRequest strictly (exactly access, read
// or write).
func ParseFilesToken(obj jsonbody.Object) (string, error) {
	var f jsonbody.Fields
	f.Only("", obj, "access")
	access, ok := f.String("", obj, "access", true)
	if ok && access != servers.AccessRead && access != servers.AccessWrite {
		f.Add("/access", apierrors.ValidationFailed)
	}
	return access, f.Err()
}

// CreateFilesToken implements POST /api/client/servers/{server_id}/files-token
// (SPEC-0003 § Behavior 2). The service checks server.details.read (404),
// server.files.read and the write rule of D18 (403).
func (h *Handlers) CreateFilesToken(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.clientFirst(w, r, serverID, permissions.ServerFilesRead) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	access, err := ParseFilesToken(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	tok, err := h.svc.IssueFilesToken(r.Context(), authz.SubjectFrom(r.Context()), serverID, access)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	perms := make([]openapi.FilePermission, 0, len(tok.Perms))
	for _, p := range tok.Perms {
		perms = append(perms, openapi.FilePermission(p))
	}
	var limit *int
	if tok.UploadLimitMiB > 0 {
		limit = new(int(tok.UploadLimitMiB))
	}
	// The only place the files token leaves secret.Secret: this response.
	out := openapi.FilesToken{
		UploadLimitMib: limit,
		Token:          tok.Token.Reveal(), ExpiresAt: tok.ExpiresAt.UTC(), Access: openapi.FilesAccess(tok.Access),
		Perms: perms, BaseUrl: tok.BaseURL,
	}
	if tok.EditorMaxBytes > 0 {
		n := int(tok.EditorMaxBytes)
		out.EditorMaxBytes = &n
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// GetSftpDetails implements GET /api/client/servers/{server_id}/sftp
// (server.files.sftp, D37).
func (h *Handlers) GetSftpDetails(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	d, err := h.svc.SftpDetails(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.SftpDetails{Enabled: d.Enabled, Host: d.Host, Username: d.Username, HostKeyFingerprint: d.HostKeyFingerprint}
	if d.Port != nil {
		p := int(*d.Port)
		out.Port = &p
	}
	jsonbody.Write(w, http.StatusOK, out)
}
