package servers

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Startup (SPEC-0005 D26, D27, D51, D53): the admin changes egg, image,
// startup label and every variable; a client reads the startup page and
// changes its write variables and the image among the egg's labels. Every
// change is validated exactly like a create (the egg rules, the planner and
// the rendered-argv check of SPEC-0004 D59 and SPEC-0002 D57) before
// anything is stored; the rendered argv is only validated, never shown
// (T-C03). Clients never change the startup command or label (T-B04).

// StartupVariable is a variable of the client startup page (user_access
// read or write; hidden ones are never listed, D27).
type StartupVariable struct {
	EnvName     string
	Name        string
	Description string
	// Default is the value of the egg.
	Default    string
	Value      string
	UserAccess string
	Rules      format.Rules
}

// StartupView is ServerStartup.
type StartupView struct {
	ImageLabel   *string
	CustomImage  bool
	Images       []string
	StartupLabel string
	StartupArgv  []string
	Variables    []StartupVariable
}

// GetStartup returns the startup page (server.startup.read): the image
// labels, the startup label with the unrendered argv templates in force (the
// server's own line while it has one) and the read and write variables;
// hidden variables are omitted entirely (D27).
func (s *Service) GetStartup(ctx context.Context, subj authz.Subject, serverID string) (StartupView, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return StartupView{}, err
	}
	if err := s.require(ctx, subj, srv, permissions.ServerStartupRead); err != nil {
		return StartupView{}, err
	}
	var out StartupView
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		def, err := s.lockedDefinition(ctx, tx, srv)
		if err != nil {
			return err
		}
		cur, err := s.load(ctx, tx, srv.ID)
		if err != nil {
			return err
		}
		if cur.EggID != srv.EggID {
			return problem.New(apierrors.Conflict, "The server changed; reload it and retry.")
		}
		values, err := s.variableValues(ctx, tx, cur, def)
		if err != nil {
			return err
		}
		out = startupView(cur, def, values)
		return nil
	})
	return out, err
}

func startupView(srv Server, def format.Definition, values map[string]string) StartupView {
	out := StartupView{CustomImage: srv.CustomImage != nil, Images: []string{}, Variables: []StartupVariable{}}
	if srv.CustomImage == nil {
		label := imageOf(def, srv.ImageLabel).Label
		out.ImageLabel = &label
	}
	for _, im := range def.Images {
		out.Images = append(out.Images, im.Label)
	}
	out.StartupLabel, out.StartupArgv = startupOf(def, srv.StartupLabel).Label, startupArgv(def, srv)
	for _, v := range def.Variables {
		if !clientVariable(v) {
			continue // hidden: absent, not even its name (D27)
		}
		out.Variables = append(out.Variables, StartupVariable{EnvName: v.EnvName, Name: v.Name, Description: v.Description,
			Default: v.Default, Value: values[v.EnvName], UserAccess: v.UserAccess, Rules: v.Rules})
	}
	return out
}

// clientVariable reports whether the users of a server see a variable.
func clientVariable(v format.Variable) bool { return v.UserAccess == "read" || v.UserAccess == "write" }

// ClientStartupInput is a parsed ServerStartupUpdate.
type ClientStartupInput struct {
	// Variables are secret.Secret: the values are never logged (S-13).
	Variables  map[string]secret.Secret
	ImageLabel *string
}

// ClientStartupResult is ClientStartupUpdateResult (D53): no variable value.
type ClientStartupResult struct {
	Generation int64
	ImageLabel *string
}

func (s *Service) startupLimiter() *ratelimit.Limiter {
	l, _ := ratelimit.New(s.Pool, s.Clock, "client_startup_update", ClientStartupRate, time.Minute)
	return l
}

