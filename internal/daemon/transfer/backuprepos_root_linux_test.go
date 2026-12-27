//go:build linux && halvo_root && halvo_restic

package transfer

import (
	"context"

	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/secret"
)

// backupRepositories is the daemon's Repositories (platform's
// transferRepositories): the backup service's node-local repositories in
// --backups-dir, with their private staging area .halvo-transfer/<id>.
// check, when set, replaces restic check (tests without restic).
type backupRepositories struct {
	b        *backup.Service
	manifest fs.TempManifest
	check    func(id string, password secret.Secret) error
}

func (r backupRepositories) Exists(id string) (bool, error) { return r.b.TransferRepositoryExists(id) }
func (r backupRepositories) MaxBytes(ctx context.Context) (int64, error) {
	return r.b.TransferRepositoryBudget(ctx)
}
func (r backupRepositories) Provision(ctx context.Context, id string, limit int64) error {
	return r.b.ProvisionTransferRepository(ctx, id, limit)
}
func (r backupRepositories) OpenRoot(ctx context.Context, id string, limit int64) (*fs.Root, *fs.RepairGate, error) {
	return r.b.OpenTransferRepository(ctx, id, limit, r.manifest)
}
func (r backupRepositories) Hold(ctx context.Context, id string) (func(), error) {
	return r.b.HoldTransferRepository(ctx, id)
}
func (r backupRepositories) Reserve(ctx context.Context, bytes int64) (*fs.Reservation, func(), error) {
	return r.b.ReserveTransferRepository(ctx, bytes)
}
func (r backupRepositories) Bind(ctx context.Context, id string, limit int64) error {
	return r.b.BindTransferRepository(ctx, id, limit)
}
func (r backupRepositories) CheckLayout(ctx context.Context, id string) error {
	return r.b.CheckTransferLayout(ctx, id)
}
func (r backupRepositories) Check(ctx context.Context, attemptID, id string, password secret.Secret) error {
	if r.check != nil {
		return r.check(id, password)
	}
	return r.b.CheckTransferRepository(ctx, attemptID, id, password)
}
func (r backupRepositories) Remove(ctx context.Context, id string) error {
	return r.b.RemoveTransferRepository(ctx, id)
}
