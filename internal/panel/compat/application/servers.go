package application

import (
	"context"
	"slices"
	"strconv"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The states of a server that status names; null is every other one. An
// install that was repeated and failed is install_failed, too: Halvo does not
// keep whether one before it succeeded.
const (
	statusSuspended     = "suspended"
	statusInstalling    = "installing"
	statusInstallFailed = "install_failed"
	statusRestoring     = "restoring_backup"
)

// ListServers is A24.
func (h *Handler) ListServers(ctx context.Context, call *core.Call) (core.Reply, error) {
	_, images := call.Query.Filters["image"]
	uuids := map[string]string{}
	all, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]string, string, error) {
		page, next, err := h.Servers.AdminIndex(ctx, call.Subject, servers.AdminIndexQuery{After: cursor, Limit: servers.MaxAdminIndex, Images: images})
		var out []string
		for _, s := range page {
			uuid, err := identity.UUID(s.ID)
			if err != nil {
				return nil, "", err
			}
			if partial(call, "uuid", uuid) && partial(call, "name", s.Name) && partial(call, "description", s.Description) &&
				partial(call, "image", s.Image) && partial(call, "external_id", text(s.ExternalID)) {
				out, uuids[s.ID] = append(out, s.ID), uuid
			}
		}
		return out, next, err
	})
	if err != nil {
		return core.Reply{}, err
	}
	for _, short := range []string{"uuidShort", "uuid_short"} {
		if _, ok := call.Query.Filters[short]; ok {
			numbers, err := h.Identity.Assign(ctx, identity.Server, all...)
			if err != nil {
				return core.Reply{}, err
			}
			all = slices.DeleteFunc(all, func(id string) bool { return !partial(call, short, numbers[id].Short) })
		}
	}
	page, meta, err := h.pageByNumber(ctx, call, identity.Server, all, uuids)
	if err != nil {
		return core.Reply{}, err
	}
	items, err := h.applicationServers(ctx, call, call.Query.Include, page)
	return core.Reply{Body: compat.ApplicationServerPage{Data: inOrder(items, page), Meta: meta}}, err
}

// GetServer is A25.
func (h *Handler) GetServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Server, "server")
	if err != nil {
		return core.Reply{}, err
	}
	return h.server(ctx, call, id)
}

// GetServerByExternalID is A26. A text that no external ID can be is one that
// no server has.
func (h *Handler) GetServerByExternalID(ctx context.Context, call *core.Call) (core.Reply, error) {
	found, err := h.Servers.AdminServerByExternalID(ctx, call.Subject, call.Params["external_id"])
	if problem.CodeOf(err) == apierrors.ValidationFailed {
		err = errNotFound
	}
	if err != nil {
		return core.Reply{}, err
	}
	return h.server(ctx, call, found.Server.ID)
}

func (h *Handler) server(ctx context.Context, call *core.Call, id string) (core.Reply, error) {
	item, err := h.serverItem(ctx, call, id)
	return core.Reply{Body: item}, err
}

func (h *Handler) serverItem(ctx context.Context, call *core.Call, id string) (compat.ApplicationServerItem, error) {
	items, err := h.applicationServers(ctx, call, call.Query.Include, []string{id})
	if err != nil {
		return compat.ApplicationServerItem{}, err
	}
	item, ok := items[id]
	if !ok {
		return compat.ApplicationServerItem{}, errNotFound
	}
	return item, nil
}

// serverNumbers are the numbers in the answers for some servers.
type serverNumbers struct {
	servers, users, nodes, allocations, eggs, nests, locations, variables map[string]identity.ID
}

