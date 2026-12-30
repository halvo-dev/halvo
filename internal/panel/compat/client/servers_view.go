package client

import (
	"cmp"
	"context"
	"slices"
	"strconv"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The states of a server that status names; null is every other one.
const (
	statusSuspended     = "suspended"
	statusInstalling    = "installing"
	statusInstallFailed = "install_failed"
	statusRestoring     = "restoring_backup"
)

// restoreFailed is the native state after a restore that failed, until the
// next one: nothing runs then.
const restoreFailed = "failed"

// statusOf is the state of a server for the clients. One that its node has
// not created yet is still being installed.
func statusOf(s servers.Server) *string {
	switch {
	case s.SuspendedAt != nil:
		return new(statusSuspended)
	case s.Provisioning == servers.ProvisioningFailed, s.InstallState == servers.InstallFailed:
		return new(statusInstallFailed)
	case s.Provisioning != servers.ProvisioningReady, s.InstallState == servers.InstallPending, s.InstallState == servers.InstallRunning:
		return new(statusInstalling)
	case s.RestoreState != nil && *s.RestoreState != restoreFailed:
		return new(statusRestoring)
	}
	return nil
}

// serverItems are the answers for servers that the native service has shown
// to the key.
func (h *Handler) serverItems(ctx context.Context, call *core.Call, list []servers.Server) ([]compat.ClientServerItem, error) {
	out := make([]compat.ClientServerItem, 0, len(list))
	if len(list) == 0 {
		return out, nil
	}
	var nodeIDs, allocationIDs []string
	for _, s := range list {
		nodeIDs = append(nodeIDs, s.NodeID)
		for _, a := range s.Extra.Allocations {
			allocationIDs = append(allocationIDs, a.ID)
		}
	}
	nodes, err := h.Infra.GetNodes(ctx, nodeIDs)
	if err != nil {
		return nil, err
	}
	startups, err := h.Servers.ClientStartups(ctx, call.Subject, list)
	if err != nil {
		return nil, err
	}
	numbers, err := h.Identity.Assign(ctx, identity.Server, serverIDs(list)...)
	if err != nil {
		return nil, err
	}
	allocations, err := h.Identity.Assign(ctx, identity.Allocation, allocationIDs...)
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		startup, ok := startups[s.ID]
		if !ok {
			continue // no longer visible
		}
		item, err := serverItem(call, s, nodes[s.NodeID], startup, numbers[s.ID])
		if err != nil {
			return nil, err
		}
		if item.Relationships, err = h.serverRelations(ctx, call, s, startup, allocations); err != nil {
			return nil, err
		}
		out = append(out, compat.ClientServerItem{Attributes: item})
	}
	if call.Server != nil && len(out) == 0 {
		return nil, problem.New(apierrors.NotFound, "")
	}
	return out, nil
}

func serverItem(call *core.Call, s servers.Server, node infra.Node, startup servers.ClientStartup, id identity.ID) (compat.ClientServer, error) {
	uuid, err := identity.UUID(s.ID)
	if err != nil {
		return compat.ClientServer{}, err
	}
	identifier, err := identity.ServerIdentifier(s.ID)
	if err != nil {
		return compat.ClientServer{}, err
	}
	status := statusOf(s)
	item := compat.ClientServer{
		ServerOwner: isOwner(call, s), Identifier: id.Short, ServerIdentifier: identifier, InternalID: id.Number, UUID: uuid, DeprecatedUUIDShort: id.Short,
		Name: s.Name, Node: node.Name, IsNodeUnderMaintenance: s.NodeMaintenance, SFTPDetails: sftpDetails(call.Dialect, node), Description: s.Description,
		Limits: limitsOf(s), Invocation: startup.Invocation, DockerImage: startup.Image, EggFeatures: startup.Features,
		FeatureLimits: compat.ServerFeatureLimits{Databases: s.DatabaseLimit, Backups: s.BackupLimit},
		Status:        status, IsSuspended: s.SuspendedAt != nil, IsTransferring: s.Transferring, SkipScripts: s.SkipInstall,
		// The clients do not open a server whose installation failed either.
		IsInstalling: status != nil && (*status == statusInstalling || *status == statusInstallFailed),
	}
	if s.AllocationLimit != nil {
		item.FeatureLimits.Allocations = new(int64(*s.AllocationLimit))
	}
	return item, nil
}

