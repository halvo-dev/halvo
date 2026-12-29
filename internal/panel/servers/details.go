package servers

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
)

// Server details, client settings, suspension and the install state toggle
// (SPEC-0005 D24, D25, D28–D30, D53). Every admin operation checks its
// admin.* key first; every client operation answers 404 for an invisible
// server, 409 server_suspended, then 403 for the missing permission.

// Limits of the details (§ Limits).
const (
	MaxDescriptionRunes = 500
	MaxNameRunes        = 64
	// ClientSettingsRate and ClientStartupRate are the client update rates
	// per server and minute (§ Behavior 7.1).
	ClientSettingsRate = 10
	ClientStartupRate  = 10
)

// ServerRevoker is authz.RevokeServer (S-03, D19): it bumps the server's
// grant generation and records the revocation in the caller's transaction.
type ServerRevoker interface {
	RevokeServer(ctx context.Context, tx pgx.Tx, serverID string) (seq, grantGeneration int64, err error)
}

// SetRevoker wires the revocation log (set once at startup; the revoker is
// built after this service).
func (s *Service) SetRevoker(r ServerRevoker) { s.Revoker = r }

// errDeleting is the admin API's answer for a server in a deletion state
// (SPEC-0005 § Error cases); the client API answers 404 (D15).
var errDeleting = problem.New(apierrors.ServerDeleting, "The server is being deleted.")

var errExternalIDTaken = &problem.Error{Code: apierrors.Conflict, Detail: "The external ID is used by another server.",
	Fields: []problem.FieldError{problem.Field("/external_id", apierrors.Conflict)}}

// externalIDViolation reports whether err is the unique violation of
// servers.external_id (a concurrent writer took the ID).
func externalIDViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "servers_external_id"
}

var externalIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

// ValidExternalID reports whether id is 1–64 of [A-Za-z0-9._:-] (D24).
func ValidExternalID(id string) bool { return externalIDPattern.MatchString(id) }

// ValidName reports whether name has 1–64 characters of valid UTF-8 without
// control characters.
func ValidName(name string) bool {
	n := utf8.RuneCountInString(name)
	return utf8.ValidString(name) && n >= 1 && n <= MaxNameRunes && !strings.ContainsFunc(name, unicode.IsControl)
}

// ValidDescription reports whether d has at most 500 characters of valid
// UTF-8 without control characters other than a line feed (D24).
func ValidDescription(d string) bool {
	if !utf8.ValidString(d) || utf8.RuneCountInString(d) > MaxDescriptionRunes {
		return false
	}
	return !strings.ContainsFunc(d, func(r rune) bool { return r != '\n' && unicode.IsControl(r) })
}

// revoke runs authz.RevokeServer in tx; without a wired revoker it fails
// closed (S-03: no trigger may skip its revocation).
func (s *Service) revoke(ctx context.Context, tx pgx.Tx, serverID string) error {
	if s.Revoker == nil {
		return errors.New("servers: no revoker wired; refusing a change without revocation")
	}
	if _, _, err := s.Revoker.RevokeServer(ctx, tx, serverID); err != nil {
		return dbErr("revoke server", err)
	}
	return nil
}

// adminServerCheck decides the admin permission p on the node of
// serverID (SPEC-0010 D4, D27; TASK-0092): 403 for a subject that holds p
// on no node (before any lookup), 404 for a server on another node, like
// a missing one (P-PERM-04).
func (s *Service) adminServerCheck(ctx context.Context, subj authz.Subject, p permissions.Permission, serverID string) error {
	err := adminDecision(nodescope.Check(ctx, s.Authz, subj, p, func(ctx context.Context) (string, error) {
		srv, err := s.load(ctx, s.Pool, serverID)
		return srv.NodeID, err
	}))
	if err == nil {
		s.Hooks.Run(ctx, HookAdminChecked)
	}
	return err
}

// HookAdminChecked pauses an admitted admin request before its row locks.
const HookAdminChecked = "servers.admin.checked"

