package application

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The updates change the fields that a request has. Every recorded request
// has all of them, so what upstream does without one is not known.

// UpdateServerDetails is A27.
func (h *Handler) UpdateServerDetails(ctx context.Context, call *core.Call) (core.Reply, error) {
	record, err := h.serverRecord(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	refs := h.references()
	change := servers.DetailsInput{}
	_, err = core.Decode(call, func(in compat.ServerDetailsRequest) []core.Invalid {
		change = servers.DetailsInput{Name: sent(in.Name), ExternalIDSet: in.ExternalID.Set, ExternalID: sent(in.ExternalID)}
		if in.Description.Set {
			change.Description = new(in.Description.Value) // null is empty
		}
		change.OwnerID = refs.id(ctx, identity.User, "user", in.User)
		return append(refs.unknown, invalidDetails(in.Name, in.Description, in.ExternalID)...)
	})
	if err := firstError(refs.err, err); err != nil {
		return core.Reply{}, err
	}
	if _, err := h.Servers.UpdateDetails(ctx, call.Subject, record.Server.ID, change); err != nil {
		return core.Reply{}, detailsRefused(err)
	}
	return h.server(ctx, call, record.Server.ID)
}

// invalidDetails checks what the parser of the native request checks.
func invalidDetails(name, description, externalID compat.Optional[string]) []core.Invalid {
	var out []core.Invalid
	if value, ok := name.Get(); ok && !servers.ValidName(value) {
		out = append(out, invalidFormat("name"))
	}
	if value, ok := description.Get(); ok && !servers.ValidDescription(value) {
		out = append(out, invalidFormat("description"))
	}
	if value, ok := externalID.Get(); ok && !servers.ValidExternalID(value) {
		out = append(out, invalidFormat("external_id"))
	}
	return out
}

// invalidFormat refuses a value that Halvo does not store.
func invalidFormat(field string) core.Invalid {
	return core.Invalid{Field: field, Rule: "regex", Detail: "The " + readable(field) + " format is invalid."}
}

// detailsRefused names the fields of a refusal. The native service answers an
// external ID that another server has with a conflict, upstream with the field.
func detailsRefused(err error) error {
	var p *problem.Error
	if errors.As(err, &p) && p.Code == apierrors.Conflict && slices.ContainsFunc(p.Fields, func(f problem.FieldError) bool { return f.Pointer == "/external_id" }) {
		return core.Refuse(takenValue("external_id"))
	}
	return core.RefuseField(err, serverFields)
}

// serverFields are the fields of a request for the pointers of a native
// refusal.
var serverFields = map[string]string{
	"/owner_id": "user", "/limits/memory_mib": "limits.memory", "/limits/cpu_percent": "limits.cpu", "/limits/unlimited/cpu": "limits.cpu",
	"/limits/disk_mib": "limits.disk", "/cpu/dedicated_cores": "limits.threads", "/io_weight": "limits.io",
	"/allocation_limit": "feature_limits.allocations", "/database_limit": "feature_limits.databases", "/backup_limit": "feature_limits.backups",
	"/primary_id": "allocation", "/add_ids": "add_allocations", "/remove_ids": "remove_allocations", "/startup_command": "startup", "/variables": "environment",
}

// UpdateServerBuild is A28.
func (h *Handler) UpdateServerBuild(ctx context.Context, call *core.Call) (core.Reply, error) {
	record, err := h.serverRecord(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	refs := h.references()
	var change servers.BuildChange
	fields := map[string]string{}
	_, err = core.Decode(call, func(in compat.ServerBuildRequest) []core.Invalid {
		var invalid []core.Invalid
		change, invalid = resourcesOf(in)
		change.PrimaryAllocation = refs.allocation(ctx, "allocation", record.Server.NodeID, in.Allocation)
		if !in.Limits.Set {
			for pointer, field := range serverFields {
				if flat, ok := strings.CutPrefix(field, "limits."); ok {
					fields[pointer] = flat
				}
			}
		}
		// What the server has already is no addition, and what it does not have
		// is no removal, so a repeated request is no error. The native service
		// decides it. A number that there is not is nothing to remove either.
		add, remove := in.AddAllocations.Value, in.RemoveAllocations.Value
		there := refs.allocations(ctx, record.Server.NodeID, slices.Concat(add, remove))
		refs.need("add_allocations", add, there)
		change.AddAllocations = listed("add_allocations", add, there, fields, "/add_ids/")
		change.RemoveAllocations = listed("remove_allocations", remove, there, fields, "/remove_ids/")
		return append(refs.unknown, invalid...)
	})
	if err := firstError(refs.err, err); err != nil {
		return core.Reply{}, err
	}
	err = h.whenIdle(ctx, call, func() error { return h.Servers.UpdateBuild(ctx, call.Subject, record.Server.ID, change) }, apierrors.ServerBusy)
	if err != nil {
		return core.Reply{}, buildRefused(err, fields)
	}
	return h.server(ctx, call, record.Server.ID)
}

// buildRefused names the fields of a refusal; own are more of them.
func buildRefused(err error, own map[string]string) error {
	if errors.Is(err, servers.ErrUnlimitedNotHeld) {
		return core.Fail(err, compat.ConditionUnlimitedNotHeld, compat.ErrorValues{})
	}
	for pointer, field := range serverFields {
		if _, ok := own[pointer]; !ok {
			own[pointer] = field
		}
	}
	return core.RefuseField(err, own)
}

// resourcesOf are the limits of a build request (D32). The members of limits
// win over the flat ones of the old form. Halvo stores no swap for these
// clients, so its value is accepted and has no effect.
func resourcesOf(in compat.ServerBuildRequest) (servers.BuildChange, []core.Invalid) {
	limits := in.Limits.Value
	out := servers.BuildChange{
		MemoryMiB: narrowed(either(limits.Memory, in.Memory)), CPUPercent: narrowed(either(limits.CPU, in.CPU)), DiskMiB: narrowed(either(limits.Disk, in.Disk)),
		IOWeight: narrowed(either(limits.IO, in.IO)), OOMKiller: oomKiller(in.OOMDisabled, in.OOMKiller),
	}
	var invalid []core.Invalid
	field, threads := "limits.threads", limits.Threads
	if !threads.Set {
		field, threads = "threads", in.Threads
	}
	if threads.Set {
		n, ok := coresOf(threads.Value)
		if !ok {
			invalid = append(invalid, invalidFormat(field))
		}
		out.DedicatedCores = &n
		if n > 0 && out.CPUPercent != nil && *out.CPUPercent == 0 {
			out.CPUPercent = nil // so many cores are the limit
		}
	}
	features := in.FeatureLimits.Value
	out.DatabaseLimit, out.BackupLimit = featureLimit(features.Databases), featureLimit(features.Backups)
	if features.Allocations.Set {
		out.AllocationLimit = servers.Override[int32]{Set: true, Value: narrowed(features.Allocations)}
	}
	return out, invalid
}

// either is a, or b if the request does not have a.
func either[T any](a, b compat.Optional[T]) compat.Optional[T] {
	if a.Set {
		return a
	}
	return b
}

// featureLimit is the limit of databases or backups that a request has. Halvo
// always has one, so null, which has no number, allows none.
func featureLimit(v compat.Optional[int64]) *int {
	if !v.Set {
		return nil
	}
	return new(int(narrow(v.Value)))
}

// oomKiller is the setting of a request; the dialects have opposite fields.
func oomKiller(disabled, killer compat.Optional[bool]) *bool {
	if off, ok := disabled.Get(); ok {
		return new(!off)
	}
	return sent(killer)
}

// coresOf counts the cores of a set as "0-3,6": the daemon chooses which ones a
// server gets for itself (threadsOf). An empty text is no set. A set has at most
// as many parts as there are cores (S-07).
func coresOf(set string) (n int32, ok bool) {
	if set == "" {
		return 0, true
	}
	if strings.Count(set, ",") > maxCore {
		return 0, false
	}
	cores := map[int]bool{}
	for part := range strings.SplitSeq(set, ",") {
		first, last, isRange := strings.Cut(part, "-")
		from, err := strconv.Atoi(first)
		to := from
		if err == nil && isRange {
			to, err = strconv.Atoi(last)
		}
		if err != nil || from < 0 || to < from || to > maxCore {
			return 0, false
		}
		for core := from; core <= to; core++ {
			cores[core] = true
		}
	}
	return int32(len(cores)), true //nolint:gosec // at most maxCore + 1
}

// maxCore is the highest number of a core in a set.
const maxCore = 1023

// UpdateServerStartup is A29.
func (h *Handler) UpdateServerStartup(ctx context.Context, call *core.Call) (core.Reply, error) {
	var id string
	// The input depends on the state of the server, so it is read again after a
	// change of somebody else.
	err := h.whenIdle(ctx, call, func() error {
		record, err := h.serverRecord(ctx, call)
		if err != nil {
			return err
		}
		id = record.Server.ID
		return h.updateStartup(ctx, call, record)
	}, apierrors.ServerBusy, apierrors.Conflict)
	if err != nil {
		return core.Reply{}, err
	}
	return h.server(ctx, call, id)
}

func (h *Handler) updateStartup(ctx context.Context, call *core.Call, record servers.AdminRecord) error {
	refs := h.references()
	change := servers.AdminStartupInput{ExpectedGeneration: record.Server.ConfigGeneration}
	_, err := core.Decode(call, func(in compat.ServerStartupRequest) []core.Invalid {
		change.EggID, change.SkipInstall = refs.id(ctx, identity.Egg, "egg", in.Egg), sent(in.SkipScripts)
		def, current := record.Definition, &record
		if change.EggID != nil && *change.EggID != record.Server.EggID {
			var err error
			def, err = h.Servers.ServerEgg(ctx, call.Subject, permissions.AdminServersStartup, *change.EggID)
			refs.fail(err)
			current = nil
		}
		if len(refs.unknown) > 0 || refs.err != nil {
			return refs.unknown
		}
		var invalid []core.Invalid
		if image, ok := in.Image.Get(); ok && (current == nil || image != current.Image) {
			change.ImageLabel, change.CustomImage = imageOf(def, image)
		}
		if line, ok := in.Startup.Get(); ok && (current == nil || line != strings.TrimSpace(startupLine(*current))) {
			label, own, ok := startupOf(def, line)
			if !ok {
				invalid = append(invalid, unknownValue("startup"))
			}
			change.StartupLabel, change.StartupCommandSet, change.StartupCommand = label, true, own
		}
		values, wrong := variablesOf(def, in.Environment.Value)
		change.Variables = make(map[string]secret.Secret, len(values))
		for _, v := range values {
			change.Variables[v.EnvName] = v.Value
		}
		return append(invalid, wrong...)
	})
	if err := firstError(refs.err, err); err != nil {
		return err
	}
	if _, err = h.Servers.UpdateAdminStartup(ctx, call.Subject, record.Server.ID, change); err != nil {
		return startupRefused(err)
	}
	return nil
}

// startupRefused names the fields of a refusal of the startup.
func startupRefused(err error) error {
	names := map[string]string{"/startup_command": "startup", "/startup_label": "startup", "/image_label": "image", "/custom_image": "image", "/egg_id": "egg", "/variables": "environment"}
	var p *problem.Error
	if errors.As(err, &p) {
		for _, f := range p.Fields {
			if env, ok := strings.CutPrefix(f.Pointer, "/variables/"); ok {
				names[f.Pointer] = "environment." + env
			}
		}
	}
	return core.RefuseField(err, names)
}

// imageOf finds the image of the egg with the reference that a client sent.
// Any other reference is a custom image.
func imageOf(def format.Definition, ref string) (label, custom *string) {
	for _, image := range def.Images {
		if image.Ref == ref {
			return &image.Label, nil
		}
	}
	return nil, &ref
}

// startupOf finds the command of the egg with the line that a client sent, in
// the notation of the answers. Any other line is one that only an egg in shell
// mode can have.
func startupOf(def format.Definition, line string) (label, own *string, ok bool) {
	native := importer.StartupLine(def, line)
	for _, command := range def.Startup {
		if strings.TrimSpace(export.StartupLine(def, command.Argv)) == line || def.Shell() && command.Argv[0] == native {
			return &command.Label, nil, true
		}
	}
	if !def.Shell() {
		return nil, nil, false
	}
	return nil, &native, true
}

// addedVariables are what the panels add to the environment of an answer
// (serverEnvironment). A client may send them back, but they are no variables.
var addedVariables = []string{"STARTUP", "P_SERVER_UUID", "P_SERVER_LOCATION", "P_SERVER_ALLOCATION_LIMIT"}

// variablesOf are the values of a request for the variables of the egg, in the
// order of their names.
func variablesOf(def format.Definition, environment map[string]any) ([]servers.VariableInput, []core.Invalid) {
	var out []servers.VariableInput
	var invalid []core.Invalid
	for _, name := range keys(environment) {
		variable, ok := def.Variable(name)
		switch {
		case !ok && slices.Contains(addedVariables, name):
			continue
		case !ok:
			invalid = append(invalid, unknownValue("environment."+name))
			continue
		}
		value, ok := variableText(variable.Rules, environment[name])
		if !ok || !format.ValidValueText(value) {
			invalid = append(invalid, core.Invalid{Field: "environment." + name, Rule: "string", Detail: "The environment." + name + " must be a string."})
			continue
		}
		out = append(out, servers.VariableInput{EnvName: name, Value: secret.New(value)})
	}
	return out, invalid
}

// variableText is the text of a JSON value for a variable with the rules.
func variableText(rules format.Rules, value any) (string, bool) {
	switch v := value.(type) {
	case nil:
		return "", true
	case string:
		return v, true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case bool:
		text, own := "0", rules.FalseValue
		if v {
			text, own = "1", rules.TrueValue
		}
		if own != nil {
			text = *own
		}
		return text, true
	}
	return "", false
}

// SuspendServer is A31.
func (h *Handler) SuspendServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	return core.Reply{}, h.suspend(ctx, call, true)
}

// UnsuspendServer is A32.
func (h *Handler) UnsuspendServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	return core.Reply{}, h.suspend(ctx, call, false)
}