// AdmitClientStartup runs the steps of a client startup update before any
// field of the body is read (S-01, D27): 404, 409 server_suspended,
// server.startup.update and, when the body names image_label,
// server.startup.image (403), then the rate of 10 per minute per server.
func (s *Service) AdmitClientStartup(ctx context.Context, subj authz.Subject, serverID string, image bool) error {
	need := []permissions.Permission{permissions.ServerStartupUpdate}
	if image {
		need = append(need, permissions.ServerStartupImage)
	}
	return s.admitClientStartup(ctx, subj, serverID, need)
}

func (s *Service) admitClientStartup(ctx context.Context, subj authz.Subject, serverID string, need []permissions.Permission) error {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return err
	}
	for _, p := range need {
		if err := s.require(ctx, subj, srv, p); err != nil {
			return err
		}
	}
	if ok, retry, err := s.startupLimiter().Allow(ctx, srv.ID); err != nil {
		return err
	} else if !ok {
		return problem.RateLimited(retry)
	}
	return nil
}

// installOpen reports whether an install of the server may still run.
func installOpen(srv Server) bool {
	return (srv.InstallState == InstallPending || srv.InstallState == InstallRunning) && srv.Install.CommandID != nil
}

func varPointer(env string) string { return "/variables/" + env }

// UpdateClientStartup changes write variables and the image label of an
// admitted request atomically (D27, D51): a read, hidden or unknown
// variable is 403 at its pointer (an unknown name answers like a hidden
// one, so hidden names cannot be probed); an invalid value or one whose
// rendered argv breaks D59/D57 is 422 at the variable; nothing of the
// request is stored then. Allowed while running; applies at the next start.
func (s *Service) UpdateClientStartup(ctx context.Context, subj authz.Subject, serverID string, in ClientStartupInput) (ClientStartupResult, error) {
	need := []permissions.Permission{permissions.ServerStartupUpdate}
	if in.ImageLabel != nil {
		need = append(need, permissions.ServerStartupImage)
	}
	return s.updateClientStartup(ctx, subj, serverID, need, func(format.Definition) (ClientStartupInput, error) { return in, nil })
}