// adminNodeCheck decides p on the node nodeID (404 for another node).
func (s *Service) adminNodeCheck(ctx context.Context, subj authz.Subject, p permissions.Permission, nodeID string) error {
	return adminDecision(nodescope.CheckNode(ctx, s.Authz, subj, p, nodeID))
}

// adminTargetNodeCheck decides p for a change that targets the node
// nodeID named in a request body (server create): another node is 403,
// since the node is no resource of the path.
func (s *Service) adminTargetNodeCheck(ctx context.Context, subj authz.Subject, p permissions.Permission, nodeID string) error {
	err := nodescope.CheckNode(ctx, s.Authz, subj, p, nodeID)
	if errors.Is(err, nodescope.ErrOtherNode) {
		err = authz.ErrDenied
	}
	return adminDecision(err)
}

// adminDecision maps a node-scope decision to the API's problems.
func adminDecision(err error) error {
	if errors.Is(err, nodescope.ErrOtherNode) {
		return errNotFound
	}
	return denied(err)
}

// DetailsInput is a parsed ServerDetailsUpdate: a nil member keeps its
// value; ExternalIDSet with a nil ExternalID clears the external ID.
type DetailsInput struct {
	Name          *string
	Description   *string
	ExternalIDSet bool
	ExternalID    *string
	OwnerID       *string
	// CrashPolicy is SPEC-0014 D1 (TASK-0136): it sets the server's own enabled
	// and clean_exit_is_crash. nil keeps them.
	CrashPolicy *CrashPolicyInput
	// CrashOverrides sets or gives back each value (SPEC-0017 D2); never with
	// CrashPolicy.
	CrashOverrides *CrashOverridesUpdate
	OOMKiller      *bool
	Timezone       Override[string]
	Autostart      *bool
}

// CrashPolicyInput is a parsed CrashPolicy. The lock window and the excerpt
// are read only: a request may only repeat the value in force.
type CrashPolicyInput struct {
	Enabled, CleanExitIsCrash bool
	LockSeconds, ExcerptLines *int32
}

// lifecycle reports whether in names a setting of Lifecycle.
func (in DetailsInput) lifecycle() bool {
	return in.CrashPolicy != nil || in.CrashOverrides != nil || in.OOMKiller != nil || in.Timezone.Set || in.Autostart != nil
}

// apply returns cur with the lifecycle settings of in; force is the crash
// policy in force before the change.
func (in DetailsInput) apply(cur Lifecycle, force CrashPolicy) (Lifecycle, error) {
	next := cur
	if p := in.CrashPolicy; p != nil {
		if p.LockSeconds != nil && *p.LockSeconds != force.LockSeconds {
			return Lifecycle{}, problem.Validation(problem.Field("/crash_policy/lock_seconds", apierrors.ValidationFailed))
		}
		if p.ExcerptLines != nil && *p.ExcerptLines != force.ExcerptLines {
			return Lifecycle{}, problem.Validation(problem.Field("/crash_policy/excerpt_lines", apierrors.ValidationFailed))
		}
		next.Crash.Enabled, next.Crash.CleanExitIsCrash = &p.Enabled, &p.CleanExitIsCrash
	}
	if o := in.CrashOverrides; o != nil {
		next.Crash = o.Apply(cur.Crash)
	}
	if in.OOMKiller != nil {
		next.OOMKiller = *in.OOMKiller
	}
	if in.Autostart != nil {
		next.Autostart = *in.Autostart
	}
	next.Timezone = in.Timezone.apply(cur.Timezone)
	return next, nil
}

// DetailsResult is ServerDetailsResult (D53).
type DetailsResult struct {
	ID          string
	Name        string
	Description string
	ExternalID  *string
	OwnerID     string
	// CrashPolicy is the policy in force, Lifecycle the stored settings.
	CrashPolicy CrashPolicy
	Lifecycle   Lifecycle
}

