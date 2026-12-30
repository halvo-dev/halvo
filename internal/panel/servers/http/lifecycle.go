package http

import (
	"encoding/json"
	"net/http"
	"regexp"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Server lifecycle operations (SPEC-0005 § Behavior 5 and 6, D22, D24–D32,
// D53). Admin operations check their admin.* key before the body is read;
// the client operations check that the server is visible and their permission
// (clientFirst), and the startup update for image_label server.startup.image
// before any field is read (S-01). Every mutation answers its narrow result,
// never a variable value (D53).

// Body limits of the startup variables (SPEC-0002 § Limits).
const (
	maxVariables     = 64
	maxVariableBytes = 4096
	maxAdminQuery    = 128
	maxLabelRunes    = 64
	maxImageRefBytes = 255
)

var envNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)

// adminFirst checks an admin.* key before anything of the request is read:
// the subject must hold it on at least one node (SPEC-0010 D27); the
// service decides the server's or node's own node (404 for another node).
func (h *Handlers) adminFirst(w http.ResponseWriter, r *http.Request, p permissions.Permission) bool {
	if _, err := nodescope.Scope(r.Context(), h.authz, authz.SubjectFrom(r.Context()), p); err != nil {
		problem.Write(w, r, h.logger, forbidden(err))
		return false
	}
	return true
}

// clientFirst is adminFirst for one server of a client: the subject sees it and
// holds one of anyOf there. The service decides again, also about the values.
func (h *Handlers) clientFirst(w http.ResponseWriter, r *http.Request, serverID string, anyOf ...permissions.Permission) bool {
	if err := h.svc.Admit(r.Context(), authz.SubjectFrom(r.Context()), serverID, anyOf...); err != nil {
		problem.Write(w, r, h.logger, err)
		return false
	}
	return true
}

// optionalString reads an optional string member; a present non-string is
// a field error.
func optionalString(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string) *string {
	if _, present := obj[name]; !present {
		return nil
	}
	s, ok := f.String(prefix, obj, name, false)
	if !ok {
		return nil
	}
	return &s
}

func optionalLabel(f *jsonbody.Fields, obj jsonbody.Object, name string) *string {
	l := optionalString(f, "", obj, name)
	if l != nil {
		if n := utf8.RuneCountInString(*l); n < 1 || n > maxLabelRunes {
			f.Add("/"+name, apierrors.ValidationFailed)
		}
	}
	return l
}

// parseName reads the optional name and description members of details
// and settings.
func parseNameDescription(f *jsonbody.Fields, obj jsonbody.Object) (name, description *string) {
	if name = optionalString(f, "", obj, "name"); name != nil && !servers.ValidName(*name) {
		f.Add("/name", apierrors.ValidationFailed)
	}
	if description = optionalString(f, "", obj, "description"); description != nil && !servers.ValidDescription(*description) {
		f.Add("/description", apierrors.ValidationFailed)
	}
	return name, description
}

// ParseServerDetails reads a ServerDetailsUpdate strictly (at least one
// member, 422 at /).
func ParseServerDetails(obj jsonbody.Object) (servers.DetailsInput, error) {
	var f jsonbody.Fields
	var in servers.DetailsInput
	f.Only("", obj, "name", "description", "external_id", "owner_id", "crash_policy", "crash_overrides", "oom_killer", "timezone", "autostart")
	if len(obj) == 0 {
		f.Add("/", apierrors.ValidationFailed)
	}
	_, policy := obj["crash_policy"]
	if policy {
		in.CrashPolicy = parseCrashPolicy(&f, obj)
	}
	if _, present := obj["crash_overrides"]; present {
		if in.CrashOverrides = parseCrashOverrides(&f, obj); policy {
			f.Add("/crash_overrides", apierrors.ValidationFailed) // exclusive with crash_policy
		}
	}
	in.OOMKiller, in.Autostart = optionalBool(&f, "", obj, "oom_killer"), optionalBool(&f, "", obj, "autostart")
	in.Timezone = parseTimezone(&f, obj)
	in.Name, in.Description = parseNameDescription(&f, obj)
	if v, present := obj["external_id"]; present {
		in.ExternalIDSet = true
		if v != nil {
			id, ok := v.(string)
			if !ok || !servers.ValidExternalID(id) {
				f.Add("/external_id", apierrors.ValidationFailed)
			}
			in.ExternalID = &id
		}
	}
	if owner := optionalString(&f, "", obj, "owner_id"); owner != nil {
		if !ids.Valid(ids.User, *owner) {
			f.Add("/owner_id", apierrors.ValidationFailed)
		}
		in.OwnerID = owner
	}
	return in, f.Err()
}

// ParseServerSettings reads a ServerSettingsUpdate strictly.
func ParseServerSettings(obj jsonbody.Object) (name, description *string, err error) {
	var f jsonbody.Fields
	f.Only("", obj, "name", "description")
	name, description = parseNameDescription(&f, obj)
	return name, description, f.Err()
}

// parseVariables reads a StartupVariableValues member: at most 64 entries
// of environment names to strings of at most 4096 bytes. The values become
// secret.Secret at once (S-13).
func parseVariables(f *jsonbody.Fields, obj jsonbody.Object) map[string]secret.Secret {
	if _, present := obj["variables"]; !present {
		return nil
	}
	vars, ok := f.Object("", obj, "variables")
	if !ok {
		return nil
	}
	if len(vars) > maxVariables {
		f.Add("/variables", apierrors.ValidationFailed)
		return nil
	}
	out := make(map[string]secret.Secret, len(vars))
	for env, v := range vars {
		ptr := jsonbody.Pointer("/variables", env)
		s, isString := v.(string)
		if !envNamePattern.MatchString(env) || !isString || len(s) > maxVariableBytes || !format.ValidValueText(s) {
			f.Add(ptr, apierrors.ValidationFailed)
			continue
		}
		out[env] = secret.New(s)
	}
	return out
}

// parseStartupCommand reads a server's own startup line (ServerStartupCommand);
// absent and null are nil. Its placeholders are checked against the egg.
func parseStartupCommand(f *jsonbody.Fields, obj jsonbody.Object) *string {
	if obj["startup_command"] == nil {
		return nil
	}
	line := optionalString(f, "", obj, "startup_command")
	if line != nil && !servers.ValidStartupCommand(*line) {
		f.Add("/startup_command", apierrors.ValidationFailed)
	}
	return line
}

// ParseAdminStartup reads an AdminStartupUpdate strictly.
func ParseAdminStartup(obj jsonbody.Object) (servers.AdminStartupInput, error) {
	var f jsonbody.Fields
	var in servers.AdminStartupInput
	f.Only("", obj, "expected_generation", "egg_id", "image_label", "custom_image", "startup_label", "variables", "reinstall", "network_mode",
		"network_name", "startup_command", "skip_install")
	if g, ok := f.Int("", obj, "expected_generation", 1, 1<<62); ok {
		in.ExpectedGeneration = g
	}
	if egg := optionalString(&f, "", obj, "egg_id"); egg != nil {
		if !ids.Valid(ids.Egg, *egg) {
			f.Add("/egg_id", apierrors.ValidationFailed)
		}
		in.EggID = egg
	}
	in.ImageLabel = optionalLabel(&f, obj, "image_label")
	in.StartupLabel = optionalLabel(&f, obj, "startup_label")
	if ref := optionalString(&f, "", obj, "custom_image"); ref != nil {
		if len(*ref) > maxImageRefBytes || !format.ValidImageRef(*ref) {
			f.Add("/custom_image", apierrors.ValidationFailed)
		}
		in.CustomImage = ref
	}
	if in.ImageLabel != nil && in.CustomImage != nil {
		f.Add("/custom_image", apierrors.ValidationFailed) // exclusive with image_label
	}
	in.Variables = parseVariables(&f, obj)
	if _, present := obj["reinstall"]; present {
		in.Reinstall = boolMember(&f, "", obj, "reinstall")
	}
	_, in.StartupCommandSet = obj["startup_command"]
	in.StartupCommand = parseStartupCommand(&f, obj)
	if _, present := obj["skip_install"]; present {
		skip := boolMember(&f, "", obj, "skip_install")
		in.SkipInstall = &skip
	}
	// SPEC-0013 D1, D3 (TASK-0123): absent keeps the mode. A network_name alone
	// is for a server that already is in custom mode, which the service knows.
	in.NetworkMode, in.NetworkName = parseNetwork(&f, obj)
	if in.NetworkMode != nil && (*in.NetworkMode == servers.NetworkCustom) != (in.NetworkName != nil) {
		f.Add("/network_name", apierrors.ValidationFailed)
	}
	return in, f.Err()
}

// parseNetwork reads network_mode and network_name; nil: absent. Whether the
// operator of the node allows them is for the service to check (S-15).
func parseNetwork(f *jsonbody.Fields, obj jsonbody.Object) (mode, name *string) {
	if mode = optionalString(f, "", obj, "network_mode"); mode != nil && !openapi.NetworkMode(*mode).Valid() {
		f.Add("/network_mode", apierrors.ValidationFailed)
	}
	if name = optionalString(f, "", obj, "network_name"); name != nil && !infra.ValidCustomNetworkName(*name) {
		f.Add("/network_name", apierrors.ValidationFailed)
	}
	return mode, name
}

// ParseClientStartup reads a ServerStartupUpdate strictly.
func ParseClientStartup(obj jsonbody.Object) (servers.ClientStartupInput, error) {
	var f jsonbody.Fields
	var in servers.ClientStartupInput
	f.Only("", obj, "variables", "image_label")
	in.ImageLabel = optionalLabel(&f, obj, "image_label")
	in.Variables = parseVariables(&f, obj)
	return in, f.Err()
}

// ParseFlag reads a body of exactly one required boolean member
// (SuspensionRequest, InstallStateRequest).
func ParseFlag(obj jsonbody.Object, name string) (bool, error) {
	var f jsonbody.Fields
	f.Only("", obj, name)
	if _, present := obj[name]; !present {
		f.Add("/"+name, apierrors.ValidationFailed)
		return false, f.Err()
	}
	v := boolMember(&f, "", obj, name)
	return v, f.Err()
}

// ListAdminServers implements GET /api/application/servers (D22).
func (h *Handlers) ListAdminServers(w http.ResponseWriter, r *http.Request, params openapi.ListAdminServersParams) {
	if !h.adminFirst(w, r, permissions.AdminServersRead) {
		return
	}
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Server)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	filter := servers.AdminListFilter{After: after, Limit: limit}
	var f jsonbody.Fields
	if q := params.Query; q != nil {
		if n := utf8.RuneCountInString(*q); n < 1 || n > maxAdminQuery || !utf8.ValidString(*q) {
			f.Add("/query", apierrors.ValidationFailed)
		}
		filter.Query = *q
	}
	if n := params.NodeId; n != nil {
		if !ids.Valid(ids.Node, *n) {
			f.Add("/node_id", apierrors.ValidationFailed)
		}
		filter.NodeID = n
	}
	if o := params.OwnerId; o != nil {
		if !ids.Valid(ids.User, *o) {
			f.Add("/owner_id", apierrors.ValidationFailed)
		}
		filter.OwnerID = o
	}
	if e := params.EggId; e != nil {
		if !ids.Valid(ids.Egg, *e) {
			f.Add("/egg_id", apierrors.ValidationFailed)
		}
		filter.EggID = e
	}
	if st := params.State; st != nil {
		if !st.Valid() {
			f.Add("/state", apierrors.ValidationFailed)
		}
		state := string(*st)
		filter.State = &state
	}
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	list, next, err := h.svc.ListAdmin(r.Context(), authz.SubjectFrom(r.Context()), filter)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.AdminServerList{Data: make([]openapi.AdminServerListItem, 0, len(list))}
	for _, it := range list {
		item := openapi.AdminServerListItem{Id: it.ID, Name: it.Name, NodeId: it.NodeID, OwnerId: it.OwnerID, ExternalId: it.ExternalID,
			RuntimeState: openapi.AdminServerListItemRuntimeState(it.RuntimeState), Suspended: it.Suspended,
			EffectiveIconUpdatedAt: utc(it.EffectiveIconUpdatedAt)}
		if it.DeletionState != nil {
			st := openapi.DeletionState(*it.DeletionState)
			item.DeletionState = &st
		}
		if it.PrimaryAllocation != nil {
			item.PrimaryAllocation = AllocationRefJSON(*it.PrimaryAllocation)
		}
		out.Data = append(out.Data, item)
	}
	if next != "" {
		out.NextCursor = page.Cursor(next)
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// UpdateServerDetails implements PATCH /api/application/servers/{server_id}/details.
func (h *Handlers) UpdateServerDetails(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.adminFirst(w, r, permissions.AdminServersDetails) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseServerDetails(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.UpdateDetails(r.Context(), authz.SubjectFrom(r.Context()), serverID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, detailsResultJSON(res))
}

// UpdateAdminServerStartup implements PATCH /api/application/servers/{server_id}/startup.
func (h *Handlers) UpdateAdminServerStartup(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.adminFirst(w, r, permissions.AdminServersStartup) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseAdminStartup(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.UpdateAdminStartup(r.Context(), authz.SubjectFrom(r.Context()), serverID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	mode := openapi.NetworkMode(res.NetworkMode)
	jsonbody.Write(w, http.StatusOK, startupUpdateResultJSON{StartupUpdateResult: openapi.StartupUpdateResult{Generation: int(res.Generation), EggId: res.EggID,
		ImageLabel: res.ImageLabel, CustomImage: res.CustomImage, StartupLabel: res.StartupLabel, ReinstallCommandId: res.ReinstallCommandID,
		NetworkMode: &mode, SkipInstall: &res.SkipInstall}, StartupCommand: res.StartupCommand, NetworkName: res.NetworkName})
}

// startupUpdateResultJSON sends startup_command also as null, the egg's line,
// and network_name, which only the mode custom has.
type startupUpdateResultJSON struct {
	openapi.StartupUpdateResult
	StartupCommand *string `json:"startup_command"`
	NetworkName    *string `json:"network_name"`
}

// SetServerSuspension implements POST /api/application/servers/{server_id}/suspension.
func (h *Handlers) SetServerSuspension(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.adminFirst(w, r, permissions.AdminServersSuspend) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	suspended, err := ParseFlag(obj, "suspended")
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.SetSuspension(r.Context(), authz.SubjectFrom(r.Context()), serverID, suspended)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.SuspensionResult{Suspended: res.Suspended, Generation: int(res.Generation), StopCommandId: res.StopCommandID})
}

// SetServerInstallState implements POST /api/application/servers/{server_id}/install-state.
func (h *Handlers) SetServerInstallState(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.adminFirst(w, r, permissions.AdminServersReinstall) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	installed, err := ParseFlag(obj, "installed")
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.SetInstallState(r.Context(), authz.SubjectFrom(r.Context()), serverID, installed)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.InstallStateResult{InstallState: openapi.InstallState(res.State),
		InstallErrorType: servers.ErrorType(res.ErrorCode)})
}

// DeleteServer implements DELETE /api/application/servers/{server_id} (D32).
func (h *Handlers) DeleteServer(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, params openapi.DeleteServerParams) {
	if !h.adminFirst(w, r, permissions.AdminServersDelete) {
		return
	}
	if params.IdempotencyKey != nil && !validIdempotencyKey(*params.IdempotencyKey) {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/Idempotency-Key", apierrors.ValidationFailed)))
		return
	}
	force := params.Force != nil && *params.Force
	keep := params.KeepBackups == nil || *params.KeepBackups
	res, err := h.svc.DeleteServer(r.Context(), authz.SubjectFrom(r.Context()), serverID, force, params.IdempotencyKey,
		func(cmdID string) ([]byte, error) { return json.Marshal(openapi.CommandQueued{CommandId: cmdID}) }, keep)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write(append(res.Body, '\n'))
}

// StartupJSON renders a ServerStartup; hidden variables are not in v (D27).
func StartupJSON(v servers.StartupView) openapi.ServerStartup {
	out := openapi.ServerStartup{ImageLabel: v.ImageLabel, CustomImage: v.CustomImage, Images: []openapi.StartupImage{},
		StartupArgv: append([]string{}, v.StartupArgv...), StartupLabel: v.StartupLabel, Variables: []openapi.StartupVariable{}}
	for _, l := range v.Images {
		out.Images = append(out.Images, openapi.StartupImage{Label: l})
	}
	for _, x := range v.Variables {
		out.Variables = append(out.Variables, openapi.StartupVariable{EnvName: x.EnvName, Name: x.Name, Description: x.Description,
			Value: x.Value, UserAccess: openapi.StartupVariableUserAccess(x.UserAccess), Rules: rulesJSON(x.Rules)})
	}
	return out
}

func intPtr(p *int64) *int {
	if p == nil {
		return nil
	}
	v := int(*p)
	return &v
}

func rulesJSON(r format.Rules) openapi.EggVariableRules {
	out := openapi.EggVariableRules{Type: openapi.EggVariableRulesType(r.Type), Required: r.Required,
		MinLength: intPtr(r.MinLength), MaxLength: intPtr(r.MaxLength), Minimum: intPtr(r.Minimum), Maximum: intPtr(r.Maximum),
		TrueValue: r.TrueValue, FalseValue: r.FalseValue, Patterns: append([]string{}, r.Patterns...), Values: append([]string{}, r.Values...)}
	return out
}

// GetServerStartup implements GET /api/client/servers/{server_id}/startup.
func (h *Handlers) GetServerStartup(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	v, err := h.svc.GetStartup(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, StartupJSON(v))
}

// UpdateServerStartup implements PATCH /api/client/servers/{server_id}/startup:
// the permissions (image_label needs server.startup.image) are checked
// before any field of the body is read (S-01, D27).
func (h *Handlers) UpdateServerStartup(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.clientFirst(w, r, serverID, permissions.ServerStartupUpdate) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	subj := authz.SubjectFrom(r.Context())
	_, image := obj["image_label"]
	if err := h.svc.AdmitClientStartup(r.Context(), subj, serverID, image); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseClientStartup(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.UpdateClientStartup(r.Context(), subj, serverID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.ClientStartupUpdateResult{Generation: int(res.Generation), ImageLabel: res.ImageLabel})
}

// UpdateServerSettings implements PATCH /api/client/servers/{server_id}/settings.
func (h *Handlers) UpdateServerSettings(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.clientFirst(w, r, serverID, permissions.ServerSettingsRename) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	name, description, err := ParseServerSettings(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.UpdateSettings(r.Context(), authz.SubjectFrom(r.Context()), serverID, name, description)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.ServerSettingsResult{Name: res.Name, Description: res.Description})
}

// UpdateServerDescription changes the description under the dedicated grant.
func (h *Handlers) UpdateServerDescription(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.clientFirst(w, r, serverID, permissions.ServerSettingsDescription) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var fields jsonbody.Fields
	fields.Only("", obj, "description")
	description, ok := fields.String("", obj, "description", true)
	if ok && !servers.ValidDescription(description) {
		fields.Add("/description", apierrors.ValidationFailed)
	}
	if err := fields.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	result, err := h.svc.UpdateDescription(r.Context(), authz.SubjectFrom(r.Context()), serverID, description)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.ServerSettingsResult{Name: result.Name, Description: result.Description})
}

// ReinstallClientServer implements POST /api/client/servers/{server_id}/reinstall.
func (h *Handlers) ReinstallClientServer(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	cmdID, err := h.svc.ClientReinstall(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusAccepted, openapi.CommandQueued{CommandId: cmdID})
}
