package application

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// CreateServer is A30. The native service chooses the node of a deployment and
// counts quotas and allocations in the transaction that creates the server
// (S-11).
func (h *Handler) CreateServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	refs := h.references()
	in := servers.CreateInput{Egg: servers.EggByID, JVM: servers.DefaultJVM(), CPU: servers.CPU{Mode: servers.CPUShared}}
	fields := map[string]string{}
	var startup, unlimited bool
	_, err := core.Decode(call, func(req compat.ServerRequest) []core.Invalid {
		startup = req.Startup.Set
		in.Name, in.Description, in.ExternalID = req.Name.Value, req.Description.Value, sent(req.ExternalID)
		in.SkipInstall, in.StartOnCompletion = req.SkipScripts.Value, req.StartOnCompletion.Value
		in.OwnerID, in.EggID = refs.id(ctx, identity.User, "user", req.User), refs.id(ctx, identity.Egg, "egg", req.Egg)
		invalid := invalidDetails(req.Name, req.Description, req.ExternalID)
		invalid = append(invalid, limitsOf(&in, req)...)
		unlimited = in.Limits.UnlimitedCPU || in.Limits.UnlimitedDisk
		invalid = append(invalid, h.placeOf(ctx, call, &in, req, refs, fields)...)
		invalid = append(invalid, h.eggOf(ctx, call, &in, req, refs)...)
		return append(refs.unknown, invalid...)
	})
	if err := firstError(refs.err, err); err != nil {
		return core.Reply{}, err
	}
	if startup {
		if err := call.Require(ctx, permissions.AdminServersStartup); err != nil {
			return core.Reply{}, err
		}
	}
	if unlimited {
		if err := call.Require(ctx, permissions.AdminServersUnlimited); err != nil {
			return core.Reply{}, buildRefused(servers.ErrUnlimitedNotHeld, nil)
		}
	}
	var id string
	if _, err := h.Servers.Create(ctx, call.Subject, in, nil, func(s servers.Server) ([]byte, error) {
		id = s.ID
		return nil, nil
	}); err != nil {
		return core.Reply{}, createRefused(err, in.Variables, fields)
	}
	return h.server(ctx, call, id)
}

// cpuBelowUnlimited is the CPU limit that is stored below the flag for no
// limit. It counts when somebody takes the flag away.
const cpuBelowUnlimited = 100

// limitsOf sets the limits of a new server, which have the rules of A28.
func limitsOf(in *servers.CreateInput, req compat.ServerRequest) []core.Invalid {
	change, invalid := resourcesOf(compat.ServerBuildRequest{
		Limits: compat.Optional[compat.ServerLimitsUpdate]{Set: true, Value: compat.ServerLimitsUpdate(req.Limits.Value)}, FeatureLimits: req.FeatureLimits,
		OOMDisabled: req.OOMDisabled, OOMKiller: req.OOMKiller,
	})
	var failure *core.Failure
	if errors.As(core.RefuseField(change.Validate(), serverFields), &failure) {
		invalid = append(invalid, failure.Fields...)
	}
	in.Limits.MemoryMiB, in.Limits.CPUPercent, in.Limits.DiskMiB = orZero(change.MemoryMiB), orZero(change.CPUPercent), orZero(change.DiskMiB)
	if in.Limits.DiskMiB == 0 {
		in.Limits.DiskMiB, in.Limits.UnlimitedDisk = servers.MinDiskMiB, true
	}
	if cores := orZero(change.DedicatedCores); cores > 0 {
		in.CPU = servers.CPU{Mode: servers.CPUDedicated, DedicatedCores: &cores}
		if change.CPUPercent == nil {
			in.Limits.CPUPercent = 100 * cores
		}
	} else if in.Limits.CPUPercent == 0 {
		in.Limits.CPUPercent, in.Limits.UnlimitedCPU = cpuBelowUnlimited, true
	}
	// These clients have no field to accept that the server may compete for the
	// CPU, and nothing else is accepted for them.
	in.Confirm = in.Limits.UnlimitedCPU || in.CPU.Mode == servers.CPUDedicated
	in.IOWeight, in.OOMKiller, in.AllocationLimit = change.IOWeight, change.OOMKiller, change.AllocationLimit.Value
	in.DatabaseLimit, in.BackupLimit = orZero(change.DatabaseLimit), orZero(change.BackupLimit)
	return invalid
}