// updateClientStartup stores what choose makes of the egg of the server. The
// subject holds every permission of need, before the transaction and on the
// locked row.
func (s *Service) updateClientStartup(ctx context.Context, subj authz.Subject, serverID string, need []permissions.Permission, choose func(format.Definition) (ClientStartupInput, error)) (ClientStartupResult, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return ClientStartupResult{}, err
	}
	for _, p := range need {
		if err := s.require(ctx, subj, srv, p); err != nil {
			return ClientStartupResult{}, err
		}
	}
	var out ClientStartupResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		def, err := s.currentDefinition(ctx, tx, srv)
		if err != nil {
			return err
		}
		cur, err := s.lockSubuserServer(ctx, tx, srv.ID)
		if err != nil {
			return err
		}
		// S-01, D15, D30: decide again on the locked row with fresh grants.
		if err := s.recheckClient(ctx, tx, subj, cur, need...); err != nil {
			return err
		}
		if cur.EggID != srv.EggID {
			return problem.New(apierrors.Conflict, "The server changed; reload it and retry.")
		}
		in, err := choose(def)
		if err != nil {
			return err
		}
		var forbidden []problem.FieldError
		for _, env := range sortedKeys(in.Variables) {
			if decl, ok := def.Variable(env); !ok || decl.UserAccess != "write" {
				forbidden = append(forbidden, problem.Field(varPointer(env), apierrors.Forbidden))
			}
		}
		if len(forbidden) > 0 {
			return &problem.Error{Code: apierrors.Forbidden, Detail: "Only variables with write access can be changed.", Fields: forbidden}
		}
		next := cur
		if in.ImageLabel != nil {
			switch {
			case cur.CustomImage != nil:
				// D26, D27: an administrator set a custom image; clients choose
				// only among the egg's images and do not undo it.
				return problem.Validation(problem.Field("/image_label", apierrors.ValidationFailed))
			case !slices.ContainsFunc(def.Images, func(im format.Image) bool { return im.Label == *in.ImageLabel }):
				return problem.Validation(problem.Field("/image_label", apierrors.ValidationFailed))
			}
			next.ImageLabel = *in.ImageLabel
		}
		base, err := s.variableValues(ctx, tx, cur, def)
		if err != nil {
			return err
		}
		merged, changed, err := mergeValues(newValueCheck(), def, base, in.Variables)
		if err != nil {
			return err
		}
		imageChanged := next.ImageLabel != imageOf(def, cur.ImageLabel).Label
		out = ClientStartupResult{Generation: cur.ConfigGeneration}
		if cur.CustomImage == nil {
			label := imageOf(def, next.ImageLabel).Label
			out.ImageLabel = &label
		}
		if len(changed) == 0 && !imageChanged {
			return nil
		}
		if _, open, err := s.openUpdate(ctx, tx, cur.ID); err != nil {
			return err
		} else if open {
			return problem.New(apierrors.ServerBusy, "A resource update of this server is still open; retry when it has finished.")
		}
		r, err := s.Infra.NodeResources(ctx, tx, cur.NodeID)
		if err != nil {
			return err
		}
		if next, err = s.withPrimary(ctx, tx, next); err != nil {
			return err
		}
		if err := s.checkStartup(def, next, base, merged, changed, r); err != nil {
			return err
		}
		q := store.New(tx)
		if imageChanged {
			if err := q.SetServerStartup(ctx, store.SetServerStartupParams{ID: cur.ID, EggID: &cur.EggID, ImageLabel: &next.ImageLabel,
				CustomImage: cur.CustomImage, StartupLabel: &cur.StartupLabel}); err != nil {
				return dbErr("set startup", err)
			}
		}
		for _, env := range changed {
			if err := q.UpsertServerVariable(ctx, store.UpsertServerVariableParams{ServerID: cur.ID, EggID: cur.EggID, EnvName: env, Value: merged[env]}); err != nil {
				return dbErr("set variable", err)
			}
		}
		gen, err := q.BumpGeneration(ctx, cur.ID)
		if err != nil {
			return dbErr("bump generation", err)
		}
		out.Generation = gen.ConfigGeneration
		// SPEC-0008 D3, D5: one event per changed variable with its name,
		// never its value; the image event names the chosen label.
		batch := ""
		if len(changed)+btoi(imageChanged) > 1 {
			batch = activity.NewBatchID()
		}
		for _, env := range changed {
			if err := s.recordStartup(ctx, tx, subj, cur, batch, genactivity.ServerStartupEdit, map[string]any{"variable": env}); err != nil {
				return err
			}
		}
		if imageChanged {
			if err := s.recordStartup(ctx, tx, subj, cur, batch, genactivity.ServerStartupImage, map[string]any{"image": next.ImageLabel}); err != nil {
				return err
			}
		}
		return s.runBeforeCommit(ctx, tx)
	})
	return out, err
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// recordStartup records one startup event of a client change; the events
// of one request share batch (D7).
func (s *Service) recordStartup(ctx context.Context, tx pgx.Tx, subj authz.Subject, srv Server, batch string, name genactivity.Name, props map[string]any) error {
	if s.Recorder == nil {
		return nil
	}
	base, err := activity.ServerOrigin(ctx, tx, subj, srv.ID, srv.OwnerID)
	if err != nil {
		return err
	}
	base.BatchID = batch
	return s.record(ctx, tx, activity.With(base, name, props))
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// mergeValues applies the requested values to base: each must be a declared
// variable whose value passes its rules (422 at /variables/<NAME>). A value
// that the server already has is no change and may be beyond the bound of the
// check (S-07). It returns the merged values and the names whose value changed.
func mergeValues(values *valueCheck, def format.Definition, base map[string]string, req map[string]secret.Secret) (map[string]string, []string, error) {
	merged := make(map[string]string, len(base))
	for k, v := range base {
		merged[k] = v
	}
	var changed []string
	for _, env := range sortedKeys(req) {
		decl, ok := def.Variable(env)
		val := req[env].Reveal()
		err := format.ErrValueRule
		if ok {
			err = values.values.Check(decl.Rules, val)
		}
		if stored, ok := base[env]; ok && stored == val && errors.Is(err, format.ErrValueCost) {
			err = nil
		}
		if err != nil {
			values.refuse(env, varPointer(env), err)
			continue
		}
		if merged[env] != val {
			changed = append(changed, env)
		}
		merged[env] = val
	}
	if err := values.err(); err != nil {
		return nil, nil, err
	}
	return merged, changed, nil
}

// validateRender is the create path's validator (planServer: the planner
// and the rendered-argv check of SPEC-0004 D59 and SPEC-0002 D57), shared
// by create, resource updates and every startup change (D51). renderChecks
// counts its runs (the test seam of AC-48).
func (s *Service) validateRender(def format.Definition, srv Server, vals map[string]string, r infra.Resources) error {
	s.renderChecks.Add(1)
	_, err := planServer(def, srv, vals, r)
	return err
}

// withPrimary fills the render-only primary of srv from its primary
// allocation (SPEC-0005 D6) in dbtx, so the render check sees what the
// daemon renders.
func (s *Service) withPrimary(ctx context.Context, dbtx db.DBTX, srv Server) (Server, error) {
	srv.renderPrimaryIP, srv.renderPrimaryPort = "", 0
	if srv.PrimaryAllocationID == nil {
		return srv, nil
	}
	a, err := s.Infra.GetAllocation(ctx, dbtx, *srv.PrimaryAllocationID)
	if err != nil {
		return Server{}, err
	}
	srv.renderPrimaryIP, srv.renderPrimaryPort = a.IP, a.Port
	return srv, nil
}

// checkStartup validates a startup change like a create (D51). A render
// failure that the variables cause is reported at the variables that cause
// it: each changed variable is tried alone on the old values; if none fails
// alone, every changed one is named.
func (s *Service) checkStartup(def format.Definition, srv Server, base, merged map[string]string, changed []string, r infra.Resources) error {
	err := s.validateRender(def, srv, merged, r)
	if err == nil || len(changed) == 0 {
		return err
	}
	var p *problem.Error
	if !asProblem(err, &p) || len(p.Fields) != 1 || p.Fields[0].Pointer != "/variables" {
		return err
	}
	var fields []problem.FieldError
	for _, env := range changed {
		one := make(map[string]string, len(base))
		for k, v := range base {
			one[k] = v
		}
		one[env] = merged[env]
		if s.validateRender(def, srv, one, r) != nil {
			fields = append(fields, problem.Field(varPointer(env), apierrors.ValidationFailed))
		}
	}
	if len(fields) == 0 {
		for _, env := range changed {
			fields = append(fields, problem.Field(varPointer(env), apierrors.ValidationFailed))
		}
	}
	return problem.Validation(fields...)
}

// AdminStartupInput is a parsed AdminStartupUpdate: a nil member keeps its
// value; ImageLabel and CustomImage are exclusive (checked by the parser).
type AdminStartupInput struct {
	ExpectedGeneration int64
	EggID              *string
	ImageLabel         *string
	CustomImage        *string
	StartupLabel       *string
	Variables          map[string]secret.Secret
	Reinstall          bool
	// StartupCommand is the server's own startup line when StartupCommandSet,
	// nil goes back to the egg's; SkipInstall nil keeps the switch (TASK-0535).
	StartupCommandSet bool
	StartupCommand    *string
	SkipInstall       *bool
	// NetworkMode is SPEC-0013 D1, D3 and SPEC-0017 D3, D4; nil keeps the
	// mode. NetworkName is the Docker network of the mode custom, alone for a
	// server that already is in this mode.
	NetworkMode *string
	NetworkName *string
}

// AdminStartupResult is StartupUpdateResult (D53): no variable value.
type AdminStartupResult struct {
	Generation         int64
	EggID              string
	ImageLabel         *string
	CustomImage        *string
	StartupLabel       string
	ReinstallCommandID *string
	NetworkMode        string
	NetworkName        *string
	StartupCommand     *string
	SkipInstall        bool
}

// UpdateAdminStartup is the admin startup change (D26, admin.servers.startup):
// egg (only while the server is offline; values kept per env name when valid
// under the new egg, else its default), image label or custom image,
// startup label and every variable (hidden and read ones too), validated
// like a create; reinstall queues InstallServer in the same transaction. A
// stale expected_generation is 409 conflict. Lock order: the node row FOR
// SHARE, the egg rows FOR SHARE (the server's and the new one), then the
// server row; a reinstall inserts its command after the server row as the
// admin reinstall does.
func (s *Service) UpdateAdminStartup(ctx context.Context, subj authz.Subject, serverID string, in AdminStartupInput) (AdminStartupResult, error) {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersStartup, serverID); err != nil {
		return AdminStartupResult{}, err
	}
	ref, err := s.load(ctx, s.Pool, serverID)
	if err != nil {
		return AdminStartupResult{}, err
	}
	var out AdminStartupResult
	// SPEC-0013 D1, D3, D32(3): a network-mode switch changes the server's
	// desired allocation set and the node's macvlan addresses, so it holds
	// the node row (LockNode, S-11) and locks the allocations before the
	// server row (lock order, allocations.go).
	want, err := requestedSwitch(ref, in)
	if err != nil {
		return AdminStartupResult{}, err
	}
	modeChange, nameChange := want.Mode != ref.NetworkMode, want.Name != deref(ref.NetworkName)
	networkChange := modeChange || nameChange
	// S-01: the mode that the server gets has its own permission.
	if networkChange && needsNetworkConsent(want.Mode) {
		if err := s.adminTargetNodeCheck(ctx, subj, permissions.AdminServersAllocations, ref.NodeID); err != nil {
			return AdminStartupResult{}, err
		}
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		lockNode := s.Infra.LockNodeShare
		if networkChange {
			lockNode = s.Infra.LockNode
		}
		if err := lockNode(ctx, tx, ref.NodeID); err != nil {
			return err
		}
		oldDef, err := s.currentDefinition(ctx, tx, ref)
		if err != nil {
			return err
		}
		newDef, eggChanged := oldDef, in.EggID != nil && *in.EggID != ref.EggID
		if eggChanged {
			e, err := s.Eggs.LockForShare(ctx, tx, *in.EggID)
			if err != nil {
				if problem.CodeOf(err) == apierrors.NotFound {
					return problem.Validation(problem.Field("/egg_id", apierrors.ValidationFailed))
				}
				return err
			}
			newDef = e.Definition
		}
		if networkChange {
			if _, err := s.lockServerAllocations(ctx, tx, serverID); err != nil {
				return err
			}
		}
		cur, err := s.lockAndLoad(ctx, tx, serverID)
		if err != nil {
			return err
		}
		need := []permissions.Permission{permissions.AdminServersStartup}
		if networkChange && needsNetworkConsent(want.Mode) {
			need = append(need, permissions.AdminServersAllocations)
		}
		if err := s.recheckAdmin(ctx, tx, subj, cur, need...); err != nil {
			return err
		}
		if err := restoreConflict(ctx, tx, cur.ID, false); err != nil {
			return err
		}
		switch {
		case cur.DeletionState != nil:
			return errDeleting
		case cur.ConfigGeneration != in.ExpectedGeneration, cur.EggID != ref.EggID, cur.NodeID != ref.NodeID,
			cur.NetworkMode != ref.NetworkMode, !eqPtr(cur.NetworkName, ref.NetworkName):
			return problem.New(apierrors.Conflict, "The server changed; reload it and retry.")
		case networkChange && !offlineForEggChange(cur):
			return problem.New(apierrors.ServerMustBeOffline, "The network can only be changed while the server is offline.")
		case eggChanged && !offlineForEggChange(cur):
			return problem.New(apierrors.ServerMustBeOffline, "The egg can only be changed while the server is offline.")
		case eggChanged && installOpen(cur):
			// The installer of the old egg may still run.
			return problem.New(apierrors.ServerInstalling, "The egg cannot be changed while an install is pending or running.")
		case in.SkipInstall != nil && *in.SkipInstall != cur.SkipInstall && installOpen(cur):
			// The result of the install is read with the switch it was queued
			// with (installOutcome).
			return problem.New(apierrors.ServerInstalling, "The install script cannot be switched on or off while an install is pending or running.")
		}
		next, err := nextStartup(cur, newDef, eggChanged, in)
		if err != nil {
			return err
		}
		base, err := s.variableValues(ctx, tx, cur, oldDef)
		if err != nil {
			return err
		}
		values := newValueCheck()
		if eggChanged {
			if base, err = carryValues(values, oldDef, newDef, base, in.Variables); err != nil {
				return err
			}
		}
		merged, changed, err := mergeValues(values, newDef, base, in.Variables)
		if err != nil {
			return err
		}
		// Every final value must pass the rules (a required variable of the
		// new egg without a default ends up empty, as at create). A stored value
		// that this request leaves alone may be beyond the bound (S-07): it was
		// checked when it was stored.
		for _, decl := range newDef.Variables {
			value := merged[decl.EnvName]
			err := values.values.Check(decl.Rules, value)
			if err != nil && (eggChanged || value != base[decl.EnvName] || !errors.Is(err, format.ErrValueCost)) {
				values.refuse(decl.EnvName, varPointer(decl.EnvName), err)
			}
		}
		if err := values.err(); err != nil {
			return err
		}
		if _, open, err := s.openUpdate(ctx, tx, cur.ID); err != nil {
			return err
		} else if open {
			return problem.New(apierrors.ServerBusy, "A resource update of this server is still open; retry when it has finished.")
		}
		// SPEC-0002 D72: also without a reinstall, because the node could not
		// read the new generation of the spec.
		if err := s.requireEggOnServers(ctx, tx, []store.ServersOfEggForUpdateRow{{ID: cur.ID, NodeID: cur.NodeID}}, newDef); err != nil {
			return err
		}
		if in.Reinstall {
			if err := s.reinstallGate(ctx, tx, next); err != nil {
				return err
			}
		}
		r, err := s.Infra.NodeResources(ctx, tx, cur.NodeID)
		if err != nil {
			return err
		}
		if networkChange {
			node, err := s.Infra.GetNode(ctx, tx, cur.NodeID)
			if err != nil {
				return err
			}
			network, err := s.resolveNetwork(ctx, tx, node, want.Mode, want.Name)
			if err != nil {
				return err
			}
			if next, err = s.switchNetworkMode(ctx, tx, next, network); err != nil {
				return err
			}
		}
		if next, err = s.withPrimary(ctx, tx, next); err != nil {
			return err
		}
		if err := s.checkStartup(newDef, next, base, merged, changed, r); err != nil {
			return err
		}
		q := store.New(tx)
		if eggChanged {
			// The variable rows reference (server, egg): they go before the
			// egg changes and come back for the new egg.
			if err := q.DeleteServerVariables(ctx, cur.ID); err != nil {
				return dbErr("delete variables", err)
			}
		}
		if err := q.SetServerStartup(ctx, store.SetServerStartupParams{ID: cur.ID, EggID: &next.EggID, ImageLabel: &next.ImageLabel,
			CustomImage: next.CustomImage, StartupLabel: &next.StartupLabel}); err != nil {
			return dbErr("set startup", err)
		}
		lineChanged, skipChanged := !eqPtr(next.StartupCommand, cur.StartupCommand), next.SkipInstall != cur.SkipInstall
		if lineChanged || skipChanged {
			if err := q.SetServerStartupSettings(ctx, store.SetServerStartupSettingsParams{ID: cur.ID, StartupCommand: next.StartupCommand, SkipInstall: next.SkipInstall}); err != nil {
				return dbErr("set startup settings", err)
			}
		}
		write := changed
		if eggChanged {
			write = make([]string, 0, len(newDef.Variables))
			for _, decl := range newDef.Variables {
				write = append(write, decl.EnvName)
			}
		}
		for _, env := range write {
			if err := q.UpsertServerVariable(ctx, store.UpsertServerVariableParams{ServerID: cur.ID, EggID: next.EggID, EnvName: env, Value: merged[env]}); err != nil {
				return dbErr("set variable", err)
			}
		}
		// SPEC-0011 D15 (TASK-0106 negative case 2): the mounts that do not
		// fit the new egg leave the server; admin:server.startup names them.
		pruned := 0
		if eggChanged {
			if pruned, err = s.pruneMounts(ctx, tx, cur.ID, cur.NodeID, next.EggID); err != nil {
				return err
			}
		}
		gen, err := q.BumpGeneration(ctx, cur.ID)
		if err != nil {
			return dbErr("bump generation", err)
		}
		next.Generation, next.ConfigGeneration = gen.Generation, gen.ConfigGeneration
		out = AdminStartupResult{Generation: gen.ConfigGeneration, EggID: next.EggID, CustomImage: next.CustomImage, StartupLabel: next.StartupLabel,
			NetworkMode: next.NetworkMode, NetworkName: next.NetworkName, StartupCommand: next.StartupCommand, SkipInstall: next.SkipInstall}
		if next.CustomImage == nil {
			label := next.ImageLabel
			out.ImageLabel = &label
		}
		if in.Reinstall {
			cmdID := ids.New(ids.Command)
			now := s.Clock.Now()
			if err := s.queueInstall(ctx, tx, cmdID, next, ActionReinstall, now.Add(ReinstallExpiry), now); err != nil {
				return err
			}
			out.ReinstallCommandID = &cmdID
		}
		// SPEC-0008 D3: the names of the changed startup fields, never the
		// variable values; a reinstall with it is server:reinstall (D56).
		changedFields := activity.Changed(activity.Field("egg_id", eggChanged), activity.Field("image_label", next.ImageLabel != cur.ImageLabel),
			activity.Field("custom_image", !eqPtr(next.CustomImage, cur.CustomImage)), activity.Field("startup_label", next.StartupLabel != cur.StartupLabel),
			activity.Field("variables", len(changed) > 0), activity.Field("mounts", pruned > 0),
			activity.Field("network_mode", modeChange), activity.Field("network_name", nameChange), // SPEC-0013 D30(1)
			activity.Field("startup_command", lineChanged), activity.Field("skip_install", skipChanged))
		if len(changedFields) > 0 {
			p, err := activity.Properties(genactivity.AdminServerStartupProperties{Changed: changedFields})
			if err != nil {
				return err
			}
			if err := s.recordAdmin(ctx, tx, subj, cur.ID, genactivity.AdminServerStartup, p, serverSubject(cur.ID)); err != nil {
				return err
			}
		}
		if in.Reinstall {
			if err := s.recordServer(ctx, tx, subj, cur, genactivity.ServerReinstall, map[string]any{"command_id": *out.ReinstallCommandID}); err != nil {
				return err
			}
		}
		return s.runBeforeCommit(ctx, tx)
	})
	return out, err
}

