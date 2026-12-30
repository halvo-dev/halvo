// Package http holds the servers module's REST handlers.
package http

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Handlers implements the server operations of the generated ServerInterface.
type Handlers struct {
	svc    *servers.Service
	authz  *authz.Authorizer
	logger *slog.Logger
	// notify serves the SPEC-0013 notifications and banners (TASK-0123).
	notify Notifications
	// avatars returns the addresses of the pictures a viewer may see in the
	// lists of one server (avatars.Service, SPEC-0009 D102); nil shows none.
	avatars func(ctx context.Context, viewer authz.Subject, serverID string, userIDs []string) (map[string]string, error)
}

// SetAvatars wires the pictures of the subusers.
func (h *Handlers) SetAvatars(addresses func(ctx context.Context, viewer authz.Subject, serverID string, userIDs []string) (map[string]string, error)) {
	h.avatars = addresses
}

// New returns the server handlers.
func New(svc *servers.Service, az *authz.Authorizer, logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{svc: svc, authz: az, logger: logger}
}

// ServerJSON is a Server as the API sends it: the optional SPEC-0002
// properties are always present (D30), install_error_type also as null.
type ServerJSON struct {
	openapi.Server
	InstallErrorType *string `json:"install_error_type"`
	// The nullable SPEC-0004 members, rendered also when null: the panel
	// always sends them (TASK-0033).
	PendingResourceUpdate *openapi.PendingResourceUpdate `json:"pending_resource_update"`
	StorageMigration      *openapi.MigrationStatus       `json:"storage_migration"`
	LastExit              *openapi.ServerExit            `json:"last_exit"`
	EffectiveStartup      *openapi.EffectiveStartup      `json:"effective_startup"`
	Resources             *openapi.ServerResources       `json:"resources"`
	// SPEC-0005 (TASK-0043): always sent, also as null.
	PrimaryAllocation *openapi.AllocationRef `json:"primary_allocation"`
	// SPEC-0005 (TASK-0047): the caller's own membership, also as null (D52).
	SubuserID *string `json:"subuser_id"`
	// SPEC-0014 D37 (TASK-0136): always sent, also as null.
	LastCrash     *openapi.ServerCrash   `json:"last_crash"`
	IoWeightState *openapi.IoWeightState `json:"io_weight_state"`
	// TASK-0571: always sent, also as null.
	IconUpdatedAt          *time.Time `json:"icon_updated_at"`
	EffectiveIconUpdatedAt *time.Time `json:"effective_icon_updated_at"`
	// TASK-0653: null when no start waits, absent when the node of the server
	// does not report it.
	PendingStart any `json:"pending_start,omitempty"`
}

// ServerListJSON is a ServerList of ServerJSON.
type ServerListJSON struct {
	Data       []ServerJSON `json:"data"`
	NextCursor *string      `json:"next_cursor"`
}

