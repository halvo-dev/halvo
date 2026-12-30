package platform

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/layout"
	"github.com/halvo/halvo/internal/daemon/legacyvolume"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/store"
)

// storage is the data-directory part of the startup order (SPEC-0004 § 1.1,
// D58): quota.Detect, the read-only legacy detection, the (dev, 0) provider
// and the Verify pass of every known server.
type storage struct {
	quota   *quota.Manager
	report  quota.Report
	dirs    *datadir.Manager
	legacy  []legacyvolume.Legacy
	servers []*store.Server
}

// setupStorage runs SQLite migrations' successors of § 1.1 up to the
// provider registration; the Verify pass runs in the server manager
// (Volumes.Remount) after every ledger commitment is restored.
func setupStorage(ctx context.Context, c config.Config, dockerPID int, db *store.Store, ledger *fs.Ledger, owner idmap.IDs, remapped bool, logger *slog.Logger) (*storage, error) {
	q, report, err := quota.Detect(ctx, quota.Config{ServersDir: c.ServersDir, FirstID: c.ProjectFirstID, LastID: c.ProjectLastID, ProjidPath: "/etc/projid",
		Owner: owner, UsernsRemap: remapped, Store: db, MinFreeBytes: int64(c.DiskReserve), DockerPID: dockerPID}) //nolint:gosec // config bounds the reserve
	if err != nil {
		return nil, fmt.Errorf("halvod: --servers-dir cannot hold data directories: %w", err)
	}
	if report.ProbeError != "" {
		logger.Warn("disk quota probe not enforced; the node uses measured disk limits", "filesystem", report.Filesystem, "reason", report.ProbeError)
	}
	logger.Info("disk quota mode detected", "mode", modeName(q.Mode()), "filesystem", report.Filesystem)
	servers, err := db.Servers(ctx)
	if err != nil {
		return nil, err
	}
	s := &storage{quota: q, report: report, servers: servers}
	s.dirs = datadir.New(datadir.Config{Quota: q, Ledger: ledger, ServersDir: c.ServersDir, Reserve: int64(c.DiskReserve), Store: db, //nolint:gosec // config bounds the reserve
		RepairBudget: fs.ScanBudget{MaxEntries: c.RepairMaxEntries, MaxDuration: c.RepairMaxDuration}, Logger: logger})
	if err = s.dirs.Restore(ctx); err != nil {
		return nil, err
	}
	// Legacy detection is read-only (no mount): images, loop mounts on data
	// directories and SPEC-0002 volume records of servers without a
	// project row. Every hit is blocked until its migration is switched.
	known := make([]string, 0, len(servers))
	records := map[string]bool{}
	migrations, err := db.Migrations(ctx)
	if err != nil {
		return nil, err
	}
	for _, srv := range servers {
		known = append(known, srv.ID)
		if spec, e := srv.ServerSpec(); e == nil && len(srv.Spec) > 0 {
			s.dirs.Track(srv.ID, s.dirs.RestoreLimit(ctx, srv.ID, srv.RestoredDiskLimit(resources.DiskLimit(spec))))
		}
		if srv.VolumeReady && !srv.DataDir && migrations[srv.ID] == nil {
			records[srv.ID] = true
		}
	}
	detectHost := legacyvolume.LinuxHost()
	detectHost.Logger = logger
	s.legacy, err = legacyvolume.Detect(ctx, detectHost, c.VolumeDir, c.ServersDir, known, records)
	if err != nil {
		logger.Warn("legacy volume detection failed; it runs again at the next start", "error", err.Error())
	} else if err = dropStaleMigrations(ctx, db, logger, migrations, servers, s.legacy); err != nil {
		return nil, err
	}
	for _, l := range s.legacy {
		m := migrations[l.ServerID]
		if m == nil && !l.Uncertain() {
			m = &store.Migration{Phase: "detected", Image: l.Image, CreatedAt: time.Now().UTC()}
			if err = db.SetMigration(ctx, l.ServerID, m); err != nil {
				return nil, err
			}
			migrations[l.ServerID] = m
		}
	}
	for id, m := range migrations {
		if !migrationUnblocked(m.Phase) {
			s.dirs.Block(id, datadir.ErrMigrationRequired)
		}
	}
	// D7: the (dev, 0) provider before anything reserves on the data
	// filesystem or opens a root.
	ledger.SetCommitments(c.ServersDir, s.dirs.Provider)
	return s, nil
}