func orZero[T int | int32](v *T) T {
	if v == nil {
		return 0
	}
	return *v
}

// placeOf sets the node and the allocations, or how the native service chooses
// them. An allocation that is named wins over a deployment. Halvo has no server
// without the one or the other here: upstream asks for one, too.
func (h *Handler) placeOf(ctx context.Context, call *core.Call, in *servers.CreateInput, req compat.ServerRequest, refs *references, fields map[string]string) []core.Invalid {
	allocation := req.Allocation.Value
	if !allocation.Default.Set {
		if len(allocation.Additional.Value) > 0 || !req.Deploy.Set {
			return []core.Invalid{{Field: "allocation.default", Rule: "required", Detail: "The allocation.default field is required."}}
		}
		var invalid []core.Invalid
		in.Deploy, invalid = h.deployOf(ctx, call, req.Deploy.Value, refs)
		return invalid
	}
	primary := refs.id(ctx, identity.Allocation, "allocation.default", allocation.Default)
	if primary == nil {
		return nil
	}
	found, err := h.Infra.GetAllocations(ctx, []string{*primary})
	refs.fail(err)
	if len(found) != 1 || h.otherNode(ctx, call, permissions.AdminServersCreate, found[0].NodeID) {
		return []core.Invalid{unknownNumber("allocation.default")}
	}
	in.NodeID = found[0].NodeID
	fields["/allocations/primary_id"] = "allocation.default"
	in.Allocations = &servers.AllocationSelection{PrimaryID: *primary}
	const field = "allocation.additional"
	additional := allocation.Additional.Value
	there := refs.allocations(ctx, in.NodeID, additional)
	refs.need(field, additional, there)
	delete(there, allocation.Default.Value) // it is the first one already
	in.Allocations.AdditionalIDs = listed(field, additional, there, fields, "/allocations/additional_ids/")
	if len(in.Allocations.AdditionalIDs) >= infra.MaxAllocationsPerServer {
		return []core.Invalid{{Field: field, Rule: "max", Detail: "The allocation.additional must not have more than " + strconv.Itoa(infra.MaxAllocationsPerServer-1) + " items."}}
	}
	return nil
}

// otherNode reports whether the creator of the key has the permission only on
// other nodes. The node is then one that there is not: another answer would
// tell that there is one.
func (h *Handler) otherNode(ctx context.Context, call *core.Call, need permissions.Permission, nodeID string) bool {
	return errors.Is(nodescope.CheckNode(ctx, h.Authz, call.Subject, need, nodeID), nodescope.ErrOtherNode)
}

// deployOf reads a deployment: to the nodes of any of the locations, or with
// any of the tags, and without them to every node. A location is a node tag;
// the one of the nodes without a tag has an empty text.
func (h *Handler) deployOf(ctx context.Context, call *core.Call, req compat.ServerDeployRequest, refs *references) (*servers.DeployInput, []core.Invalid) {
	out := &servers.DeployInput{AnyTag: true, DedicatedIP: req.DedicatedIP.Value}
	var invalid []core.Invalid
	if numbers := req.Locations.Value; len(numbers) > 0 {
		there := refs.natives(ctx, identity.Location, numbers)
		refs.fail(h.dropHiddenLocations(ctx, call, there))
		refs.need("deploy.locations", numbers, there)
		out.Tags = listed("deploy.locations", numbers, there, map[string]string{}, "")
	} else {
		out.Tags, invalid = deployTags(req.Tags.Value)
	}
	for i, text := range req.PortRange.Value {
		ports, ok := portsOf(text)
		if !ok {
			invalid = append(invalid, invalidFormat("deploy.port_range."+strconv.Itoa(i)))
			continue
		}
		out.PortRanges = append(out.PortRanges, ports)
	}
	if len(out.PortRanges) > servers.MaxPortRanges {
		invalid = append(invalid, core.Invalid{Field: "deploy.port_range", Rule: "max", Detail: "The deploy.port_range must not have more than " + strconv.Itoa(servers.MaxPortRanges) + " items."})
	}
	return out, invalid
}

