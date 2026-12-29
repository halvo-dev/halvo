package http

import (
	"context"
	"errors"
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// ExportSources are the sections of an account export that other modules
// own. All are required: without them the export fails closed (500)
// instead of returning an incomplete copy.
type ExportSources struct {
	// Servers returns at most limit of the user's owned servers and
	// subuser memberships, newest first, and whether more exist. A nil
	// dbtx uses the pool.
	Servers func(ctx context.Context, dbtx db.DBTX, userID string, limit int) ([]openapi.AccountExportServer, bool, error)
	// Activity returns at most limit of sub's account activity in the
	// listAccountActivity projection, newest first, and whether more exist.
	Activity func(ctx context.Context, sub authz.Subject, limit int) ([]openapi.ActivityEvent, bool, error)
	// Avatar returns the picture the user uploaded, nil without one.
	Avatar func(ctx context.Context, userID string) (*openapi.AccountExportAvatar, error)
}

func (s ExportSources) wired() bool {
	return s.Servers != nil && s.Activity != nil && s.Avatar != nil
}

// WithExportSources wires the module sections of the account export.
func (h *Handlers) WithExportSources(src ExportSources) *Handlers {
	h.export = src
	return h
}

// errExportUnwired: the export sections of other modules are not wired.
var errExportUnwired = errors.New("authhttp: account export sources not wired")

// ExportAccount implements GET /api/client/account/export.
func (h *Handlers) ExportAccount(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	out, err := h.exportOwnAccount(r, sess)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeAccountExport(w, out)
}

func (h *Handlers) exportOwnAccount(r *http.Request, sess auth.Session) (openapi.AccountExport, error) {
	ctx := r.Context()
	if !h.export.wired() {
		return openapi.AccountExport{}, errExportUnwired
	}
	if err := h.svc.AllowAccountExport(ctx, sess); err != nil {
		return openapi.AccountExport{}, err
	}
	servers, more, err := h.export.Servers(ctx, nil, sess.User.ID, auth.ExportMaxServers)
	if err != nil {
		return openapi.AccountExport{}, err
	}
	out, err := h.buildAccountExport(ctx, authz.SubjectFrom(ctx), sess.ID, servers, more)
	if err != nil {
		return out, err
	}
	// A session revoked during assembly receives no export.
	return out, h.svc.RecordAccountExport(ctx, sess, client(r))
}

// ExportAdminUser implements GET /api/application/users/{user_id}/export.
func (h *Handlers) ExportAdminUser(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	out, err := h.exportAdminUser(r, userID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeAccountExport(w, out)
}

func (h *Handlers) exportAdminUser(r *http.Request, userID string) (openapi.AccountExport, error) {
	ctx := r.Context()
	sess, ok := SessionFrom(ctx)
	if !ok {
		return openapi.AccountExport{}, auth.ErrUnauthorized
	}
	// The account_mutation route requires a session in sudo. Check the
	// permission before charging the actor, and charge before lookup.
	if err := h.adminCheck(r, permissions.AdminUsersExport); err != nil {
		return openapi.AccountExport{}, err
	}
	if err := h.svc.AllowAccountExport(ctx, sess); err != nil {
		return openapi.AccountExport{}, err
	}
	actor := auth.HumanAdmin(sess, client(r))
	admin := h.svc.Admin()
	var servers []openapi.AccountExportServer
	var more bool
	target, err := admin.PrepareAccountExport(ctx, actor, userID, func(dbtx db.DBTX) error {
		if !h.export.wired() {
			return errExportUnwired
		}
		var err error
		servers, more, err = h.export.Servers(ctx, dbtx, userID, auth.ExportMaxServers)
		return err
	})
	if err != nil {
		return openapi.AccountExport{}, err
	}
	var currentSessionID int64
	if target.UserID == sess.User.ID {
		currentSessionID = sess.ID
	}
	sub := authz.Subject{UserID: target.UserID, RootAdmin: target.RootAdmin}
	out, err := h.buildAccountExport(ctx, sub, currentSessionID, servers, more)
	if errors.Is(err, auth.ErrUnauthorized) {
		// The target was removed during assembly.
		return out, auth.ErrNoSuchUser
	}
	if err != nil {
		return out, err
	}
	showIPs, err := admin.RecordAccountExport(ctx, actor, target)
	if err != nil {
		return out, err
	}
	if !showIPs {
		redactExportIPs(&out)
	}
	return out, nil
}

func writeAccountExport(w http.ResponseWriter, out openapi.AccountExport) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="halvo-account-export-`+out.ExportedAt.Format("2006-01-02")+`.json"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	jsonbody.Write(w, http.StatusOK, out)
}

func (h *Handlers) buildAccountExport(ctx context.Context, sub authz.Subject, currentSessionID int64, servers []openapi.AccountExportServer, serversTruncated bool) (openapi.AccountExport, error) {
	out := openapi.AccountExport{Format: openapi.AccountExportFormatV1, ExportedAt: h.svc.Now().UTC(), Truncated: []openapi.AccountExportTruncated{}}
	d, err := h.svc.ReadAccountExport(ctx, sub.UserID, currentSessionID)
	if err != nil {
		return out, err
	}
	if out.Account, err = h.accountOut(ctx, d.Account); err != nil {
		return out, err
	}
	if out.Avatar, err = h.export.Avatar(ctx, sub.UserID); err != nil {
		return out, err
	}
	st := d.Mfa
	out.Mfa = openapi.MfaStatus{
		Factors: factorKinds(st.Factors), Passkeys: st.Passkeys, RecoveryCodesRemaining: st.RecoveryCodesRemaining,
		Required: st.Required, EmailVerified: st.EmailVerified,
	}

	out.Passkeys = make([]openapi.Passkey, 0, len(d.Passkeys))
	for _, p := range d.Passkeys {
		out.Passkeys = append(out.Passkeys, passkeyJSON(p))
	}

	out.Identities = make([]openapi.Identity, 0, len(d.Identities))
	for _, i := range d.Identities {
		out.Identities = append(out.Identities, openapi.Identity{
			Id: i.ID, IdpId: i.IdpID, IdpName: i.IdpName, Kind: openapi.IdentityProviderKind(i.Kind),
			ExternalName: i.ExternalName, CreatedAt: i.CreatedAt.UTC(),
		})
	}

	if d.SessionsTruncated {
		out.Truncated = append(out.Truncated, openapi.AccountExportTruncatedSessions)
	}
	out.Sessions = make([]openapi.AccountExportSession, 0, len(d.Sessions))
	for _, s := range d.Sessions {
		out.Sessions = append(out.Sessions, openapi.AccountExportSession{
			Id: s.PublicID, State: openapi.SessionState(s.State), AuthMethod: openapi.LoginMethod(s.Method),
			Remember: s.Remember, CreatedAt: s.CreatedAt.UTC(), LastSeenAt: s.LastSeenAt.UTC(),
			Ip: nonEmpty(s.IP), UserAgent: nonEmpty(s.UserAgent), DeviceLabel: s.DeviceLabel, Current: s.Current,
		})
	}

	out.ApiKeys = make([]openapi.ApiKey, 0, len(d.Keys))
	for _, k := range d.Keys {
		out.ApiKeys = append(out.ApiKeys, apiKeyJSON(k))
	}

	out.SshKeys = make([]openapi.SshKey, 0, len(d.SSHKeys))
	for _, k := range d.SSHKeys {
		out.SshKeys = append(out.SshKeys, sshKeyJSON(k))
	}

	if serversTruncated {
		out.Truncated = append(out.Truncated, openapi.AccountExportTruncatedServers)
	}
	out.Servers = servers

	events, more, err := h.export.Activity(ctx, sub, auth.ExportMaxActivity)
	if err != nil {
		return out, err
	}
	if more {
		out.Truncated = append(out.Truncated, openapi.AccountExportTruncatedActivity)
	}
	out.Activity = append([]openapi.ActivityEvent{}, events...)
	return out, nil
}

func redactExportIPs(out *openapi.AccountExport) {
	out.IpRedacted = new(openapi.AccountExportIpRedacted(true))
	for i := range out.Sessions {
		out.Sessions[i].Ip = nil
	}
	for i := range out.Activity {
		out.Activity[i].Ip = nil
	}
	for i := range out.ApiKeys {
		key := &out.ApiKeys[i]
		key.LastUsedIp = nil
		key.AllowedIps = []openapi.ApiKeyAllowedIP{}
		key.AllowedIpsRedacted = new(openapi.ApiKeyAllowedIpsRedacted(true))
	}
}