// UpdateDetails is the admin details change (D24): name, description,
// external ID and owner in one transaction. An owner change removes the new
// owner's subuser row and revokes every session of the server (D19, S-03);
// nothing here is daemon-relevant, so the generation stays (D7). Lock order
// of the subuser transactions (D37): the server row FOR UPDATE, the new
// owner's user row FOR KEY SHARE (foreign key), authz.subusers, the
// revocation head. A change of the crash policy, the autostart or the time
// zone is daemon-relevant (applyLifecycle).
func (s *Service) UpdateDetails(ctx context.Context, subj authz.Subject, serverID string, in DetailsInput) (DetailsResult, error) {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersDetails, serverID); err != nil {
		return DetailsResult{}, err
	}
	ref, err := s.load(ctx, s.Pool, serverID)
	if err != nil {
		return DetailsResult{}, err
	}
	var out DetailsResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if in.lifecycle() {
			// The crash defaults of the node stay as they are read here.
			if err := s.Infra.LockNodeShare(ctx, tx, ref.NodeID); err != nil {
				return err
			}
		}
		cur, err := s.lockAndLoad(ctx, tx, serverID)
		if err != nil {
			return err
		}
		if err := s.recheckAdmin(ctx, tx, subj, cur, permissions.AdminServersDetails); err != nil {
			return err
		}
		if cur.DeletionState != nil {
			return errDeleting
		}
		q := store.New(tx)
		next := DetailsResult{ID: cur.ID, Name: cur.Name, Description: cur.Description, ExternalID: cur.ExternalID, OwnerID: cur.OwnerID}
		if in.Name != nil {
			next.Name = *in.Name
		}
		if in.Description != nil {
			next.Description = *in.Description
		}
		if in.ExternalIDSet {
			next.ExternalID = in.ExternalID
		}
		if next.ExternalID != nil && !eqPtr(next.ExternalID, cur.ExternalID) {
			switch holder, err := q.ExternalIDHolder(ctx, next.ExternalID); {
			case err == nil && holder != cur.ID:
				return errExternalIDTaken
			case err != nil && !db.IsNoRows(err):
				return dbErr("external id", err)
			}
		}
		ownerChanged := in.OwnerID != nil && *in.OwnerID != cur.OwnerID
		if ownerChanged {
			ok, err := s.Auth.UserExists(ctx, tx, *in.OwnerID)
			if err != nil {
				return err
			}
			if !ok {
				return problem.Validation(problem.Field("/owner_id", apierrors.ValidationFailed))
			}
			next.OwnerID = *in.OwnerID
		}
		if err := q.SetServerDetails(ctx, store.SetServerDetailsParams{ID: cur.ID, Name: next.Name, Description: next.Description,
			ExternalID: next.ExternalID, OwnerID: next.OwnerID}); err != nil {
			if externalIDViolation(err) {
				return errExternalIDTaken
			}
			return dbErr("set details", err)
		}
		if ownerChanged {
			// D24: the new owner holds every server.* key as owner; a
			// membership row of theirs would be a second, stale grant.
			if s.Subusers == nil {
				return errNoSubusers
			}
			if err := s.Subusers.RemoveUser(ctx, tx, cur.ID, next.OwnerID); err != nil {
				return err
			}
			if err := s.revoke(ctx, tx, cur.ID); err != nil {
				return err
			}
			if s.OwnerChanged != nil {
				if err := s.OwnerChanged(ctx, tx, cur.ID); err != nil {
					return err
				}
			}
		}
		if in.lifecycle() && cur.NodeID != ref.NodeID {
			return problem.New(apierrors.Conflict, "The server moved; retry.")
		}
		life, err := s.applyLifecycle(ctx, tx, cur, in, &next)
		if err != nil {
			return err
		}
		out = next
		changed := activity.Changed(activity.Field("name", next.Name != cur.Name), activity.Field("description", next.Description != cur.Description),
			activity.Field("external_id", !eqPtr(next.ExternalID, cur.ExternalID)), activity.Field("owner_id", ownerChanged),
			activity.Field("crash_policy", in.CrashPolicy != nil && !life.Crash.equal(next.Lifecycle.Crash)),
			activity.Field("crash_overrides", in.CrashOverrides != nil && !life.Crash.equal(next.Lifecycle.Crash)),
			activity.Field("oom_killer", life.OOMKiller != next.Lifecycle.OOMKiller),
			activity.Field("timezone", !eqPtr(life.Timezone, next.Lifecycle.Timezone)),
			activity.Field("autostart", life.Autostart != next.Lifecycle.Autostart))
		if len(changed) > 0 {
			p, err := activity.Properties(genactivity.AdminServerDetailsProperties{Changed: changed})
			if err != nil {
				return err
			}
			if err := s.recordAdmin(ctx, tx, subj, cur.ID, genactivity.AdminServerDetails, p, serverSubject(cur.ID)); err != nil {
				return err
			}
		}
		return s.runBeforeCommit(ctx, tx)
	})
	if err != nil && externalIDViolation(err) {
		return DetailsResult{}, errExternalIDTaken
	}
	return out, err
}

