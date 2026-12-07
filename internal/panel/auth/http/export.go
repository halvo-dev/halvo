package http

import (
	"context"
	"errors"
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The account export (TASK-0148 FT-P1, PRIV-NC): GET
// /api/client/account/export in the account_mutation class (sudo, D9).
// The auth sections come from the same service reads as their own account
// routes, rendered by the same mappers; servers and activity come from
// the modules that own them (ExportSources, wired in app.go). Nothing is
// selected by a parameter: every section is read for the session's own
// user, so another user's data is never part of an export.

// ExportSources are the sections of an account export that other modules
// own. Both are required: without them the export fails closed (500)
// instead of returning an incomplete copy.
type ExportSources struct {
	// Servers returns at most limit of the user's owned servers and
	// subuser memberships, newest first, and whether more exist.
	Servers func(ctx context.Context, userID string, limit int) ([]openapi.AccountExportServer, bool, error)
	// Activity returns at most limit of sub's account activity in the
	// listAccountActivity projection, newest first, and whether more exist.
	Activity func(ctx context.Context, sub authz.Subject, limit int) ([]openapi.ActivityEvent, bool, error)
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
	out, err := h.exportAccount(r, sess)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="halvo-account-export-`+out.ExportedAt.Format("2006-01-02")+`.json"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	jsonbody.Write(w, http.StatusOK, out)
}

func (h *Handlers) exportAccount(r *http.Request, sess auth.Session) (openapi.AccountExport, error) {
	ctx := r.Context()
	if h.export.Servers == nil || h.export.Activity == nil {
		return openapi.AccountExport{}, errExportUnwired
	}
	if err := h.svc.AllowAccountExport(ctx, sess); err != nil {
		return openapi.AccountExport{}, err
	}
	out := openapi.AccountExport{Format: openapi.AccountExportFormatV1, ExportedAt: h.svc.Now().UTC(), Truncated: []openapi.AccountExportTruncated{}}
	userID := sess.User.ID

	a, err := h.svc.Account(ctx, userID)
	if err != nil {
		return out, err
	}
	out.Account = accountOut(a)

	st, err := h.svc.MfaStatus(ctx, sess)
	if err != nil {
		return out, err
	}
	out.Mfa = openapi.MfaStatus{
		Factors: factorKinds(st.Factors), Passkeys: st.Passkeys, RecoveryCodesRemaining: st.RecoveryCodesRemaining,
		Required: st.Required, EmailVerified: st.EmailVerified,
	}

	passkeys, err := h.svc.ListPasskeys(ctx, sess)
	if err != nil {
		return out, err
	}
	out.Passkeys = make([]openapi.Passkey, 0, len(passkeys))
	for _, p := range passkeys {
		out.Passkeys = append(out.Passkeys, passkeyJSON(p))
	}

	identities, err := h.svc.ListIdentities(ctx, sess)
	if err != nil {
		return out, err
	}
	out.Identities = make([]openapi.Identity, 0, len(identities))
	for _, i := range identities {
		out.Identities = append(out.Identities, openapi.Identity{
			Id: i.ID, IdpId: i.IdpID, IdpName: i.IdpName, Kind: openapi.IdentityProviderKind(i.Kind),
			ExternalName: i.ExternalName, CreatedAt: i.CreatedAt.UTC(),
		})
	}

	sessions, more, err := h.svc.ExportSessions(ctx, sess)
	if err != nil {
		return out, err
	}
	if more {
		out.Truncated = append(out.Truncated, openapi.AccountExportTruncatedSessions)
	}
	out.Sessions = make([]openapi.AccountExportSession, 0, len(sessions))
	for _, s := range sessions {
		out.Sessions = append(out.Sessions, openapi.AccountExportSession{
			Id: s.PublicID, State: openapi.SessionState(s.State), AuthMethod: openapi.LoginMethod(s.Method),
			Remember: s.Remember, CreatedAt: s.CreatedAt.UTC(), LastSeenAt: s.LastSeenAt.UTC(),
			Ip: nonEmpty(s.IP), UserAgent: nonEmpty(s.UserAgent), DeviceLabel: s.DeviceLabel, Current: s.Current,
		})
	}

	keys, err := h.svc.ExportAccountKeys(ctx, sess)
	if err != nil {
		return out, err
	}
	out.ApiKeys = make([]openapi.ApiKey, 0, len(keys))
	for _, k := range keys {
		out.ApiKeys = append(out.ApiKeys, apiKeyJSON(k))
	}

	sshKeys, err := h.svc.ListSSHKeys(ctx, sess)
	if err != nil {
		return out, err
	}
	out.SshKeys = make([]openapi.SshKey, 0, len(sshKeys))
	for _, k := range sshKeys {
		out.SshKeys = append(out.SshKeys, sshKeyJSON(k))
	}

	servers, more, err := h.export.Servers(ctx, userID, auth.ExportMaxServers)
	if err != nil {
		return out, err
	}
	if more {
		out.Truncated = append(out.Truncated, openapi.AccountExportTruncatedServers)
	}
	out.Servers = servers

	events, more, err := h.export.Activity(ctx, authz.SubjectFrom(ctx), auth.ExportMaxActivity)
	if err != nil {
		return out, err
	}
	if more {
		out.Truncated = append(out.Truncated, openapi.AccountExportTruncatedActivity)
	}
	out.Activity = events

	// The event last: a session revoked while the export was assembled
	// gets no export (RecordAccountExport re-validates it).
	if err := h.svc.RecordAccountExport(ctx, sess, client(r)); err != nil {
		return out, err
	}
	return out, nil
}
