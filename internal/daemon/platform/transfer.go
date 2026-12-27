package platform

import (
	"context"

	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/transfer"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// transferStorage gives the transfer service the data directories: datadir
// admission and quota provisioning, the layout's roots, the identity's
// repair gate and the shared ledger (SPEC-0011 D3, D30, D41(3)).
type transferStorage struct {
	dirs       *datadir.Manager
	open       func(context.Context, string, int64) (*fs.Root, error)
	data       interface{ Exists(string) (bool, error) }
	ledger     *fs.Ledger
	serversDir string
	reserve    int64
}

func (s transferStorage) Provision(ctx context.Context, id string, limit int64) error {
	return s.dirs.Create(ctx, id, limit, func() error { return nil })
}
func (s transferStorage) Exists(id string) (bool, error) { return s.data.Exists(id) }
func (s transferStorage) OpenRoot(ctx context.Context, id string, limit int64) (*fs.Root, error) {
	return s.open(ctx, id, limit)
}
func (s transferStorage) Gate(id string, limit int64) *fs.RepairGate {
	return s.dirs.Identity(id, limit).Gate
}
func (s transferStorage) Reserve(ctx context.Context, bytes int64) (*fs.Reservation, error) {
	return s.ledger.Reserve(ctx, s.serversDir, s.reserve, bytes)
}

// transferRepositories gives the transfer service the node-local
// repositories of --backups-dir (D26, D47).
type transferRepositories struct {
	backups  *backup.Service
	manifest fs.TempManifest
}

func (r transferRepositories) Exists(id string) (bool, error) {
	return r.backups.TransferRepositoryExists(id)
}
func (r transferRepositories) MaxBytes(ctx context.Context) (int64, error) {
	return r.backups.TransferRepositoryBudget(ctx)
}
func (r transferRepositories) Provision(ctx context.Context, id string, limit int64) error {
	return r.backups.ProvisionTransferRepository(ctx, id, limit)
}
func (r transferRepositories) OpenRoot(ctx context.Context, id string, limit int64) (*fs.Root, *fs.RepairGate, error) {
	return r.backups.OpenTransferRepository(ctx, id, limit, r.manifest)
}
func (r transferRepositories) Hold(ctx context.Context, id string) (func(), error) {
	return r.backups.HoldTransferRepository(ctx, id)
}
func (r transferRepositories) Reserve(ctx context.Context, bytes int64) (*fs.Reservation, func(), error) {
	return r.backups.ReserveTransferRepository(ctx, bytes)
}
func (r transferRepositories) Bind(ctx context.Context, id string, limit int64) error {
	return r.backups.BindTransferRepository(ctx, id, limit)
}
func (r transferRepositories) CheckLayout(ctx context.Context, id string) error {
	return r.backups.CheckTransferLayout(ctx, id)
}
func (r transferRepositories) Check(ctx context.Context, attemptID, id string, password secret.Secret) error {
	return r.backups.CheckTransferRepository(ctx, attemptID, id, password)
}
func (r transferRepositories) Remove(ctx context.Context, id string) error {
	return r.backups.RemoveTransferRepository(ctx, id)
}

// pinnedPeer is the only outbound path of a transfer stream (D28).
func pinnedPeer(ctx context.Context, url string, spki []byte) (transfer.Doer, error) {
	return safehttp.PinnedPeer(ctx, url, spki)
}

// transferLimits returns the journaled disk limit of a known server (the
// source fences are taken again at start).
func transferLimits(ctx context.Context, db *store.Store) func(string) int64 {
	limits := map[string]int64{}
	if servers, err := db.Servers(ctx); err == nil {
		for _, s := range servers {
			if spec, e := s.ServerSpec(); e == nil {
				limits[s.ID] = s.RestoredDiskLimit(resources.DiskLimit(spec))
			}
		}
	}
	return func(id string) int64 { return limits[id] }
}
