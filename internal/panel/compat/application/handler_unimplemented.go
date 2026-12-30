package application

import (
	"context"

	"github.com/halvo/halvo/internal/panel/compat/core"
)

// Unimplemented answers every mapped route with 501. Handler embeds it, so a
// route is answered from the moment that Handler has a method of the same
// name.
type Unimplemented struct{}

// ListUsers is A01, GET /api/application/users.
func (Unimplemented) ListUsers(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetUser is A02, GET /api/application/users/{user}.
func (Unimplemented) GetUser(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetUserByExternalID is A03, GET /api/application/users/external/{external_id}.
func (Unimplemented) GetUserByExternalID(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateUser is A04, POST /api/application/users.
func (Unimplemented) CreateUser(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateUser is A05, PATCH /api/application/users/{user}.
func (Unimplemented) UpdateUser(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// AssignUserRoles is A06, PATCH /api/application/users/{user}/roles/assign.
func (Unimplemented) AssignUserRoles(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// RemoveUserRoles is A07, PATCH /api/application/users/{user}/roles/remove.
func (Unimplemented) RemoveUserRoles(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteUser is A08, DELETE /api/application/users/{user}.
func (Unimplemented) DeleteUser(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListNodes is A09, GET /api/application/nodes.
func (Unimplemented) ListNodes(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListDeployableNodes is A10, GET /api/application/nodes/deployable.
func (Unimplemented) ListDeployableNodes(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetNode is A11, GET /api/application/nodes/{node}.
func (Unimplemented) GetNode(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateNode is A13, POST /api/application/nodes.
func (Unimplemented) CreateNode(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateNode is A14, PATCH /api/application/nodes/{node}.
func (Unimplemented) UpdateNode(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListAllocations is A16, GET /api/application/nodes/{node}/allocations.
func (Unimplemented) ListAllocations(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateAllocations is A17, POST /api/application/nodes/{node}/allocations.
func (Unimplemented) CreateAllocations(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteAllocation is A18, DELETE /api/application/nodes/{node}/allocations/{allocation}.
func (Unimplemented) DeleteAllocation(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListLocations is A19, GET /api/application/locations.
func (Unimplemented) ListLocations(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetLocation is A20, GET /api/application/locations/{location}.
func (Unimplemented) GetLocation(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateLocation is A21, POST /api/application/locations.
func (Unimplemented) CreateLocation(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateLocation is A22, PATCH /api/application/locations/{location}.
func (Unimplemented) UpdateLocation(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteLocation is A23, DELETE /api/application/locations/{location}.
func (Unimplemented) DeleteLocation(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListServers is A24, GET /api/application/servers.
func (Unimplemented) ListServers(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetServer is A25, GET /api/application/servers/{server}.
func (Unimplemented) GetServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetServerByExternalID is A26, GET /api/application/servers/external/{external_id}.
func (Unimplemented) GetServerByExternalID(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateServerDetails is A27, PATCH /api/application/servers/{server}/details.
func (Unimplemented) UpdateServerDetails(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateServerBuild is A28, PATCH /api/application/servers/{server}/build.
func (Unimplemented) UpdateServerBuild(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateServerStartup is A29, PATCH /api/application/servers/{server}/startup.
func (Unimplemented) UpdateServerStartup(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateServer is A30, POST /api/application/servers.
func (Unimplemented) CreateServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// SuspendServer is A31, POST /api/application/servers/{server}/suspend.
func (Unimplemented) SuspendServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UnsuspendServer is A32, POST /api/application/servers/{server}/unsuspend.
func (Unimplemented) UnsuspendServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ReinstallServer is A33, POST /api/application/servers/{server}/reinstall.
func (Unimplemented) ReinstallServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// TransferServer is A34, POST /api/application/servers/{server}/transfer.
func (Unimplemented) TransferServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CancelServerTransfer is A35, POST /api/application/servers/{server}/transfer/cancel.
func (Unimplemented) CancelServerTransfer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteServer is A36, DELETE /api/application/servers/{server}.
func (Unimplemented) DeleteServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ForceDeleteServer is A37, DELETE /api/application/servers/{server}/{force}.
func (Unimplemented) ForceDeleteServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListDatabases is A38, GET /api/application/servers/{server}/databases.
func (Unimplemented) ListDatabases(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetDatabase is A39, GET /api/application/servers/{server}/databases/{database}.
func (Unimplemented) GetDatabase(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateDatabase is A40, POST /api/application/servers/{server}/databases.
func (Unimplemented) CreateDatabase(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ResetDatabasePassword is A41, POST /api/application/servers/{server}/databases/{database}/reset-password.
func (Unimplemented) ResetDatabasePassword(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteDatabase is A42, DELETE /api/application/servers/{server}/databases/{database}.
func (Unimplemented) DeleteDatabase(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListNests is A43, GET /api/application/nests.
func (Unimplemented) ListNests(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetNest is A44, GET /api/application/nests/{nest}.
func (Unimplemented) GetNest(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListNestEggs is A45, GET /api/application/nests/{nest}/eggs.
func (Unimplemented) ListNestEggs(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetNestEgg is A46, GET /api/application/nests/{nest}/eggs/{egg}.
func (Unimplemented) GetNestEgg(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListEggs is A47, GET /api/application/eggs.
func (Unimplemented) ListEggs(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetEgg is A48, GET /api/application/eggs/{egg}.
func (Unimplemented) GetEgg(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ExportEgg is A49, GET /api/application/eggs/{egg}/export.
func (Unimplemented) ExportEgg(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ImportEgg is A50, POST /api/application/eggs/import.
func (Unimplemented) ImportEgg(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteEgg is A51, DELETE /api/application/eggs/{egg}.
func (Unimplemented) DeleteEgg(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteEggByUUID is A52, DELETE /api/application/eggs/uuid/{uuid}.
func (Unimplemented) DeleteEggByUUID(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListDatabaseHosts is A53, GET /api/application/database-hosts.
func (Unimplemented) ListDatabaseHosts(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetDatabaseHost is A54, GET /api/application/database-hosts/{host}.
func (Unimplemented) GetDatabaseHost(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateDatabaseHost is A55, POST /api/application/database-hosts.
func (Unimplemented) CreateDatabaseHost(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateDatabaseHost is A56, PATCH /api/application/database-hosts/{host}.
func (Unimplemented) UpdateDatabaseHost(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteDatabaseHost is A57, DELETE /api/application/database-hosts/{host}.
func (Unimplemented) DeleteDatabaseHost(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListMounts is A58, GET /api/application/mounts.
func (Unimplemented) ListMounts(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetMount is A59, GET /api/application/mounts/{mount}.
func (Unimplemented) GetMount(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListMountEggs is A60, GET /api/application/mounts/{mount}/eggs.
func (Unimplemented) ListMountEggs(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListMountNodes is A61, GET /api/application/mounts/{mount}/nodes.
func (Unimplemented) ListMountNodes(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListMountServers is A62, GET /api/application/mounts/{mount}/servers.
func (Unimplemented) ListMountServers(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateMount is A63, POST /api/application/mounts.
func (Unimplemented) CreateMount(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// AddMountEggs is A64, POST /api/application/mounts/{mount}/eggs.
func (Unimplemented) AddMountEggs(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// AddMountNodes is A65, POST /api/application/mounts/{mount}/nodes.
func (Unimplemented) AddMountNodes(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// AddMountServers is A66, POST /api/application/mounts/{mount}/servers.
func (Unimplemented) AddMountServers(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateMount is A67, PATCH /api/application/mounts/{mount}.
func (Unimplemented) UpdateMount(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteMount is A68, DELETE /api/application/mounts/{mount}.
func (Unimplemented) DeleteMount(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// RemoveMountEgg is A69, DELETE /api/application/mounts/{mount}/eggs/{egg_id}.
func (Unimplemented) RemoveMountEgg(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// RemoveMountNode is A70, DELETE /api/application/mounts/{mount}/nodes/{node_id}.
func (Unimplemented) RemoveMountNode(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// RemoveMountServer is A71, DELETE /api/application/mounts/{mount}/servers/{server_id}.
func (Unimplemented) RemoveMountServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListRoles is A72, GET /api/application/roles.
func (Unimplemented) ListRoles(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetRole is A73, GET /api/application/roles/{role}.
func (Unimplemented) GetRole(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateRole is A74, POST /api/application/roles.
func (Unimplemented) CreateRole(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateRole is A75, PATCH /api/application/roles/{role}.
func (Unimplemented) UpdateRole(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteRole is A76, DELETE /api/application/roles/{role}.
func (Unimplemented) DeleteRole(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListWebhooks is A87, GET /api/application/webhooks.
func (Unimplemented) ListWebhooks(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListWebhookTypes is A88, GET /api/application/webhooks/types.
func (Unimplemented) ListWebhookTypes(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListWebhookEvents is A89, GET /api/application/webhooks/events.
func (Unimplemented) ListWebhookEvents(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetWebhook is A90, GET /api/application/webhooks/{webhook}.
func (Unimplemented) GetWebhook(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateWebhook is A91, POST /api/application/webhooks.
func (Unimplemented) CreateWebhook(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// TestWebhook is A92, POST /api/application/webhooks/{webhook}/test.
func (Unimplemented) TestWebhook(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateWebhook is A93, PATCH /api/application/webhooks/{webhook}.
func (Unimplemented) UpdateWebhook(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteWebhook is A94, DELETE /api/application/webhooks/{webhook}.
func (Unimplemented) DeleteWebhook(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}