func (h *Handler) serverNumbers(ctx context.Context, records map[string]servers.AdminRecord) (serverNumbers, error) {
	var users, nodes, allocations, eggs, nests, locations, variables []string
	for _, r := range records {
		users, nodes, eggs = append(users, r.Server.OwnerID), append(nodes, r.Server.NodeID), append(eggs, r.Server.EggID)
		nests, locations = append(nests, nestTags(r.Definition.Tags)...), append(locations, locationTags(r.NodeTags)...)
		if r.Server.PrimaryAllocationID != nil {
			allocations = append(allocations, *r.Server.PrimaryAllocationID)
		}
		for _, v := range r.Definition.Variables {
			variables = append(variables, variableID(r.Server.EggID, v.EnvName))
		}
	}
	var out serverNumbers
	for _, n := range []struct {
		kind      identity.Kind
		nativeIDs []string
		into      *map[string]identity.ID
	}{
		{identity.Server, keys(records), &out.servers}, {identity.User, users, &out.users}, {identity.Node, nodes, &out.nodes},
		{identity.Allocation, allocations, &out.allocations}, {identity.Egg, eggs, &out.eggs}, {identity.Nest, nests, &out.nests},
		{identity.Location, locations, &out.locations}, {identity.EggVariable, variables, &out.variables},
	} {
		numbers, err := h.Identity.Assign(ctx, n.kind, distinct(n.nativeIDs)...)
		if err != nil {
			return serverNumbers{}, err
		}
		*n.into = numbers
	}
	return out, nil
}

// applicationServers returns the servers with these native IDs that the key
// may read, by native ID. call is the request, next the relationships that it
// asks for of a server.
func (h *Handler) applicationServers(ctx context.Context, call *core.Call, next core.Includes, nativeIDs []string) (map[string]compat.ApplicationServerItem, error) {
	records, definitions := map[string]servers.AdminRecord{}, map[string]format.Definition{}
	for chunk := range slices.Chunk(distinct(nativeIDs), servers.MaxAdminRecords) {
		page, err := h.Servers.AdminRecords(ctx, call.Subject, chunk)
		if err != nil {
			return nil, err
		}
		for id, r := range page {
			def, known := definitions[r.Server.EggID]
			if !known {
				def = used(r.Definition)
				definitions[r.Server.EggID] = def
				if err := call.Count(definitionBytes(def)); err != nil {
					return nil, err
				}
			}
			r.Definition = def
			if err := call.Count(recordBytes(r)); err != nil {
				return nil, err
			}
			records[id] = r
		}
	}
	numbers, err := h.serverNumbers(ctx, records)
	if err != nil {
		return nil, err
	}
	related := h.serverRelations(call, records, numbers)
	out := make(map[string]compat.ApplicationServerItem, len(records))
	for id, r := range records {
		server, err := applicationServer(call.Dialect, r, numbers)
		if err != nil {
			return nil, err
		}
		relations, err := related.of(ctx, next, r)
		if err != nil {
			return nil, err
		}
		if relations != (compat.ApplicationServerRelationships{}) {
			server.Relationships = &relations
		}
		out[id] = compat.ApplicationServerItem{Attributes: server}
	}
	return out, nil
}

// used is the part of a definition that an answer has of the server itself. The
// rest, above all the script of the installation, can have half a megabyte; an
// answer with the egg reads it on its own.
func used(d format.Definition) format.Definition {
	return format.Definition{Tags: d.Tags, Startup: d.Startup, StartupMode: d.StartupMode, Variables: d.Variables}
}

// definitionBytes is about the size of used, which the servers of an egg share.
func definitionBytes(d format.Definition) int {
	n := 0
	for _, c := range d.Startup {
		for _, word := range c.Argv {
			n += len(word)
		}
	}
	for _, v := range d.Variables {
		n += len(v.Name) + len(v.Description) + len(v.Default) + variableBytes
	}
	return n
}

// variableBytes is what a variable needs in memory beside its texts.
const variableBytes = 128

// recordBytes is about the size of a server without its definition: its users
// choose the values, and each server has its own startup line, twice.
func recordBytes(r servers.AdminRecord) int {
	n := 0
	for name, value := range r.Values {
		n += len(name) + len(value.Reveal()) + variableBytes
	}
	for _, word := range r.Argv {
		n += 2 * len(word)
	}
	return n + len(r.Server.Description)
}