// sftpDetails is where a client connects with SFTP. The name that an admin
// gives a node for it takes the place of its host; Pelican has a field for it.
// A node without SFTP has the port 0.
func sftpDetails(d compat.Dialect, node infra.Node) compat.SftpDetails {
	host, _ := servers.SftpHost(node.PublicURL)
	out := compat.SftpDetails{IP: host, Alias: node.Profile.SftpAlias}
	if d == compat.Pterodactyl && out.Alias != nil {
		out.IP = *out.Alias
	}
	if node.SftpPort != nil {
		out.Port = int64(*node.SftpPort)
	}
	return out
}

// limitsOf are the limits in the units of the clients, where 0 is no limit
// (D32).
func limitsOf(s servers.Server) compat.ServerLimits {
	out := compat.ServerLimits{Memory: int64(s.Limits.MemoryMiB), IO: int64(s.IOWeight), OOMDisabled: !s.Lifecycle.OOMKiller, OOMKiller: s.Lifecycle.OOMKiller}
	if !s.Limits.UnlimitedDisk {
		out.Disk = int64(s.Limits.DiskMiB)
	}
	if cores := s.CPU.DedicatedCores; cores != nil && *cores > 0 {
		// The panel chooses the cores, so what counts is their number.
		out.CPU, out.Threads = int64(*cores)*100, new("0")
		if *cores > 1 {
			out.Threads = new("0-" + strconv.Itoa(int(*cores)-1))
		}
	} else if !s.Limits.UnlimitedCPU {
		out.CPU = int64(s.Limits.CPUPercent)
	}
	return out
}

func (h *Handler) serverRelations(ctx context.Context, call *core.Call, s servers.Server, startup servers.ClientStartup, numbers map[string]identity.ID) (compat.ClientServerRelationships, error) {
	include, out := call.Query.Include.On(&s), compat.ClientServerRelationships{}
	allocations, err := core.Relate(ctx, include, "allocations", func(context.Context, core.Includes) (compat.ClientAllocationList, error) {
		return allocationList(s, numbers), nil
	})
	if err != nil {
		return out, err
	}
	out.Allocations = *allocations.Value
	out.Variables, err = core.Relate(ctx, include, "variables", func(context.Context, core.Includes) (compat.ClientEggVariableList, error) {
		return variableList(call.Dialect, startup)
	})
	if err != nil {
		return out, err
	}
	egg, err := core.Relate(ctx, include, "egg", func(context.Context, core.Includes) (compat.ClientEggItem, error) {
		uuid, err := identity.UUID(startup.EggID)
		return compat.ClientEggItem{Attributes: compat.ClientEgg{UUID: uuid, Name: startup.EggName}}, err
	})
	if err != nil {
		return out, err
	}
	if egg != nil {
		out.Egg = egg.Value
	}
	out.Subusers, err = core.Relate(ctx, include, "subusers", func(ctx context.Context, _ core.Includes) (compat.ClientSubuserList, error) {
		return h.subuserList(ctx, call, s.ID)
	})
	return out, err
}

// allocationList are the addresses of a server in the order of their numbers.
// Without server.allocations.read it is the primary one, and its notes are
// null.
func allocationList(s servers.Server, numbers map[string]identity.ID) compat.ClientAllocationList {
	readsAll := slices.Contains(s.EffectivePermissions, permissions.ServerAllocationsRead)
	out := compat.ClientAllocationList{Data: []compat.ClientAllocationItem{}}
	for _, a := range s.Extra.Allocations {
		if !readsAll && !a.Primary {
			continue
		}
		item := compat.ClientAllocation{ID: numbers[a.ID].Number, IP: a.IP, IPAlias: a.Alias, Port: int64(a.Port), IsDefault: a.Primary}
		if readsAll {
			item.Notes = a.Notes
		}
		out.Data = append(out.Data, compat.ClientAllocationItem{Attributes: item})
	}
	slices.SortFunc(out.Data, func(a, b compat.ClientAllocationItem) int { return cmp.Compare(a.Attributes.ID, b.Attributes.ID) })
	return out
}