// JSON renders a server as the API shows it. It never contains a variable
// value or an install log line (AC-21).
func JSON(s servers.Server) ServerJSON {
	out := openapi.Server{
		Id: s.ID, Name: s.Name, NodeId: s.NodeID, OwnerId: s.OwnerID, Egg: openapi.Egg(s.Egg),
		Limits:                openapi.ServerLimits{MemoryMib: int(s.Limits.MemoryMiB), CpuPercent: int(s.Limits.CPUPercent), DiskMib: int(s.Limits.DiskMiB), SwapMib: new(int(s.Limits.SwapMiB))},
		Provisioning:          openapi.ServerProvisioning(s.Provisioning),
		ProvisioningErrorType: servers.ErrorType(s.ProvisioningErrorCode),
		RuntimeState:          openapi.ServerRuntimeState(s.RuntimeState),
		NodeOnline:            s.NodeOnline,
		CreatedAt:             s.CreatedAt.UTC(),
	}
	out.NetworkMode = networkModeJSON(s.NetworkMode) // SPEC-0013 D1 (TASK-0123)
	eggID, image, startup, port := s.EggID, s.ImageLabel, s.StartupLabel, int(s.ContainerPort)
	state := openapi.InstallState(s.InstallState)
	out.EggId, out.ImageLabel, out.StartupLabel, out.ContainerPort, out.InstallState = &eggID, &image, &startup, &port, &state
	if s.NodeLastSeenAt != nil {
		t := s.NodeLastSeenAt.UTC()
		out.NodeLastSeenAt = &t
	}
	if c := s.LastCommand; c != nil {
		lc := &openapi.LastCommand{
			Id: c.ID, Action: openapi.LastCommandAction(c.Action), Status: openapi.LastCommandStatus(c.Status),
			ErrorType: servers.ErrorType(c.ErrorCode), CreatedAt: c.CreatedAt.UTC(),
		}
		if c.CompletedAt != nil {
			t := c.CompletedAt.UTC()
			lc.CompletedAt = &t
		}
		out.LastCommand = lc
	}
	addResources(&out, s)
	pending, suspended := servers.ConfigPendingRestart(s), s.SuspendedAt != nil
	out.ConfigPendingRestart, out.Suspended = &pending, &suspended
	if p := s.Extra.PrimaryAllocation(); p != nil {
		out.PrimaryAllocation = AllocationRefJSON(*p)
	}
	// SPEC-0005 D22, D43: how the caller reaches the server and its grant
	// set; the SPA derives server rights from it, never from owner_id.
	access := openapi.ServerAccess(s.Access)
	perms := make([]openapi.Permission, 0, len(s.EffectivePermissions))
	for _, p := range s.EffectivePermissions {
		perms = append(perms, openapi.Permission(p))
	}
	out.Access, out.EffectivePermissions = &access, &perms
	// SPEC-0005 (TASK-0048): always sent (D24).
	desc := s.Description
	out.Description = &desc
	// SPEC-0011 D1, D29 (TASK-0105): always sent.
	transferring := s.Transferring
	out.Transferring = &transferring
	addRuntime(&out, s)
	// SPEC-0014 D70 (TASK-0183): always sent.
	maintenance := s.NodeMaintenance
	out.NodeMaintenance = &maintenance
	return ServerJSON{Server: out, InstallErrorType: servers.ErrorType(s.InstallErrorCode),
		PendingResourceUpdate: out.PendingResourceUpdate, StorageMigration: out.StorageMigration,
		LastExit: out.LastExit, EffectiveStartup: out.EffectiveStartup, Resources: out.Resources,
		PrimaryAllocation: out.PrimaryAllocation, SubuserID: s.SubuserID,
		LastCrash: out.LastCrash, IoWeightState: out.IoWeightState,
		IconUpdatedAt: utc(s.IconUpdatedAt), EffectiveIconUpdatedAt: utc(s.EffectiveIconUpdatedAt), PendingStart: pendingStart(s)}
}