// dropHiddenLocations drops the locations of which every node is one that the
// creator of the key cannot give a server: they are not there for the key, and
// another answer would tell that they are.
func (h *Handler) dropHiddenLocations(ctx context.Context, call *core.Call, there map[int64]string) error {
	scope, err := nodescope.Scope(ctx, h.Authz, call.Subject, permissions.AdminServersCreate)
	if err != nil || scope.All {
		return err
	}
	nodes, err := h.Infra.TagsOfNodes(ctx, scope)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, tags := range nodes {
		for _, tag := range locationTags(tags) {
			seen[tag] = true
		}
	}
	maps.DeleteFunc(there, func(_ int64, tag string) bool { return !seen[tag] })
	return nil
}

// deployTags are the tags of a deployment, which have the limits of the native
// request. A tag has small letters only, so capital ones are changed.
func deployTags(sent []string) ([]string, []core.Invalid) {
	tags := make([]string, 0, len(sent))
	for i, tag := range sent {
		if tag = strings.ToLower(tag); !infra.ValidTag(tag) {
			return nil, []core.Invalid{invalidFormat("deploy.tags." + strconv.Itoa(i))}
		}
		tags = append(tags, tag)
	}
	tags = distinct(tags)
	if len(tags) > infra.MaxDeployTags {
		return nil, []core.Invalid{{Field: "deploy.tags", Rule: "max", Detail: "The deploy.tags must not have more than " + strconv.Itoa(infra.MaxDeployTags) + " items."}}
	}
	return tags, nil
}

// portsOf reads "25565" or "25565-25570".
func portsOf(text string) (servers.PortRange, bool) {
	first, last, isRange := strings.Cut(text, "-")
	if !isRange {
		last = first
	}
	start, errStart := strconv.ParseUint(first, 10, 16)
	end, errEnd := strconv.ParseUint(last, 10, 16)
	if errStart != nil || errEnd != nil || start < infra.MinAllocationPort || end < start {
		return servers.PortRange{}, false
	}
	return servers.PortRange{Start: int32(start), End: int32(end)}, true
}

// eggOf sets the image, the startup and the variables of a new server.
func (h *Handler) eggOf(ctx context.Context, call *core.Call, in *servers.CreateInput, req compat.ServerRequest, refs *references) []core.Invalid {
	if in.EggID == nil {
		return nil
	}
	def, err := h.Servers.ServerEgg(ctx, call.Subject, permissions.AdminServersCreate, *in.EggID)
	if err != nil {
		refs.fail(err)
		return nil
	}
	if image, ok := req.DockerImage.Get(); ok {
		in.ImageLabel, in.CustomImage = imageOf(def, image)
	}
	var invalid []core.Invalid
	if line, ok := req.Startup.Get(); ok {
		if in.StartupLabel, in.StartupCommand, ok = startupOf(def, line); !ok {
			invalid = append(invalid, unknownValue("startup"))
		}
	}
	values, wrong := variablesOf(def, req.Environment.Value)
	in.Variables = values
	return append(invalid, wrong...)
}

// createRefused names the fields of a refused create; fields are those of the
// allocations.
func createRefused(err error, variables []servers.VariableInput, fields map[string]string) error {
	if problem.CodeOf(err) == apierrors.Conflict {
		return detailsRefused(err)
	}
	for pointer, field := range serverFields {
		fields[pointer] = field
	}
	for i, v := range variables {
		at := "/variables/" + strconv.Itoa(i)
		fields[at+"/value"], fields[at+"/env_name"] = "environment."+v.EnvName, "environment."+v.EnvName
	}
	for _, pointer := range []string{"/image_label", "/custom_image"} {
		fields[pointer] = "docker_image"
	}
	fields["/egg_id"], fields["/startup_label"] = "egg", "startup"
	return core.RefuseField(err, fields)
}