// variableList are the variables that the users of the server see: in the
// order of the egg for Pterodactyl clients, by name for the others.
func variableList(d compat.Dialect, startup servers.ClientStartup) (compat.ClientEggVariableList, error) {
	out := compat.ClientEggVariableList{Data: []compat.ClientEggVariableItem{}}
	if startup.Variables == nil {
		return out, core.ErrWithheld
	}
	for _, v := range startup.Variables {
		out.Data = append(out.Data, compat.ClientEggVariableItem{Attributes: compat.ClientEggVariable{
			Name: v.Name, Description: v.Description, EnvVariable: v.EnvName, DefaultValue: v.Default, ServerValue: v.Value,
			IsEditable: v.UserAccess == "write", Rules: export.RuleText(v.Rules),
		}})
	}
	if d == compat.Pelican {
		slices.SortFunc(out.Data, func(a, b compat.ClientEggVariableItem) int {
			return cmp.Compare(a.Attributes.EnvVariable, b.Attributes.EnvVariable)
		})
	}
	return out, nil
}

// subuserList are the memberships of a server in the order of their creation.
func (h *Handler) subuserList(ctx context.Context, call *core.Call, serverID string) (compat.ClientSubuserList, error) {
	out := compat.ClientSubuserList{Data: []compat.ClientSubuserItem{}}
	list, err := h.Servers.ListSubusers(ctx, call.Subject, serverID)
	if problem.CodeOf(err) == apierrors.ServerSuspended {
		return out, core.ErrWithheld // natively nobody reads them then; the server itself is still shown
	}
	if err != nil {
		return out, err
	}
	slices.SortFunc(list, func(a, b authz.Subuser) int { return cmp.Compare(a.ID, b.ID) })
	for _, s := range list {
		item, err := subuserItem(call.Dialect, s)
		if err != nil {
			return out, err
		}
		out.Data = append(out.Data, item)
	}
	return out, nil
}

// subuserItem is a membership as the clients show it. Halvo never tells the
// users of a server whether an email address had an account before, so the
// username is the address, and the language that of a new account.
func subuserItem(d compat.Dialect, s authz.Subuser) (compat.ClientSubuserItem, error) {
	uuid, err := identity.UUID(s.ID)
	if err != nil {
		return compat.ClientSubuserItem{}, err
	}
	identifier, err := userIdentifier(s.ID)
	if err != nil {
		return compat.ClientSubuserItem{}, err
	}
	return compat.ClientSubuserItem{Attributes: compat.ClientSubuser{
		UUID: uuid, Identifier: identifier, Username: s.Email, Email: s.Email, Language: auth.DefaultLanguage,
		Permissions: permissionNames(d, s.Permissions), CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}}, nil
}

// adminNames are what the other panels tell a root admin besides *.
var adminNames = []string{"admin.websocket.errors", "admin.websocket.install", "admin.websocket.transfer"}

// userPermissions are the names of what the key may do on the server of the
// call, for the display of the client only: * for the owner and a root admin,
// unless the key has less. A suspension does not change them, as upstream;
// each route still refuses the suspended server.
func (h *Handler) userPermissions(ctx context.Context, call *core.Call) ([]string, error) {
	active := *call.Server
	active.SuspendedAt = nil
	held, err := h.Servers.EffectivePermissions(ctx, call.Subject, active)
	if err != nil {
		return nil, err
	}
	root := call.Key.User.RootAdmin
	if (!root && !isOwner(call, active)) || !holdsAll(held) {
		return permissionNames(call.Dialect, held), nil
	}
	names := []string{"*"}
	if root {
		names = append(names, adminNames...)
	}
	return names, nil
}

// holdsAll reports whether held has every permission that a client has a name
// for.
func holdsAll(held []permissions.Permission) bool {
	for _, group := range compat.SubuserGroups() {
		for _, p := range group.Permissions {
			if p.Native != "" && !slices.Contains(held, p.Native) {
				return false
			}
		}
	}
	return true
}