// applicationServer is a server without its relationships. Halvo has no time
// of the last change of a server (SPEC-0016 D19).
func applicationServer(d compat.Dialect, r servers.AdminRecord, numbers serverNumbers) (compat.ApplicationServer, error) {
	s := r.Server
	uuid, err := identity.UUID(s.ID)
	if err != nil {
		return compat.ApplicationServer{}, err
	}
	_, nest, _ := identity.Lowest(numbers.nests, nestTags(r.Definition.Tags))
	status := serverStatus(s)
	out := compat.ApplicationServer{
		ID: numbers.servers[s.ID].Number, ExternalID: s.ExternalID, UUID: uuid, Identifier: numbers.servers[s.ID].Short,
		Name: s.Name, Description: s.Description, Status: status, Suspended: s.SuspendedAt != nil, Limits: serverLimits(s),
		FeatureLimits: compat.ServerFeatureLimits{Databases: s.DatabaseLimit, Allocations: widened(s.AllocationLimit), Backups: s.BackupLimit},
		User:          numbers.users[s.OwnerID].Number, Node: numbers.nodes[s.NodeID].Number, Nest: nest.Number, Egg: numbers.eggs[s.EggID].Number,
		Container: compat.ServerContainer{
			StartupCommand: startupLine(r), Image: r.Image, Environment: serverEnvironment(d, r, uuid, numbers), SkipScripts: s.SkipInstall,
		},
		CreatedAt: s.CreatedAt, UpdatedAt: s.CreatedAt,
	}
	if installStatus(s) == "" {
		out.Container.Installed = 1
	}
	if s.PrimaryAllocationID != nil {
		out.Allocation = new(numbers.allocations[*s.PrimaryAllocationID].Number)
	}
	return out, nil
}

// serverStatus names the state that keeps a server from being used, nil
// without one.
func serverStatus(s servers.Server) *string {
	install := installStatus(s)
	switch {
	case s.SuspendedAt != nil:
		return new(statusSuspended)
	case install != "":
		return &install
	case s.RestoreState != nil && *s.RestoreState != "failed":
		return new(statusRestoring)
	}
	return nil
}

// installStatus is the status of a server that is not installed, or "". One
// that its node has not created yet is not either.
func installStatus(s servers.Server) string {
	switch {
	case s.Provisioning == "failed", s.InstallState == servers.InstallFailed:
		return statusInstallFailed
	case s.Provisioning != "ready", s.InstallState == servers.InstallPending, s.InstallState == servers.InstallRunning:
		return statusInstalling
	}
	return ""
}

// serverLimits are the limits in the units of the clients, where 0 is no limit
// (D32).
func serverLimits(s servers.Server) compat.ServerLimits {
	out := compat.ServerLimits{Memory: int64(s.Limits.MemoryMiB), IO: int64(s.IOWeight), OOMDisabled: !s.Lifecycle.OOMKiller, OOMKiller: s.Lifecycle.OOMKiller}
	if !s.Limits.UnlimitedDisk {
		out.Disk = int64(s.Limits.DiskMiB)
	}
	if !s.Limits.UnlimitedCPU {
		out.CPU = int64(s.Limits.CPUPercent)
	}
	if s.CPU.Mode == servers.CPUDedicated && s.CPU.DedicatedCores != nil {
		out.Threads = new(threadsOf(*s.CPU.DedicatedCores))
	}
	return out
}

// threadsOf is the set of cores that stands for n dedicated ones: the daemon
// chooses which, so only the number counts (coresOf).
func threadsOf(n int32) string {
	if n <= 1 {
		return "0"
	}
	return "0-" + strconv.Itoa(int(n)-1)
}

func widened(n *int32) *int64 {
	if n == nil {
		return nil
	}
	return new(int64(*n))
}

func startupLine(r servers.AdminRecord) string { return export.StartupLine(r.Definition, r.Argv) }

// serverEnvironment are the variables of a server and what the panels add to
// them.
func serverEnvironment(d compat.Dialect, r servers.AdminRecord, uuid string, numbers serverNumbers) map[string]any {
	out := make(map[string]any, len(r.Values)+4)
	for name, value := range r.Values {
		out[name] = value.Reveal()
	}
	out["STARTUP"], out["P_SERVER_UUID"] = startupLine(r), uuid
	if d == compat.Pterodactyl {
		tag, _, _ := identity.Lowest(numbers.locations, locationTags(r.NodeTags))
		out["P_SERVER_LOCATION"], out["P_SERVER_ALLOCATION_LIMIT"] = tagName(tag), nil
		if r.Server.AllocationLimit != nil {
			out["P_SERVER_ALLOCATION_LIMIT"] = *r.Server.AllocationLimit
		}
	}
	return out
}
