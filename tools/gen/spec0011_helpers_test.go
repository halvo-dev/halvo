package main

import (
	"encoding/json"
	"slices"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

// spec0011Operation is one SPEC-0011 operation of TASK-0103
// (testdata/spec0011-operations.json): the spec0009Operation shape plus its
// x-halvo-transfer value (D29).
type spec0011Operation struct {
	ID, Method, Path, Class, Owner, Request, Response, Transfer string
	Permission                                                  permissions.Permission
	Errors                                                      []apierrors.Code
	Status                                                      int
	Authenticated                                               bool
}

// spec0011Manifest is every SPEC-0011 operation of TASK-0103: route, access
// class, owner task, transfer annotation, permission, every error code,
// success status and JSON body schemas.
var spec0011Manifest = func() []spec0011Operation {
	text, err := readRepositoryFile("tools/gen/testdata/spec0011-operations.json")
	if err != nil {
		panic(err)
	}
	var entries []spec0011Operation
	if err := json.Unmarshal([]byte(text), &entries); err != nil {
		panic(err)
	}
	return entries
}()

// spec0011ErrorStatuses are the new codes of SPEC-0011 § Contract delta
// (server_busy and backup_repository_busy are reused, D41(4)).
var spec0011ErrorStatuses = map[apierrors.Code]int{
	"server_transferring": 409, "transfer_committing": 409, "transfer_target_conflict": 409,
	"transfer_target_stale_data": 409, "transfer_target_insufficient": 507, "transfer_target_unavailable": 503,
	"transfer_verification_failed": 422, "transfer_exists": 409, "mount_invalid": 422, "mount_not_allowed": 409,
	"mount_shares_filesystem": 422,
}

// spec0011PermissionKeys are the new keys of § Contract delta (D2, D15).
var spec0011PermissionKeys = []permissions.Permission{
	"admin.servers.transfer", "admin.mounts.read", "admin.mounts.manage", "server.mounts.update",
}

// spec0011ConflictOperations are the earlier operations TASK-0103 annotates
// x-halvo-transfer: conflict (D1, D29): every mutation of a server's power,
// files, startup, egg and image, resources and feature limits, allocations,
// reinstall and install state, suspension, backups and restores (also the
// admin backup routes and the repository credential rotation, D25), its
// databases and its deletion. Each gains server_transferring. Every other
// earlier operation is x-halvo-transfer: allowed.
var spec0011ConflictOperations = []string{
	"createAdminDatabase", "createBackup", "createBackupDownload", "createDatabase", "createFilesToken",
	"createServerAllocation", "deleteAdminBackup", "deleteAdminDatabase", "deleteBackup", "deleteDatabase",
	"deleteServer", "deleteServerAllocation", "powerServer", "reinstallClientServer", "reinstallServer",
	"restoreAdminBackup", "restoreBackup", "rotateBackupRepositoryCredential", "setPrimaryServerAllocation",
	"setServerInstallState", "setServerSuspension", "updateAdminBackup", "updateAdminServerStartup", "updateBackup",
	"updateServerAllocation", "updateServerAllocations", "updateServerFeatureLimits", "updateServerResources",
	"updateServerStartup",
}

// withSpec0011Errors adds server_transferring to the frozen error list of an
// earlier conflict operation; withSpec0010Errors calls it, so every
// historical test that extends its frozen list sees the SPEC-0011 additions
// (and, through withSpec0012Errors, SPEC-0012's implicit maintenance).
func withSpec0011Errors(id string, frozen []apierrors.Code) []apierrors.Code {
	if !slices.Contains(spec0011ConflictOperations, id) {
		return withSpec0012Errors(id, frozen)
	}
	codes := append(slices.Clone(frozen), "server_transferring")
	slices.Sort(codes)
	return withSpec0012Errors(id, slices.Compact(codes))
}

// spec0011Events are the SPEC-0011 events (D13, D42) with their subjects,
// emitter and mail template.
var spec0011Events = map[string]struct {
	subjects  []string
	emittedBy string
	mail      string
}{
	"admin:server.transfer-start":    {[]string{"server", "transfer"}, "panel/servers", ""},
	"admin:server.transfer-cancel":   {[]string{"server", "transfer"}, "panel/servers", ""},
	"admin:server.transfer-complete": {[]string{"server", "transfer"}, "panel/servers", "transfer_finished"},
	"admin:server.transfer-fail":     {[]string{"server", "transfer"}, "panel/servers", "transfer_finished"},
	"admin:server.transfer-revert":   {[]string{"server", "transfer"}, "panel/servers", ""},
	"admin:mount.create":             {[]string{"mount"}, "panel/infra", ""},
	"admin:mount.update":             {[]string{"mount"}, "panel/infra", ""},
	"admin:mount.delete":             {[]string{"mount"}, "panel/infra", ""},
	"admin:server.mounts":            {[]string{"server"}, "panel/servers", ""},
	"server:mount.toggle":            {[]string{"server", "mount"}, "panel/servers", ""},
}

const (
	spec0011EventCount   = 10 // len(spec0011Events)
	spec0011SettingCount = 2  // transfers.concurrency (D41(5)), mail.notify.transfer_finished (SPEC-0008 D14)
)