// applyLifecycle stores the lifecycle settings of in, fills out and returns the
// settings before. How a change reaches the node depends on what it needs:
//
//   - the crash policy in force and the autostart count without a restart, and
//     for the daemon's own start after a crash: a spec sync or the next start
//     brings them (SPEC-0017 D2);
//   - the time zone applies at the next start, for which the generation rises;
//   - the OOM setting never leaves the panel (SPEC-0017 D1).
//
// The success of an open resource update must find the generation it started
// from, so a change during one waits for the spec sync after it.
func (s *Service) applyLifecycle(ctx context.Context, tx pgx.Tx, srv Server, in DetailsInput, out *DetailsResult) (Lifecycle, error) {
	cur, err := lifecycleOf(ctx, tx, srv.ID)
	if err != nil {
		return Lifecycle{}, err
	}
	defaults, err := s.Infra.CrashDefaults(ctx, tx, srv.NodeID)
	if err != nil {
		return Lifecycle{}, err
	}
	force := cur.Crash.Resolve(defaults)
	next, err := in.apply(cur, force)
	if err != nil {
		return Lifecycle{}, err
	}
	out.Lifecycle, out.CrashPolicy = next, next.Crash.Resolve(defaults)
	if cur.equal(next) {
		return cur, nil
	}
	node, err := s.Infra.GetNode(ctx, tx, srv.NodeID)
	if err != nil {
		return Lifecycle{}, err
	}
	if err := requireLifecycleSupport(node, cur, next); err != nil {
		return Lifecycle{}, err
	}
	if err := setLifecycle(ctx, tx, srv.ID, next); err != nil {
		return Lifecycle{}, err
	}
	q := store.New(tx)
	if err := q.BumpConfigGeneration(ctx, srv.ID); err != nil {
		return Lifecycle{}, dbErr("bump config generation", err)
	}
	live := force != out.CrashPolicy || cur.Autostart != next.Autostart
	restart := !eqPtr(cur.Timezone, next.Timezone)
	if !live && !restart {
		return cur, nil
	}
	open, _, err := s.openUpdate(ctx, tx, srv.ID)
	if err != nil {
		return Lifecycle{}, err
	}
	ready := srv.Provisioning == ProvisioningReady
	if open || live && ready {
		if err := requestSpecSync(ctx, tx, srv.ID); err != nil {
			return Lifecycle{}, err
		}
	}
	switch {
	case !open && (restart || !ready):
		// The next start or the first container brings the change.
		if _, err := q.BumpNodeGeneration(ctx, srv.ID); err != nil {
			return Lifecycle{}, dbErr("bump generation", err)
		}
	case open && restart && runningState(srv.RuntimeState):
		if err := q.RequireRestart(ctx, srv.ID); err != nil {
			return Lifecycle{}, dbErr("require restart", err)
		}
	}
	return cur, nil
}

// SettingsResult is ServerSettingsResult (D53).
type SettingsResult struct {
	Name        string
	Description string
}

func (s *Service) settingsLimiter() *ratelimit.Limiter {
	l, _ := ratelimit.New(s.Pool, s.Clock, "client_settings_update", ClientSettingsRate, time.Minute)
	return l
}