// requestedSwitch is the network that ref gets with in (SPEC-0017 D4): custom
// needs a name, which no other mode has.
func requestedSwitch(ref Server, in AdminStartupInput) (infra.DefaultNetwork, error) {
	want := infra.DefaultNetwork{Mode: ref.NetworkMode, Name: deref(ref.NetworkName)}
	if in.NetworkMode != nil {
		want = infra.DefaultNetwork{Mode: *in.NetworkMode}
	}
	if in.NetworkName != nil {
		want.Name = *in.NetworkName
	}
	if (want.Mode == NetworkCustom) != (want.Name != "") {
		return want, problem.Validation(problem.Field("/network_name", apierrors.ValidationFailed))
	}
	return want, nil
}

// offlineForEggChange: the egg changes only while no container can run —
// the stored state is offline or unknown (the node's last Hello did not
// list the server, or it never reported it), or the server was never
// provisioned. A node that went offline keeps its last stored state.
func offlineForEggChange(srv Server) bool {
	return srv.RuntimeState == "offline" || srv.RuntimeState == StateUnknown || srv.Provisioning != ProvisioningReady
}

// nextStartup applies the egg, image and startup members to cur under def
// (the new egg on an egg change): a label must be one of the egg's labels
// (422); after an egg change a label the new egg lacks falls back to its
// first one, and the server's own startup line, written for the old egg, is
// cleared unless the same request sets one. def must allow a line in the
// request; a kept one passed before. One that def's argv mode gives no effect,
// which only a panel before TASK-0535 leaves behind, is cleared too.
func nextStartup(cur Server, def format.Definition, eggChanged bool, in AdminStartupInput) (Server, error) {
	next := cur
	if eggChanged {
		next.EggID = *in.EggID
		next.ImageLabel = imageOf(def, cur.ImageLabel).Label
		next.StartupLabel = startupOf(def, cur.StartupLabel).Label
	}
	if eggChanged || !def.Shell() {
		next.StartupCommand = nil
	}
	if in.SkipInstall != nil {
		next.SkipInstall = *in.SkipInstall
	}
	var fields []problem.FieldError
	if in.StartupCommandSet {
		next.StartupCommand = in.StartupCommand
		fields = checkStartupCommand(def, in.StartupCommand)
	}
	if in.ImageLabel != nil {
		if !slices.ContainsFunc(def.Images, func(im format.Image) bool { return im.Label == *in.ImageLabel }) {
			fields = append(fields, problem.Field("/image_label", apierrors.ValidationFailed))
		}
		next.ImageLabel, next.CustomImage = *in.ImageLabel, nil
	}
	if in.CustomImage != nil {
		if !format.ValidImageRef(*in.CustomImage) {
			fields = append(fields, problem.Field("/custom_image", apierrors.ValidationFailed))
		}
		next.CustomImage = in.CustomImage
	}
	if in.StartupLabel != nil {
		if !slices.ContainsFunc(def.Startup, func(c format.StartupCommand) bool { return c.Label == *in.StartupLabel }) {
			fields = append(fields, problem.Field("/startup_label", apierrors.ValidationFailed))
		}
		next.StartupLabel = *in.StartupLabel
	}
	if len(fields) > 0 {
		return Server{}, problem.Validation(fields...)
	}
	return next, nil
}

// carryValues keeps a value per env name when it is valid under the new
// egg's rules, else the new egg's default (D26). A value that is too costly to
// check is not dropped (S-07): the change is refused unless it gives the
// variable another value.
func carryValues(values *valueCheck, oldDef, newDef format.Definition, old map[string]string, req map[string]secret.Secret) (map[string]string, error) {
	out := make(map[string]string, len(newDef.Variables))
	for _, decl := range newDef.Variables {
		out[decl.EnvName] = decl.Default
		if _, ok := oldDef.Variable(decl.EnvName); !ok {
			continue
		}
		v, ok := old[decl.EnvName]
		if !ok {
			continue
		}
		err := values.values.Check(decl.Rules, v)
		if err == nil {
			out[decl.EnvName] = v
		} else if _, given := req[decl.EnvName]; !given && errors.Is(err, format.ErrValueCost) {
			values.refuse(decl.EnvName, varPointer(decl.EnvName), err)
		}
	}
	return out, values.err()
}

// RenderChecks reports how often the shared create-path validator ran (a
// test seam: AC-48 asserts that startup changes use it).
func (s *Service) RenderChecks() int64 { return s.renderChecks.Load() }
