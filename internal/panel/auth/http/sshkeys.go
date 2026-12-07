package http

import (
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The account SSH-key routes and the key-only SFTP switch (SPEC-0009 D9,
// D21, D23, D42, D72; TASK-0151). The access matrix (RequireSession)
// decided the class first: listSshKeys is an account read, the creation
// and the removal are account mutations (sudo, D9), updateAccountSftp is an
// account setting (no sudo); every API key is refused (D38).

// SSHKeyCreate is a parsed SshKeyCreate body.
type SSHKeyCreate struct {
	Name      string
	PublicKey string
}

// ParseSSHKeyCreate reads an SshKeyCreate strictly: exactly name and
// public_key, both strings. The name rules (1–64 characters, no U+0000)
// and the key line are the service's (auth.ValidSSHKeyName,
// auth.ParseSSHKey): a key line that does not parse is 422 ssh_key_invalid
// with a fixed reason, never a field echo of the line.
func ParseSSHKeyCreate(obj jsonbody.Object) (SSHKeyCreate, error) {
	var f jsonbody.Fields
	var in SSHKeyCreate
	f.Only("", obj, "name", "public_key")
	in.Name, _ = f.String("", obj, "name", true)
	in.PublicKey, _ = f.String("", obj, "public_key", true)
	if err := f.Err(); err != nil {
		return SSHKeyCreate{}, err
	}
	if !auth.ValidSSHKeyName(in.Name) {
		return SSHKeyCreate{}, problem.Validation(problem.Field("/name", apierrors.ValidationFailed))
	}
	return in, nil
}

// ParseSftpSettingsUpdate reads an SftpSettingsUpdate strictly: exactly
// password_login, a boolean.
func ParseSftpSettingsUpdate(obj jsonbody.Object) (bool, error) {
	var f jsonbody.Fields
	f.Only("", obj, "password_login")
	raw, ok := obj["password_login"]
	v, isBool := raw.(bool)
	if !ok || !isBool {
		f.Add("/password_login", apierrors.ValidationFailed)
	}
	if err := f.Err(); err != nil {
		return false, err
	}
	return v, nil
}

func sshKeyJSON(k auth.SSHKey) openapi.SshKey {
	return openapi.SshKey{Id: k.ID, Name: k.Name, Type: openapi.SshKeyType(k.Type), Fingerprint: k.Fingerprint, CreatedAt: k.CreatedAt.UTC()}
}

// ListSshKeys implements GET /api/client/account/ssh-keys (D21).
func (h *Handlers) ListSshKeys(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	list, err := h.svc.ListSSHKeys(r.Context(), sess)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.SshKeyList{Data: make([]openapi.SshKey, 0, len(list))}
	for _, k := range list {
		out.Data = append(out.Data, sshKeyJSON(k))
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, out)
}

// CreateSshKey implements POST /api/client/account/ssh-keys (sudo, D9,
// D21).
func (h *Handlers) CreateSshKey(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseSSHKeyCreate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	k, err := h.svc.CreateSSHKey(r.Context(), sess, in.Name, in.PublicKey, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusCreated, sshKeyJSON(k))
}

// DeleteSshKey implements DELETE /api/client/account/ssh-keys/{ssh_key_id}
// (sudo, D9, D42, D72): every SFTP session and credential of the user is
// revoked; the acting session continues on its rotated cookie.
func (h *Handlers) DeleteSshKey(w http.ResponseWriter, r *http.Request, keyID openapi.SshKeyID) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if !ids.Valid(ids.SSHKey, keyID) {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/ssh_key_id", apierrors.ValidationFailed)))
		return
	}
	res, err := h.svc.DeleteSSHKey(r.Context(), sess, keyID, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if res != nil {
		setSessionCookie(w, res.Token, res.Session, h.svc.Now())
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// UpdateAccountSftp implements PATCH /api/client/account/sftp (D23): an
// authenticated session, no sudo.
func (h *Handlers) UpdateAccountSftp(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	v, err := ParseSftpSettingsUpdate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	got, err := h.svc.UpdateSftp(r.Context(), sess, v, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.SftpSettings{PasswordLogin: got})
}