// errDescriptionLocked refuses a client description change while
// servers.description_editable is false (SPEC-0010 D18).
var errDescriptionLocked = problem.New(apierrors.Forbidden, "Server descriptions cannot be changed on this panel.")

// UpdateSettings is the client rename (D25, server.settings.rename): name
// and description; 10 per minute per server.
func (s *Service) UpdateSettings(ctx context.Context, subj authz.Subject, serverID string, name, description *string) (SettingsResult, error) {
	return s.updateSettings(ctx, subj, serverID, permissions.ServerSettingsRename, name, description)
}

// UpdateDescription changes only the description under its dedicated grant.
func (s *Service) UpdateDescription(ctx context.Context, subj authz.Subject, serverID, description string) (SettingsResult, error) {
	return s.updateSettings(ctx, subj, serverID, permissions.ServerSettingsDescription, nil, &description)
}

func (s *Service) updateSettings(ctx context.Context, subj authz.Subject, serverID string, perm permissions.Permission, name, description *string) (SettingsResult, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return SettingsResult{}, err
	}
	if err := s.require(ctx, subj, srv, perm); err != nil {
		return SettingsResult{}, err
	}
	if description != nil && *description != srv.Description && s.DescriptionEditable != nil {
		editable, err := s.DescriptionEditable(ctx)
		if err != nil {
			return SettingsResult{}, err
		}
		if !editable {
			return SettingsResult{}, errDescriptionLocked
		}
	}
	if ok, retry, err := s.settingsLimiter().Allow(ctx, srv.ID); err != nil {
		return SettingsResult{}, err
	} else if !ok {
		return SettingsResult{}, problem.RateLimited(retry)
	}
	var out SettingsResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, err := s.lockSubuserServer(ctx, tx, srv.ID)
		if err != nil {
			return err
		}
		// S-01, D15, D30: decide again on the locked row with fresh grants.
		if err := s.recheckClient(ctx, tx, subj, cur, perm); err != nil {
			return err
		}
		if perm == permissions.ServerSettingsDescription {
			if err := restoreConflict(ctx, tx, cur.ID, false); err != nil {
				return err
			}
		}
		out = SettingsResult{Name: cur.Name, Description: cur.Description}
		if name != nil {
			out.Name = *name
		}
		if description != nil {
			out.Description = *description
		}
		if err := store.New(tx).SetServerDetails(ctx, store.SetServerDetailsParams{ID: cur.ID, Name: out.Name,
			Description: out.Description, ExternalID: cur.ExternalID, OwnerID: cur.OwnerID}); err != nil {
			return dbErr("set settings", err)
		}
		if out.Name != cur.Name {
			p, err := activity.Properties(genactivity.ServerSettingsRenameProperties{OldName: cur.Name, NewName: out.Name})
			if err != nil {
				return err
			}
			if err := s.recordServer(ctx, tx, subj, cur, genactivity.ServerSettingsRename, p); err != nil {
				return err
			}
		}
		if out.Description != cur.Description {
			if err := s.recordServer(ctx, tx, subj, cur, genactivity.ServerSettingsDescription, map[string]any{}); err != nil {
				return err
			}
		}
		return s.runBeforeCommit(ctx, tx)
	})
	return out, err
}

// InstallStateResult is InstallStateResult.
type InstallStateResult struct {
	State     string
	ErrorCode *string
}