func (h *Handler) suspend(ctx context.Context, call *core.Call, suspended bool) error {
	id, err := h.nativeID(ctx, call, identity.Server, "server")
	if err == nil {
		_, err = h.Servers.SetSuspension(ctx, call.Subject, id, suspended)
	}
	return err
}

// ReinstallServer is A33. Like upstream it answers before the script has run.
func (h *Handler) ReinstallServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Server, "server")
	if err != nil {
		return core.Reply{}, err
	}
	_, err = h.Servers.Reinstall(ctx, call.Subject, id)
	return core.Reply{}, err
}

// serverRecord is the server in the path, if the key may read it. A route with
// a body looks at the server first: otherwise the answer to a wrong body would
// tell that there is one.
func (h *Handler) serverRecord(ctx context.Context, call *core.Call) (servers.AdminRecord, error) {
	id, err := h.nativeID(ctx, call, identity.Server, "server")
	if err != nil {
		return servers.AdminRecord{}, err
	}
	records, err := h.Servers.AdminRecords(ctx, call.Subject, []string{id})
	if err != nil {
		return servers.AdminRecord{}, err
	}
	record, ok := records[id]
	if !ok {
		return servers.AdminRecord{}, errNotFound
	}
	return record, nil
}

// whenIdle repeats a write while the native service refuses it with one of the
// codes, for as long as a request waits for a job (D30). A billing module
// changes the build and the startup of a server right after each other, and
// the node has not confirmed the first change at once. Only a request that
// waits needs one of the places of its user.
func (h *Handler) whenIdle(ctx context.Context, call *core.Call, write func() error, codes ...apierrors.Code) error {
	err := write()
	if !slices.Contains(codes, problem.CodeOf(err)) {
		return err
	}
	done, full := h.Wait(ctx, call)
	if full != nil {
		return full
	}
	defer done()
	return h.again(ctx, err, write, codes...)
}