// dropStaleMigrations re-evaluates every migration row that has not
// touched any data yet against the detection (review F1). A build before
// fe8b313 took the quota self bind on a loop-backed servers filesystem for
// a loop volume and wrote a row for every provisioned server; such a row
// fails at "legacy image missing" on every start and would keep its server
// blocked forever. A row is dropped when its server has no legacy evidence
// any more (no image, no loop volume on its data directory, no SPEC-0002
// volume record) and the migration has not staged, mounted or reserved
// anything. An image that could not be checked (Legacy.ImageUnknown) is
// evidence: the row is kept (review R1). Rows of unknown servers and rows past source_mounted are kept.
func dropStaleMigrations(ctx context.Context, db *store.Store, logger *slog.Logger, migrations map[string]*store.Migration, servers []*store.Server, legacy []legacyvolume.Legacy) error {
	evidence := map[string]bool{}
	for _, l := range legacy {
		evidence[l.ServerID] = true
	}
	for _, srv := range servers {
		if srv.VolumeReady && !srv.DataDir {
			evidence[srv.ID] = true
		}
	}
	for _, srv := range servers {
		m := migrations[srv.ID]
		if m == nil || evidence[srv.ID] || !untouchedMigration(m) {
			continue
		}
		if err := db.SetMigration(ctx, srv.ID, nil); err != nil {
			return err
		}
		delete(migrations, srv.ID)
		logger.Warn("dropped a loop volume migration without legacy evidence; the server is not blocked", "server_id", srv.ID, "phase", m.Phase, "error_code", m.ErrorCode)
	}
	return nil
}

// untouchedMigration reports a row that has neither mounted a source,
// staged, reserved nor copied anything (detected through source_mounted,
// or failed before any of that).
func untouchedMigration(m *store.Migration) bool {
	switch m.Phase {
	case "detected", "stopping", "source_mounted", "failed":
	default:
		return false
	}
	return m.Source == "" && m.Staging == "" && !m.StagingIntent && m.StagingIdentity == "" && m.DataIdentity == "" && m.Reservation == 0 && m.BytesDone == 0
}

// migrationUnblocked reports the phases from switched on, where the server
// may start again (§ Behavior 4).
func migrationUnblocked(phase string) bool {
	switch phase {
	case "switched", "awaiting_start", "removing_image", "done":
		return true
	}
	return false
}

func modeName(m quota.Mode) string {
	switch m {
	case quota.ModeProjectQuota:
		return "project_quota"
	case quota.ModeProjectQuotaWithoutUserns:
		return "project_quota_without_userns"
	}
	return "measured"
}

// layoutManager wraps the data-directory manager with the D50 layout.
func layoutManager(dirs *datadir.Manager, db *store.Store, owner idmap.IDs, logger *slog.Logger, inUse func(context.Context, string) (bool, error)) *layout.Manager {
	return &layout.Manager{Volumes: dirs, Journal: db, Owner: owner, Logger: logger, InUse: inUse}
}

// runChecks computes SystemInfo.checks with the doctor's code (D29).
func runChecks(ctx context.Context, h hostFacts, root, dataRoot string, images docker.ImageDirs, s *storage, db *store.Store) []doctor.Check {
	f := doctor.Facts{QuotaMode: modeName(s.quota.Mode()), Probed: true, MemoryBytes: h.MemTotal, DockerReachable: true,
		Userland: h.Userland, DockerSettings: h.DockerSettings, THP: h.THP, Controllers: h.Controllers, ControllersKnown: h.ControllersKnown, Burst: h.Burst, Migrations: map[string]doctor.Migration{}}
	f.ImageDirs, f.ImageDoubt = imageFacts(root, dataRoot, images)
	if s.report.ProbeError == quota.ErrProbeIDConflict.Error() {
		f.ProbeConflict = true
	}
	if migrations, err := db.Migrations(ctx); err == nil {
		for id, m := range migrations {
			f.Migrations[id] = doctor.Migration{Phase: m.Phase, ErrorCode: m.ErrorCode}
		}
	}
	return doctor.Checks(f)
}

// legacyCount is SystemInfo.legacy_volume_count: servers whose migration is
// not done.
func legacyCount(ctx context.Context, db *store.Store) uint32 {
	migrations, err := db.Migrations(ctx)
	if err != nil {
		return 0
	}
	n := uint32(0)
	for _, m := range migrations {
		if m.Phase != "done" {
			n++
		}
	}
	return n
}