// SetInstallState overrides the install state (D28, admin.servers.reinstall):
// only without an open install attempt; installed true → succeeded, false →
// failed with install_state_overridden.
func (s *Service) SetInstallState(ctx context.Context, subj authz.Subject, serverID string, installed bool) (InstallStateResult, error) {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersReinstall, serverID); err != nil {
		return InstallStateResult{}, err
	}
	if _, err := s.load(ctx, s.Pool, serverID); err != nil {
		return InstallStateResult{}, err
	}
	var out InstallStateResult
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, err := s.lockAndLoad(ctx, tx, serverID)
		if err != nil {
			return err
		}
		if err := s.recheckAdmin(ctx, tx, subj, cur, permissions.AdminServersReinstall); err != nil {
			return err
		}
		// SPEC-0011 D29: 409 server_transferring before any change.
		if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
			return err
		}
		switch {
		case cur.DeletionState != nil:
			return errDeleting
		case cur.InstallState == InstallPending || cur.InstallState == InstallRunning:
			return problem.New(apierrors.ServerInstalling, "An install of the server is pending or running.")
		}
		out = InstallStateResult{State: InstallSucceeded}
		if !installed {
			code := string(apierrors.InstallStateOverridden)
			out = InstallStateResult{State: InstallFailed, ErrorCode: &code}
		}
		if err := store.New(tx).OverrideInstallState(ctx, store.OverrideInstallStateParams{
			ID: cur.ID, InstallState: &out.State, InstallErrorCode: out.ErrorCode,
		}); err != nil {
			return dbErr("override install state", err)
		}
		p, err := activity.Properties(genactivity.AdminServerInstallStateProperties{State: out.State})
		if err != nil {
			return err
		}
		if err := s.recordAdmin(ctx, tx, subj, cur.ID, genactivity.AdminServerInstallState, p, serverSubject(cur.ID)); err != nil {
			return err
		}
		return s.runBeforeCommit(ctx, tx)
	})
	return out, err
}

// AdminListItem is AdminServerListItem.
type AdminListItem struct {
	ID, Name, NodeID, OwnerID string
	ExternalID                *string
	PrimaryAllocation         *AllocationView
	RuntimeState              string
	Suspended                 bool
	DeletionState             *string
	// EffectiveIconUpdatedAt is Server.EffectiveIconUpdatedAt; nil also
	// when the caller may not read the icon.
	EffectiveIconUpdatedAt *time.Time
}

// AdminListFilter is the query of listAdminServers (D22).
type AdminListFilter struct {
	Query  string
	NodeID *string
	// OwnerID keeps only the servers of that owner (audit J-13).
	OwnerID *string
	// EggID keeps only the servers of that egg (TASK-0321).
	EggID *string
	// State is one of the contract's state filters (TASK-0321); the handler
	// checks it against the enum.
	State *string
	After string
	Limit int
}

// likeEscaper escapes the LIKE metacharacters of a search term.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ListAdmin is the admin server list (D22, admin.servers.read): every server
// except tombstones, ordered by ID, searched by name (case-insensitive
// substring), ID prefix, external ID and ip:port, optionally only one
// owner's. next is the last ID of a full page ("" on the last page).
func (s *Service) ListAdmin(ctx context.Context, subj authz.Subject, f AdminListFilter) (list []AdminListItem, next string, err error) {
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminServersRead)
	if err != nil {
		return nil, "", adminDecision(err)
	}
	p := store.AdminListServersParams{After: f.After, NodeID: f.NodeID, OwnerID: f.OwnerID, EggID: f.EggID, State: f.State, AllNodes: scope.All, NodeIds: append([]string{}, scope.NodeIDs...),
		Max: int32(f.Limit + 1)} //nolint:gosec // limit ≤ 100
	if q := strings.TrimSpace(f.Query); q != "" {
		p.Query, p.NamePattern = &q, ptr(likeEscaper.Replace(q))
		if ip, port, ok := splitAddrPort(q); ok {
			p.Ip, p.Port = &ip, &port
		}
	}
	rows, err := store.New(s.Pool).AdminListServers(ctx, p)
	if err != nil {
		return nil, "", dbErr("admin list", err)
	}
	if len(rows) > f.Limit {
		rows = rows[:f.Limit]
		next = rows[len(rows)-1].ID
	}
	idList, eggIDs := make([]string, 0, len(rows)), make([]string, 0, len(rows))
	for _, r := range rows {
		idList, eggIDs = append(idList, r.ID), append(eggIDs, r.EggID)
	}
	allocs, err := s.Infra.ServersAllocations(ctx, s.Pool, idList)
	if err != nil {
		return nil, "", err
	}
	eggIcons, err := s.Eggs.IconTimes(ctx, s.Pool, eggIDs)
	if err != nil {
		return nil, "", err
	}
	seen, err := s.iconReaders(ctx, subj, rows)
	if err != nil {
		return nil, "", err
	}
	list = make([]AdminListItem, 0, len(rows))
	for _, r := range rows {
		it := AdminListItem{ID: r.ID, Name: r.Name, NodeID: r.NodeID, OwnerID: r.OwnerID, ExternalID: r.ExternalID,
			RuntimeState: r.RuntimeState, Suspended: r.SuspendedAt != nil, DeletionState: r.DeletionState,
		}
		if seen[r.ID] {
			it.EffectiveIconUpdatedAt = effectiveIcon(r.IconUpdatedAt, eggIcons, r.EggID)
		}
		srv := Server{ID: r.ID, PrimaryAllocationID: r.PrimaryAllocationID}
		for _, a := range allocs[r.ID] {
			if r.PrimaryAllocationID != nil && a.ID == *r.PrimaryAllocationID {
				v := viewOf(srv, a)
				it.PrimaryAllocation = &v
			}
		}
		list = append(list, it)
	}
	return list, next, nil
}