// again repeats a call that returned err, while it returns one of the codes. A
// caller that has a place to wait uses it.
func (h *Handler) again(ctx context.Context, err error, call func() error, codes ...apierrors.Code) error {
	tick := time.NewTicker(operationPoll)
	defer tick.Stop()
	for end := h.Clock.Now().Add(operationWait); slices.Contains(codes, problem.CodeOf(err)) && h.Clock.Now().Before(end); err = call() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
	return err
}

// references looks up the native IDs of the numbers in one request.
type references struct {
	identity *identity.Service
	infra    *infra.Service
	unknown  []core.Invalid
	err      error
}

func (h *Handler) references() *references {
	return &references{identity: h.Identity, infra: h.Infra}
}

func (r *references) fail(err error) { r.err = firstError(r.err, err) }

// id is the native ID of the number in a field, nil if the request has none.
func (r *references) id(ctx context.Context, kind identity.Kind, field string, number compat.Optional[int64]) *string {
	n, ok := number.Get()
	if !ok {
		return nil
	}
	return r.one(field, n, r.natives(ctx, kind, []int64{n}))
}

func (r *references) one(field string, number int64, there map[int64]string) *string {
	id, ok := there[number]
	if !ok {
		r.unknown = append(r.unknown, unknownNumber(field))
		return nil
	}
	return &id
}