// TransferServer is A34. Without an allocation the server gets as many as it
// has, chosen by the native service. Its backups on the node come along, and
// it runs afterwards if it runs now: the request says nothing about either.
func (h *Handler) TransferServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	record, err := h.serverRecord(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	refs := h.references()
	move := servers.TransferInput{TakeRepository: true, StartOnCompletion: slices.Contains([]string{"starting", "running"}, record.Server.RuntimeState), Allocations: servers.AllocationSelection{Auto: &servers.AutoSelection{}}}
	_, err = core.Decode(call, func(in compat.ServerTransferRequest) []core.Invalid {
		if node := refs.id(ctx, identity.Node, "node_id", in.NodeID); node != nil {
			if h.otherNode(ctx, call, permissions.AdminServersTransfer, *node) {
				return []core.Invalid{unknownNumber("node_id")}
			}
			move.TargetNodeID = *node
			if allocation := refs.allocation(ctx, "allocation_id", *node, in.AllocationID); allocation != nil {
				move.Allocations = servers.AllocationSelection{PrimaryID: *allocation}
			}
		}
		return refs.unknown
	})
	if err := firstError(refs.err, err); err != nil {
		return core.Reply{}, err
	}
	err = h.whenIdle(ctx, call, func() error {
		_, err := h.Servers.StartTransfer(ctx, call.Subject, record.Server.ID, move, nil, func(servers.Transfer) ([]byte, error) { return nil, nil })
		return err
	}, apierrors.ServerBusy)
	return core.Reply{}, core.RefuseField(err, map[string]string{"/target_node_id": "node_id", "/allocations/primary_id": "allocation_id", "/allocations/auto": "allocation_id", "/allocations": "allocation_id"})
}

// CancelServerTransfer is A35.
func (h *Handler) CancelServerTransfer(ctx context.Context, call *core.Call) (core.Reply, error) {
	record, err := h.serverRecord(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	_, err = h.Servers.CancelTransfer(ctx, call.Subject, record.Server.ID)
	if problem.CodeOf(err) == apierrors.NotFound {
		err = core.Fail(err, compat.ConditionNotTransferring, compat.ErrorValues{})
	}
	return core.Reply{}, err
}

// DeleteServer is A36. It answers when the node has removed the server (D30).
// Like upstream it changes nothing while the node is offline; natively the
// deletion waits for the node.
func (h *Handler) DeleteServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	record, err := h.serverRecord(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	if err := call.Require(ctx, permissions.AdminServersDelete); err != nil {
		return core.Reply{}, err
	}
	node, err := h.Infra.GetNode(ctx, nil, record.Server.NodeID)
	if err != nil {
		return core.Reply{}, err
	}
	if !node.Online(h.Clock.Now()) {
		return core.Reply{}, problem.New(apierrors.NodeOffline, "")
	}
	done, err := h.Wait(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	defer done()
	id := record.Server.ID
	if err := h.deleteServer(ctx, call, id, false); err != nil {
		return core.Reply{}, err
	}
	if err := h.awaitDeletion(ctx, call, id); err != nil {
		return core.Reply{}, err
	}
	h.retire(ctx, identity.Server, id)
	return core.Reply{}, nil
}

// ForceDeleteServer is A37. The server is gone at once; a node that is offline
// removes its files later.
func (h *Handler) ForceDeleteServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Server, "server")
	if err != nil {
		return core.Reply{}, err
	}
	if err := h.deleteServer(ctx, call, id, true); err != nil {
		return core.Reply{}, err
	}
	h.retire(ctx, identity.Server, id)
	return core.Reply{}, nil
}

func (h *Handler) deleteServer(ctx context.Context, call *core.Call, id string, force bool) error {
	_, err := h.Servers.DeleteServer(ctx, call.Subject, id, force, nil, func(string) ([]byte, error) { return nil, nil })
	return err
}

// awaitDeletion waits until a server is gone. A deletion that failed answers
// its error; the native service tries it again later.
func (h *Handler) awaitDeletion(ctx context.Context, call *core.Call, id string) error {
	state := func() error {
		records, err := h.Servers.AdminRecords(ctx, call.Subject, []string{id})
		if err != nil {
			return err
		}
		record, ok := records[id]
		switch {
		case !ok:
			return nil
		case record.Server.DeletionErrorCode != nil:
			return problem.New(apierrors.Code(*record.Server.DeletionErrorCode), "")
		}
		return problem.New(apierrors.OperationPending, "")
	}
	return h.again(ctx, state(), state, apierrors.OperationPending)
}