// SystemNodeServers lists every server of nodeID except tombstones, by ID,
// for the local CLI (`halvo server power --all`, SPEC-0010 D15, D41;
// TASK-0092): local database access is full trust, no grant is checked.
func (s *Service) SystemNodeServers(ctx context.Context, nodeID string) ([]AdminListItem, error) {
	if _, err := s.Infra.GetNode(ctx, nil, nodeID); err != nil {
		return nil, err
	}
	var out []AdminListItem
	after := ""
	for {
		rows, err := store.New(s.Pool).AdminListServers(ctx, store.AdminListServersParams{After: after, NodeID: &nodeID, AllNodes: true, NodeIds: []string{}, Max: 500})
		if err != nil {
			return nil, dbErr("node servers", err)
		}
		for _, r := range rows {
			out = append(out, AdminListItem{ID: r.ID, Name: r.Name, NodeID: r.NodeID, OwnerID: r.OwnerID, ExternalID: r.ExternalID,
				RuntimeState: r.RuntimeState, Suspended: r.SuspendedAt != nil, DeletionState: r.DeletionState})
		}
		if len(rows) < 500 {
			return out, nil
		}
		after = rows[len(rows)-1].ID
	}
}

// splitAddrPort reads "ip:port" (IPv6 as "[addr]:port" or the last colon)
// into a canonical address and an allocation port.
func splitAddrPort(q string) (string, int32, bool) {
	i := strings.LastIndexByte(q, ':')
	if i <= 0 || i == len(q)-1 {
		return "", 0, false
	}
	host := strings.TrimSuffix(strings.TrimPrefix(q[:i], "["), "]")
	ip, ok := CanonicalIP(host)
	if !ok {
		return "", 0, false
	}
	port := 0
	for _, c := range q[i+1:] {
		if c < '0' || c > '9' || port > infra.MaxAllocationPort {
			return "", 0, false
		}
		port = port*10 + int(c-'0')
	}
	if port < infra.MinAllocationPort || port > infra.MaxAllocationPort {
		return "", 0, false
	}
	return ip, int32(port), true
}

// Tombstone is a force-deleted server the daemon has not confirmed yet
// (D32: the admin node page lists them).
type Tombstone struct {
	ID   string
	Name string
}

// NodeTombstones lists a node's tombstones (admin.servers.read).
func (s *Service) NodeTombstones(ctx context.Context, subj authz.Subject, nodeID string) ([]Tombstone, error) {
	if err := s.adminNodeCheck(ctx, subj, permissions.AdminServersRead, nodeID); err != nil {
		return nil, err
	}
	rows, err := store.New(s.Pool).NodeTombstones(ctx, nodeID)
	if err != nil {
		return nil, dbErr("tombstones", err)
	}
	out := make([]Tombstone, 0, len(rows))
	for _, r := range rows {
		out = append(out, Tombstone{ID: r.ID, Name: r.Name})
	}
	return out, nil
}