// natives are the native IDs of those numbers that there are.
func (r *references) natives(ctx context.Context, kind identity.Kind, numbers []int64) map[int64]string {
	if len(numbers) == 0 {
		return nil
	}
	there, err := r.identity.NativeIDs(ctx, kind, numbers...)
	r.fail(err)
	return there
}

// allocation is id for an allocation of a node; see allocations.
func (r *references) allocation(ctx context.Context, field, nodeID string, number compat.Optional[int64]) *string {
	n, ok := number.Get()
	if !ok {
		return nil
	}
	return r.one(field, n, r.allocations(ctx, nodeID, []int64{n}))
}

// allocations are the native IDs of those numbers that are allocations of a
// node. One of another node is none that there is: another answer would tell
// what there is on a node that the creator of the key does not have.
func (r *references) allocations(ctx context.Context, nodeID string, numbers []int64) map[int64]string {
	there := r.natives(ctx, identity.Allocation, numbers)
	if len(there) == 0 {
		return nil
	}
	list, err := r.infra.GetAllocations(ctx, slices.Collect(maps.Values(there)))
	r.fail(err)
	onNode := make(map[string]bool, len(list))
	for _, a := range list {
		onNode[a.ID] = a.NodeID == nodeID
	}
	maps.DeleteFunc(there, func(_ int64, id string) bool { return !onNode[id] })
	return there
}

// need refuses the numbers in a list that there are not; there are those that
// natives or allocations found.
func (r *references) need(field string, numbers []int64, there map[int64]string) {
	for i, n := range numbers {
		if _, ok := there[n]; !ok {
			r.unknown = append(r.unknown, unknownNumber(field+"."+strconv.Itoa(i)))
		}
	}
}

// listed are the native IDs of the numbers in a list that there are, each
// once. names gets the field for the native pointer of each.
func listed(field string, numbers []int64, there map[int64]string, names map[string]string, pointer string) []string {
	var out []string
	done := map[int64]bool{}
	for i, n := range numbers {
		if id, ok := there[n]; ok && !done[n] {
			done[n] = true
			names[pointer+strconv.Itoa(len(out))] = field + "." + strconv.Itoa(i)
			out = append(out, id)
		}
	}
	return out
}