// pendingStart is Server.pending_start: nil leaves it out, a nil
// *openapi.ServerPendingStart is null.
func pendingStart(s servers.Server) any {
	if !s.ReportsPendingStart {
		return nil
	}
	p := s.Runtime.PendingStart
	if p == nil {
		return (*openapi.ServerPendingStart)(nil)
	}
	return &openapi.ServerPendingStart{Reason: openapi.ServerPendingStartReason(p.Reason), NextAttemptAt: utc(p.At)}
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// addRuntime fills the SPEC-0014 runtime properties (D1, D2, D23, D37, D56;
// TASK-0136), always sent.
func addRuntime(out *openapi.Server, s servers.Server) {
	rt := s.Runtime
	oomKiller := s.Lifecycle.OOMKiller // SPEC-0017 D1 (TASK-0535)
	out.OomKiller = &oomKiller
	locked, detached, outdated := rt.CrashLocked, rt.ConsoleDetached, s.NodeOutdated
	out.CrashLocked, out.ConsoleDetached, out.NodeOutdated = &locked, &detached, &outdated
	if c := rt.LastCrash; c != nil {
		out.LastCrash = &openapi.ServerCrash{At: c.At.UTC(), ExitCode: int(c.ExitCode), Oom: c.OOM, Decision: openapi.ServerCrashDecision(c.Decision)}
	}
	if rt.IOWeightState != "" {
		st := openapi.IoWeightState(rt.IOWeightState)
		out.IoWeightState = &st
	}
}

// parsePortRange reads the DeployPortRange name of obj: start ≤ end.
func parsePortRange(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string) (servers.PortRange, bool) {
	r, ok := f.Object(prefix, obj, name)
	if !ok {
		return servers.PortRange{}, false
	}
	p := prefix + "/" + name
	f.Only(p, r, "start", "end")
	lo, ok1 := f.Int(p, r, "start", 1024, 65535)
	hi, ok2 := f.Int(p, r, "end", 1024, 65535)
	if ok1 && ok2 && lo > hi {
		f.Add(p, apierrors.ValidationFailed)
	}
	return servers.PortRange{Start: int32(lo), End: int32(hi)}, ok1 && ok2 && lo <= hi //nolint:gosec // range-checked
}

// parseDeploy reads ServerCreateRequest.deploy (SPEC-0014 D21): 0–8
// distinct node tags, dedicated_ip and either port_range or port_ranges
// (SPEC-0017 D8), all optional.
func parseDeploy(f *jsonbody.Fields, obj jsonbody.Object) *servers.DeployInput {
	d, ok := f.Object("", obj, "deploy")
	if !ok {
		return nil
	}
	const p = "/deploy"
	f.Only(p, d, "tags", "dedicated_ip", "port_range", "port_ranges")
	out := &servers.DeployInput{Tags: []string{}}
	list, ok := d["tags"].([]any)
	if !ok {
		f.Add(p+"/tags", apierrors.ValidationFailed)
	} else {
		raw := make([]string, 0, len(list))
		for i, e := range list {
			t, ok := e.(string)
			if !ok {
				f.Add(p+"/tags/"+strconv.Itoa(i), apierrors.ValidationFailed)
				return nil
			}
			raw = append(raw, t)
		}
		tags, bad := infra.NormalizeTags(raw, infra.MaxDeployTags)
		switch {
		case bad >= 0:
			f.Add(p+"/tags/"+strconv.Itoa(bad), apierrors.ValidationFailed)
		case bad == -1:
			f.Add(p+"/tags", apierrors.ValidationFailed)
		default:
			out.Tags = tags
		}
	}
	if _, present := d["dedicated_ip"]; present {
		out.DedicatedIP = boolMember(f, p, d, "dedicated_ip")
	}
	if _, present := d["port_range"]; present {
		if r, ok := parsePortRange(f, p, d, "port_range"); ok {
			out.PortStart, out.PortEnd = &r.Start, &r.End
		}
	}
	if v, present := d["port_ranges"]; present {
		const pp = p + "/port_ranges"
		list, ok := v.([]any)
		if _, both := d["port_range"]; !ok || both || len(list) < 1 || len(list) > servers.MaxPortRanges {
			f.Add(pp, apierrors.ValidationFailed)
			return out
		}
		for i, e := range list {
			// The member reader names a member of an object, so the element is one.
			name := strconv.Itoa(i)
			if r, ok := parsePortRange(f, pp, jsonbody.Object{name: e}, name); ok {
				out.PortRanges = append(out.PortRanges, r)
			}
		}
	}
	return out
}

// ParseServerCreate reads a ServerCreateRequest strictly; every unknown
// member, wrong type and out-of-range value is a field error (S-01, E1).
// The egg/egg_id combinations follow D30.
func ParseServerCreate(obj jsonbody.Object) (servers.CreateInput, error) {
	var in servers.CreateInput
	var f jsonbody.Fields
	f.Only("", obj, "name", "node_id", "egg", "owner_id", "limits", "egg_id", "container_port", "image_label",
		"startup_label", "variables", "skip_install", "cpu", "jvm", "confirm_unlimited_cpu_contention",
		"allocations", "allocation_limit", "force_outgoing_ip", "description", "external_id", "backup_limit", "from_backup_id", "database_limit",
		"deploy", "start_on_completion", "container_settings", "startup_command", "oom_killer", "crash_overrides", "timezone", "autostart",
		"network_mode", "network_name")
	if _, present := obj["start_on_completion"]; present {
		in.StartOnCompletion = boolMember(&f, "", obj, "start_on_completion")
	}
	if _, present := obj["deploy"]; present {
		in.Deploy = parseDeploy(&f, obj)
	}
	if _, present := obj["backup_limit"]; present {
		value, _ := f.Int("", obj, "backup_limit", 0, 1000)
		in.BackupLimit = int(value)
	}
	// SPEC-0007 D18: absent means 0 (databases disabled); null is invalid.
	if _, present := obj["database_limit"]; present {
		value, _ := f.Int("", obj, "database_limit", 0, 100)
		in.DatabaseLimit = int(value)
	}
	if _, present := obj["from_backup_id"]; present {
		value, ok := f.String("", obj, "from_backup_id", true)
		if ok && !ids.Valid(ids.Backup, value) {
			f.Add("/from_backup_id", apierrors.ValidationFailed)
		}
		in.FromBackupID = &value
	}
	if name, ok := f.String("", obj, "name", true); ok {
		if n := utf8.RuneCountInString(name); n < 1 || n > 64 {
			f.Add("/name", apierrors.ValidationFailed)
		}
		in.Name = name
	}
	// SPEC-0014 D65: node_id is required unless deploy is given; the
	// service refuses both or neither (validation_failed).
	if _, present := obj["node_id"]; present {
		if node, ok := f.String("", obj, "node_id", true); ok {
			if !ids.Valid(ids.Node, node) {
				f.Add("/node_id", apierrors.ValidationFailed)
			}
			in.NodeID = node
		}
	} else if _, deploy := obj["deploy"]; !deploy {
		f.Add("/node_id", apierrors.ValidationFailed)
	}
	egg, eggOK := f.String("", obj, "egg", true)
	if eggOK {
		if egg != servers.EggTestServer && egg != servers.EggByID {
			f.Add("/egg", apierrors.ValidationFailed)
		}
		in.Egg = egg
	}
	_, hasEggID := obj["egg_id"]
	if hasEggID {
		if id, ok := f.String("", obj, "egg_id", false); ok {
			if !ids.Valid(ids.Egg, id) {
				f.Add("/egg_id", apierrors.ValidationFailed)
			}
			in.EggID = &id
		}
	}
	switch {
	case eggOK && egg == servers.EggByID && !hasEggID:
		f.Add("/egg_id", apierrors.ValidationFailed) // egg: egg_id requires egg_id
	case eggOK && egg == servers.EggTestServer && hasEggID:
		f.Add("/egg_id", apierrors.ValidationFailed) // the test egg takes no egg_id
	}
	if _, present := obj["owner_id"]; present {
		if owner, ok := f.String("", obj, "owner_id", false); ok {
			if !ids.Valid(ids.User, owner) {
				f.Add("/owner_id", apierrors.ValidationFailed)
			}
			in.OwnerID = &owner
		}
	}
	if limits, ok := f.Object("", obj, "limits"); ok {
		l, swap, pids := parseLimits(&f, limits)
		in.Limits.MemoryMiB, in.Limits.CPUPercent, in.Limits.DiskMiB = l.MemoryMiB, l.CPUPercent, l.DiskMiB
		in.Limits.UnlimitedDisk, in.Limits.UnlimitedCPU = l.UnlimitedDisk, l.UnlimitedCPU
		if swap != nil {
			in.Limits.SwapMiB = *swap
		}
		if pids != nil {
			in.Limits.Pids = *pids
		}
	}
	if _, present := obj["container_settings"]; present {
		in.Container = parseContainerSettings(&f, obj)
	}
	// SPEC-0004: read only after admin.servers.create (S-01, the handler
	// checks it before the body is read).
	in.CPU = servers.CPU{Mode: servers.CPUShared}
	if _, present := obj["cpu"]; present {
		in.CPU = parseCPU(&f, obj)
	}
	in.JVM = servers.DefaultJVM()
	if _, present := obj["jvm"]; present {
		in.JVM = parseJVM(&f, obj)
	}
	if _, present := obj["confirm_unlimited_cpu_contention"]; present {
		in.Confirm = boolMember(&f, "", obj, "confirm_unlimited_cpu_contention")
	}
	if _, present := obj["container_port"]; present {
		if p, ok := f.Int("", obj, "container_port", 1024, 65535); ok {
			port := int32(p) //nolint:gosec // range-checked
			in.ContainerPort = &port
		}
	}
	for _, name := range []string{"image_label", "startup_label"} {
		if _, present := obj[name]; !present {
			continue
		}
		if l, ok := f.String("", obj, name, false); ok {
			if n := utf8.RuneCountInString(l); n < 1 || n > 64 {
				f.Add("/"+name, apierrors.ValidationFailed)
			}
			if name == "image_label" {
				in.ImageLabel = &l
			} else {
				in.StartupLabel = &l
			}
		}
	}
	in.StartupCommand = parseStartupCommand(&f, obj)
	// Without a mode the server gets the default network of its node.
	mode, network := parseNetwork(&f, obj)
	if (mode != nil && *mode == servers.NetworkCustom) != (network != nil) {
		f.Add("/network_name", apierrors.ValidationFailed)
	}
	if mode != nil {
		in.NetworkMode = *mode
	}
	if network != nil {
		in.NetworkName = *network
	}
	in.OOMKiller, in.Autostart = optionalBool(&f, "", obj, "oom_killer"), optionalBool(&f, "", obj, "autostart")
	in.Timezone = parseTimezone(&f, obj).Value
	if _, present := obj["crash_overrides"]; present {
		if o := parseCrashOverrides(&f, obj); o != nil {
			own := o.Apply(servers.CrashOverrides{})
			in.Crash = &own
		}
	}
	if v, present := obj["skip_install"]; present {
		b, ok := v.(bool)
		if !ok {
			f.Add("/skip_install", apierrors.ValidationFailed)
		}
		in.SkipInstall = b
	}
	if v, present := obj["variables"]; present {
		list, ok := v.([]any)
		if !ok || len(list) > 64 {
			f.Add("/variables", apierrors.ValidationFailed)
		}
		for i, e := range list {
			p := "/variables/" + strconv.Itoa(i)
			o, ok := e.(jsonbody.Object)
			if !ok {
				f.Add(p, apierrors.ValidationFailed)
				continue
			}
			f.Only(p, o, "env_name", "value")
			env, _ := f.String(p, o, "env_name", true)
			val, ok := f.String(p, o, "value", true)
			if ok && len(val) > 4096 {
				f.Add(p+"/value", apierrors.ValidationFailed)
			}
			in.Variables = append(in.Variables, servers.VariableInput{EnvName: env, Value: secret.New(val)})
		}
	}
	parseCreateNetwork(&f, obj, &in)
	// SPEC-0005 D24: description and external ID at create.
	if d := optionalString(&f, "", obj, "description"); d != nil {
		if !servers.ValidDescription(*d) {
			f.Add("/description", apierrors.ValidationFailed)
		}
		in.Description = *d
	}
	if v, present := obj["external_id"]; present && v != nil {
		id, ok := v.(string)
		if !ok || !servers.ValidExternalID(id) {
			f.Add("/external_id", apierrors.ValidationFailed)
		}
		in.ExternalID = &id
	}
	return in, f.Err()
}

func validIdempotencyKey(k string) bool {
	if len(k) < 1 || len(k) > 128 {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x20 || k[i] > 0x7e {
			return false
		}
	}
	return true
}

// CreateServer implements POST /api/application/servers.
func (h *Handlers) CreateServer(w http.ResponseWriter, r *http.Request, params openapi.CreateServerParams) {
	subj := authz.SubjectFrom(r.Context())
	if !h.adminFirst(w, r, permissions.AdminServersCreate) {
		return
	}
	if params.IdempotencyKey != nil && !validIdempotencyKey(*params.IdempotencyKey) {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/Idempotency-Key", apierrors.ValidationFailed)))
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if _, present := obj["from_backup_id"]; present {
		if !h.adminFirst(w, r, permissions.AdminBackupsManage) {
			return
		}
	}
	in, err := ParseServerCreate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.Create(r.Context(), subj, in, params.IdempotencyKey, func(s servers.Server) ([]byte, error) {
		return json.Marshal(JSON(s))
	})
	if err != nil {
		problem.Write(w, r, h.logger, err) // 409 /external_id (SPEC-0005 D24)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(append(res.Body, '\n'))
}

// maxServerSearch bounds the search parameter of ListServers (characters).
const maxServerSearch = 128

// ListServers implements GET /api/client/servers.
func (h *Handlers) ListServers(w http.ResponseWriter, r *http.Request, params openapi.ListServersParams) {
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Server)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	filter := servers.ListFilter{After: after, Limit: limit}
	var f jsonbody.Fields
	if o := params.Ownership; o != nil {
		if !o.Valid() {
			f.Add("/ownership", apierrors.ValidationFailed)
		}
		filter.Ownership = string(*o)
	}
	if q := params.Search; q != nil {
		if n := utf8.RuneCountInString(*q); n < 1 || n > maxServerSearch || !utf8.ValidString(*q) || strings.ContainsRune(*q, 0) {
			f.Add("/search", apierrors.ValidationFailed)
		}
		filter.Search = *q
	}
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	list, next, err := h.svc.List(r.Context(), authz.SubjectFrom(r.Context()), filter)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := ServerListJSON{Data: []ServerJSON{}}
	for _, s := range list {
		out.Data = append(out.Data, JSON(s))
	}
	if next != "" {
		out.NextCursor = page.Cursor(next)
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// GetServer implements GET /api/client/servers/{server_id}.
func (h *Handlers) GetServer(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	s, err := h.svc.Get(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, JSON(s))
}

// ParsePower reads a PowerRequest strictly.
func ParsePower(obj jsonbody.Object) (string, error) {
	var f jsonbody.Fields
	f.Only("", obj, "action")
	action, ok := f.String("", obj, "action", true)
	if ok {
		if _, known := servers.PowerPermission(action); !known {
			f.Add("/action", apierrors.ValidationFailed)
		}
	}
	return action, f.Err()
}

// PowerServer implements POST /api/client/servers/{server_id}/power; the
// service checks the permission of the requested action (by field), and one of
// them is needed before the body is read.
func (h *Handlers) PowerServer(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.clientFirst(w, r, serverID, permissions.ServerPowerStart, permissions.ServerPowerStop, permissions.ServerPowerRestart) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	action, err := ParsePower(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	cmdID, err := h.svc.Power(r.Context(), authz.SubjectFrom(r.Context()), serverID, action)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusAccepted, openapi.PowerAccepted{CommandId: cmdID})
}

// CreateConsoleToken implements POST /api/client/servers/{server_id}/console-token.
func (h *Handlers) CreateConsoleToken(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	tok, err := h.svc.IssueConsoleToken(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	// The only place the console token leaves secret.Secret: this response.
	jsonbody.Write(w, http.StatusOK, openapi.ConsoleToken{Token: tok.Token.Reveal(), ExpiresAt: tok.ExpiresAt.UTC(), SocketUrl: tok.SocketURL})
}

// GetAdminServer implements GET /api/application/servers/{server_id}
// (admin.servers.read): the only response with variable values (also
// hidden ones) and the install log tail (AC-21).
func (h *Handlers) GetAdminServer(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	v, err := h.svc.AdminServer(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, AdminJSON(v))
}

// AdminServerJSON is AdminServer with the always-present Server properties.
type AdminServerJSON struct {
	Server    ServerJSON                    `json:"server"`
	Variables []openapi.AdminServerVariable `json:"variables"`
	Install   InstallStatusJSON             `json:"install"`
	JVM       *openapi.ServerJvmSettings    `json:"jvm"`
	// SPEC-0005 (TASK-0043).
	Allocations     []openapi.ServerAllocation `json:"allocations"`
	AllocationLimit *int                       `json:"allocation_limit"`
	ForceOutgoingIP bool                       `json:"force_outgoing_ip"`
	Generation      int                        `json:"generation"`
	// SPEC-0013 D1 (TASK-0123); network_name is null outside the mode custom.
	NetworkMode *openapi.NetworkMode `json:"network_mode,omitempty"`
	NetworkName *string              `json:"network_name"`
	// SPEC-0005 (TASK-0048): always sent, also as null.
	ExternalID  *string                 `json:"external_id"`
	CustomImage *string                 `json:"custom_image"`
	Deletion    *openapi.ServerDeletion `json:"deletion"`
	// SPEC-0014 D1, D23 (TASK-0136).
	CrashPolicy *openapi.CrashPolicy `json:"crash_policy,omitempty"`
	IOWeight    *int                 `json:"io_weight,omitempty"`
	// TASK-0534: always sent; a missing member inherits the node default.
	ContainerSettings openapi.ServerContainerSettings `json:"container_settings"`
	// TASK-0535: always sent; a null startup_command is the egg's line.
	StartupCommand *string `json:"startup_command"`
	SkipInstall    bool    `json:"skip_install"`
	// SPEC-0017 D2: always sent; a null timezone is that of the node.
	Timezone           *string                     `json:"timezone"`
	Autostart          bool                        `json:"autostart"`
	CrashPolicySources *openapi.CrashPolicySources `json:"crash_policy_sources"`
}

// InstallStatusJSON is InstallStatus with its nullable members always
// present.
type InstallStatusJSON struct {
	State            openapi.InstallState `json:"state"`
	AttemptCommandID *string              `json:"attempt_command_id"`
	ErrorType        *string              `json:"error_type"`
	ExitCode         *int                 `json:"exit_code"`
	StartedAt        *time.Time           `json:"started_at"`
	FinishedAt       *time.Time           `json:"finished_at"`
	LogTail          []string             `json:"log_tail"`
	LogTruncated     bool                 `json:"log_truncated"`
}

// AdminJSON renders an AdminServer; the only place variable values leave
// secret.Secret.
func AdminJSON(v servers.AdminView) AdminServerJSON {
	jvm := JVMJSON(v.Server.JVM)
	out := AdminServerJSON{Server: JSON(v.Server), Variables: []openapi.AdminServerVariable{}, JVM: &jvm,
		Allocations: []openapi.ServerAllocation{}, ForceOutgoingIP: v.Server.ForceOutgoingIP, Generation: int(v.Server.ConfigGeneration),
		ExternalID: v.Server.ExternalID, CustomImage: v.Server.CustomImage, NetworkMode: networkModeJSON(v.Server.NetworkMode),
		NetworkName: v.Server.NetworkName}
	life, w := v.Server.Lifecycle, int(v.Server.IOWeight)
	out.ContainerSettings = containerJSON(v.Server.Container)
	out.StartupCommand, out.SkipInstall = v.Server.StartupCommand, v.Server.SkipInstall
	out.CrashPolicy, out.IOWeight = crashPolicyJSON(v.Server.CrashPolicy), &w
	out.Timezone, out.Autostart, out.CrashPolicySources = life.Timezone, life.Autostart, crashSourcesJSON(life.Crash)
	if st := v.Server.DeletionState; st != nil {
		out.Deletion = &openapi.ServerDeletion{State: openapi.DeletionState(*st), ErrorType: servers.ErrorType(v.Server.DeletionErrorCode)}
	}
	if x := v.Server.Extra; x != nil {
		out.Allocations = allocationsJSON(x.Allocations)
	}
	if l := v.Server.AllocationLimit; l != nil {
		n := int(*l)
		out.AllocationLimit = &n
	}
	for _, x := range v.Variables {
		out.Variables = append(out.Variables, openapi.AdminServerVariable{
			EnvName: x.EnvName, Name: x.Name, Value: x.Value.Reveal(), UserAccess: openapi.EggVariableAccess(x.UserAccess),
		})
	}
	in := v.Server.Install
	out.Install = InstallStatusJSON{
		State: openapi.InstallState(v.Server.InstallState), AttemptCommandID: in.CommandID,
		ErrorType: servers.ErrorType(v.Server.InstallErrorCode), LogTail: in.LogTail, LogTruncated: in.LogTruncated,
	}
	if out.Install.LogTail == nil {
		out.Install.LogTail = []string{}
	}
	if in.ExitCode != nil {
		c := int(*in.ExitCode)
		out.Install.ExitCode = &c
	}
	if in.StartedAt != nil {
		t := in.StartedAt.UTC()
		out.Install.StartedAt = &t
	}
	if in.FinishedAt != nil {
		t := in.FinishedAt.UTC()
		out.Install.FinishedAt = &t
	}
	return out
}

// ReinstallServer implements POST /api/application/servers/{server_id}/reinstall
// (admin.servers.reinstall).
func (h *Handlers) ReinstallServer(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	cmdID, err := h.svc.Reinstall(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusAccepted, openapi.CommandQueued{CommandId: cmdID})
}

// networkModeJSON is Server.network_mode (SPEC-0013 D1): bridge unless set.
func networkModeJSON(mode string) *openapi.NetworkMode {
	m := openapi.NetworkMode(mode)
	if !m.Valid() {
		m = openapi.NetworkModeBridge
	}
	return &m
}

// allocationKind is Allocation.kind / ServerAllocation.kind (SPEC-0013
// D31(1)).
func allocationKind(kind string) *openapi.AllocationKind {
	k := openapi.AllocationKindPort
	if kind == string(openapi.AllocationKindMacvlan) {
		k = openapi.AllocationKindMacvlan
	}
	return &k
}

// AllocationKindJSON is allocationKind for the node allocation list.
func AllocationKindJSON(kind string) *openapi.AllocationKind { return allocationKind(kind) }
