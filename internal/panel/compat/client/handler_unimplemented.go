package client

import (
	"context"

	"github.com/halvo/halvo/internal/panel/compat/core"
)

// Unimplemented answers every mapped route with 501. Handler embeds it, so a
// route is answered from the moment that Handler has a method of the same
// name.
type Unimplemented struct{}

// ListServers is C01, GET /api/client.
func (Unimplemented) ListServers(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListPermissions is C02, GET /api/client/permissions.
func (Unimplemented) ListPermissions(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetAccount is C03, GET /api/client/account.
func (Unimplemented) GetAccount(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListAccountActivity is C10, GET /api/client/account/activity.
func (Unimplemented) ListAccountActivity(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetServer is C18, GET /api/client/servers/{server}.
func (Unimplemented) GetServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateWebsocketTicket is C19, GET /api/client/servers/{server}/websocket.
func (Unimplemented) CreateWebsocketTicket(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetResources is C20, GET /api/client/servers/{server}/resources.
func (Unimplemented) GetResources(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListServerActivity is C21, GET /api/client/servers/{server}/activity.
func (Unimplemented) ListServerActivity(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// SendCommand is C22, POST /api/client/servers/{server}/command.
func (Unimplemented) SendCommand(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// SendPower is C23, POST /api/client/servers/{server}/power.
func (Unimplemented) SendPower(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListDatabases is C24, GET /api/client/servers/{server}/databases.
func (Unimplemented) ListDatabases(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateDatabase is C25, POST /api/client/servers/{server}/databases.
func (Unimplemented) CreateDatabase(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// RotateDatabasePassword is C26, POST /api/client/servers/{server}/databases/{database}/rotate-password.
func (Unimplemented) RotateDatabasePassword(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteDatabase is C27, DELETE /api/client/servers/{server}/databases/{database}.
func (Unimplemented) DeleteDatabase(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListFiles is C28, GET /api/client/servers/{server}/files/list.
func (Unimplemented) ListFiles(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ReadFile is C29, GET /api/client/servers/{server}/files/contents.
func (Unimplemented) ReadFile(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateFileDownload is C30, GET /api/client/servers/{server}/files/download.
func (Unimplemented) CreateFileDownload(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// RenameFiles is C31, PUT /api/client/servers/{server}/files/rename.
func (Unimplemented) RenameFiles(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CopyFile is C32, POST /api/client/servers/{server}/files/copy.
func (Unimplemented) CopyFile(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// WriteFile is C33, POST /api/client/servers/{server}/files/write.
func (Unimplemented) WriteFile(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CompressFiles is C34, POST /api/client/servers/{server}/files/compress.
func (Unimplemented) CompressFiles(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DecompressFile is C35, POST /api/client/servers/{server}/files/decompress.
func (Unimplemented) DecompressFile(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteFiles is C36, POST /api/client/servers/{server}/files/delete.
func (Unimplemented) DeleteFiles(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateFolder is C37, POST /api/client/servers/{server}/files/create-folder.
func (Unimplemented) CreateFolder(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ChangeFileModes is C38, POST /api/client/servers/{server}/files/chmod.
func (Unimplemented) ChangeFileModes(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// PullFile is C39, POST /api/client/servers/{server}/files/pull.
func (Unimplemented) PullFile(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateFileUpload is C40, GET /api/client/servers/{server}/files/upload.
func (Unimplemented) CreateFileUpload(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListSchedules is C41, GET /api/client/servers/{server}/schedules.
func (Unimplemented) ListSchedules(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateSchedule is C42, POST /api/client/servers/{server}/schedules.
func (Unimplemented) CreateSchedule(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetSchedule is C43, GET /api/client/servers/{server}/schedules/{schedule}.
func (Unimplemented) GetSchedule(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateSchedule is C44, POST /api/client/servers/{server}/schedules/{schedule}.
func (Unimplemented) UpdateSchedule(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ExecuteSchedule is C45, POST /api/client/servers/{server}/schedules/{schedule}/execute.
func (Unimplemented) ExecuteSchedule(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteSchedule is C46, DELETE /api/client/servers/{server}/schedules/{schedule}.
func (Unimplemented) DeleteSchedule(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateScheduleTask is C47, POST /api/client/servers/{server}/schedules/{schedule}/tasks.
func (Unimplemented) CreateScheduleTask(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateScheduleTask is C48, POST /api/client/servers/{server}/schedules/{schedule}/tasks/{task}.
func (Unimplemented) UpdateScheduleTask(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteScheduleTask is C49, DELETE /api/client/servers/{server}/schedules/{schedule}/tasks/{task}.
func (Unimplemented) DeleteScheduleTask(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListAllocations is C50, GET /api/client/servers/{server}/network/allocations.
func (Unimplemented) ListAllocations(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateAllocation is C51, POST /api/client/servers/{server}/network/allocations.
func (Unimplemented) CreateAllocation(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateAllocationNotes is C52, POST /api/client/servers/{server}/network/allocations/{allocation}.
func (Unimplemented) UpdateAllocationNotes(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// SetPrimaryAllocation is C53, POST /api/client/servers/{server}/network/allocations/{allocation}/primary.
func (Unimplemented) SetPrimaryAllocation(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteAllocation is C54, DELETE /api/client/servers/{server}/network/allocations/{allocation}.
func (Unimplemented) DeleteAllocation(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListSubusers is C55, GET /api/client/servers/{server}/users.
func (Unimplemented) ListSubusers(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateSubuser is C56, POST /api/client/servers/{server}/users.
func (Unimplemented) CreateSubuser(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetSubuser is C57, GET /api/client/servers/{server}/users/{user}.
func (Unimplemented) GetSubuser(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateSubuser is C58, POST /api/client/servers/{server}/users/{user}.
func (Unimplemented) UpdateSubuser(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteSubuser is C59, DELETE /api/client/servers/{server}/users/{user}.
func (Unimplemented) DeleteSubuser(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListBackups is C60, GET /api/client/servers/{server}/backups.
func (Unimplemented) ListBackups(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateBackup is C61, POST /api/client/servers/{server}/backups.
func (Unimplemented) CreateBackup(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetBackup is C62, GET /api/client/servers/{server}/backups/{backup}.
func (Unimplemented) GetBackup(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateBackupDownload is C63, GET /api/client/servers/{server}/backups/{backup}/download.
func (Unimplemented) CreateBackupDownload(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// RenameBackup is C64, PUT /api/client/servers/{server}/backups/{backup}/rename.
func (Unimplemented) RenameBackup(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ToggleBackupLock is C65, POST /api/client/servers/{server}/backups/{backup}/lock.
func (Unimplemented) ToggleBackupLock(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// RestoreBackup is C66, POST /api/client/servers/{server}/backups/{backup}/restore.
func (Unimplemented) RestoreBackup(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// DeleteBackup is C67, DELETE /api/client/servers/{server}/backups/{backup}.
func (Unimplemented) DeleteBackup(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetStartup is C68, GET /api/client/servers/{server}/startup.
func (Unimplemented) GetStartup(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateStartupVariable is C69, PUT /api/client/servers/{server}/startup/variable.
func (Unimplemented) UpdateStartupVariable(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// RenameServer is C70, POST /api/client/servers/{server}/settings/rename.
func (Unimplemented) RenameServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateDescription is C71, POST /api/client/servers/{server}/settings/description.
func (Unimplemented) UpdateDescription(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ReinstallServer is C72, POST /api/client/servers/{server}/settings/reinstall.
func (Unimplemented) ReinstallServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// UpdateDockerImage is C73, PUT /api/client/servers/{server}/settings/docker-image.
func (Unimplemented) UpdateDockerImage(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}
