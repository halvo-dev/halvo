package backups_test

import (
	"strings"
	"testing"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/jackc/pgx/v5"
)

func TestRecoveryPaginationBindsRotationAndKeepsGlobalCounts(t *testing.T) {
	w := setup(t)
	ctx := t.Context()
	r := w.repository(t)
	var copies []string
	for range 100 {
		copies = append(copies, ids.New(ids.BackupRepository))
	}
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 SELECT new_id,origin_server_id,origin_server_name,target_id,node_id,new_id,server_key,new_id,credential_password,'ready',bound_bytes,created_at FROM backups.repositories CROSS JOIN unnest($2::text[]) new_id WHERE id=$1`, r.ID, copies); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ConfigureRecovery(ctx, []byte(strings.Repeat("x", 32)), false); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repositories r SET recovery_key_wrapped=j.new_file,recovery_restic_key_id=$1,recovery_missing=false FROM backups.recovery_rotations j WHERE j.repository_id=r.id`, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.recovery_rotations SET state='done',new_password=NULL`); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ConfigureRecovery(ctx, []byte(strings.Repeat("y", 32)), true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.recovery_rotations SET error_code='backup_target_unavailable' WHERE repository_id=$1 AND state='started'`, r.ID); err != nil {
		t.Fatal(err)
	}
	limit := 100
	first, err := w.s.RecoveryStatus(ctx, w.subj, openapi.GetRecoveryStatusParams{Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	if first.Rotation == nil || first.Rotation.NextCursor == nil || len(first.Rotation.Repositories) != 100 || first.Rotation.Failed != 1 || first.Rotation.State != "partial" {
		t.Fatal("first rotation page/global status")
	}
	next, err := w.s.RecoveryStatus(ctx, w.subj, openapi.GetRecoveryStatusParams{Limit: &limit, Cursor: first.Rotation.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if next.Rotation == nil || next.Rotation.NextCursor != nil || len(next.Rotation.Repositories) != 1 || next.Rotation.Failed != first.Rotation.Failed || next.Rotation.OldFingerprint != first.Rotation.OldFingerprint || next.Rotation.NewFingerprint != first.Rotation.NewFingerprint {
		t.Fatal("last page lost global fields")
	}
	seen := map[string]bool{}
	for _, page := range []*openapi.RecoveryRotation{first.Rotation, next.Rotation} {
		for _, row := range page.Repositories {
			if seen[row.RepositoryId] {
				t.Fatal("duplicate cursor row")
			}
			seen[row.RepositoryId] = true
			if len(row.OpensWith) != 1 || row.OpensWith[0] != "old" {
				t.Fatal("started rotation lost old recovery access")
			}
		}
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.recovery_rotations SET state='done',new_password=NULL,error_code=NULL`); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ConfigureRecovery(ctx, []byte(strings.Repeat("z", 32)), true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.RecoveryStatus(ctx, w.subj, openapi.GetRecoveryStatusParams{Cursor: first.Rotation.NextCursor}); err == nil {
		t.Fatal("replaced-rotation cursor accepted")
	}
}

func TestGlobalOrphanListAndNodeTombstonePagination(t *testing.T) {
	w := setup(t)
	ctx := t.Context()
	r := w.repository(t)
	orphan := ids.New(ids.BackupRepository)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 SELECT $2,origin_server_id,origin_server_name,target_id,node_id,$2,server_key,$2,credential_password,'ready',bound_bytes,created_at FROM backups.repositories WHERE id=$1`, r.ID, orphan); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{r.ID, orphan, orphan} {
		if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,created_at) SELECT $1,id,server_id,'backup','succeeded',$3 FROM backups.repositories WHERE id=$2`, ids.New(ids.Backup), repo, w.p.Clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	onlyOrphans := true
	limit := 1
	first, err := w.s.ListAdminBackups(ctx, w.subj, openapi.ListAdminBackupsParams{Orphaned: &onlyOrphans, Limit: &limit, NodeId: &w.node})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Data) != 1 || !first.Data[0].Orphaned || first.Data[0].ServerId != nil || first.NextCursor == nil {
		t.Fatal("orphan projection or first page")
	}
	next, err := w.s.ListAdminBackups(ctx, w.subj, openapi.ListAdminBackupsParams{Orphaned: &onlyOrphans, Limit: &limit, NodeId: &w.node, Cursor: first.NextCursor})
	if err != nil || len(next.Data) != 1 || next.NextCursor != nil || next.Data[0].Id == first.Data[0].Id {
		t.Fatal("orphan continuation")
	}
	var owner string
	if w.p.Pool.QueryRow(ctx, `SELECT owner_id FROM servers.servers WHERE id=$1`, w.server).Scan(&owner) != nil {
		t.Fatal("owner")
	}
	second, _ := w.p.CreateServer(w.cookie, w.node, owner)
	if _, err := w.p.Pool.Exec(ctx, `UPDATE servers.servers SET deletion_state='forced',deletion_error_code=NULL WHERE id=ANY($1::text[])`, []string{w.server, second}); err != nil {
		t.Fatal(err)
	}
	tombstones, err := w.s.NodeTombstones(ctx, w.subj, w.node, openapi.ListNodeServerTombstonesParams{Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	if len(tombstones.Data) != 1 || tombstones.NextCursor == nil || tombstones.Data[0].DeletionErrorType != nil {
		t.Fatal("tombstone first page")
	}
	last, err := w.s.NodeTombstones(ctx, w.subj, w.node, openapi.ListNodeServerTombstonesParams{Limit: &limit, Cursor: tombstones.NextCursor})
	if err != nil || len(last.Data) != 1 || last.NextCursor != nil || last.Data[0].Id == tombstones.Data[0].Id {
		t.Fatal("tombstone continuation")
	}
}

func TestPruneTriggersAfterKnownForgetEvidence(t *testing.T) {
	w := setup(t)
	ctx := t.Context()
	r := w.repository(t)
	record := func(i int) {
		t.Helper()
		snapshot := strings.Repeat("a", 63) + string("0123456789abcdef"[i])
		if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at) VALUES($1,$2,$3,'known','succeeded',$4,$5)`, ids.New(ids.Backup), r.ID, w.server, snapshot, w.p.Clock.Now()); err != nil {
			t.Fatal(err)
		}
		if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.s.RecordForgetTx(ctx, tx, r.ID, snapshot) }); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 9 {
		record(i)
	}
	var queued int
	if w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE args->>'operation'='prune'`).Scan(&queued) != nil || queued != 0 {
		t.Fatal("prune before ten successful forgets")
	}
	record(9)
	if w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE args->>'operation'='prune'`).Scan(&queued) != nil || queued != 1 {
		t.Fatal("ten known forgets did not queue one prune")
	}
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.s.RecordForgetTx(ctx, tx, r.ID, strings.Repeat("f", 64)) }); err == nil {
		t.Fatal("unknown snapshot admitted to known forget bookkeeping")
	}
}

// AC: SPEC-0006 AC-27
func TestBackupAdmissionChecksRepositoryTargetAndDiskReserve(t *testing.T) {
	w := setup(t)
	ctx := t.Context()
	r := w.repository(t)
	admit := func() error {
		return db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.s.AdmitStorageTx(ctx, tx, r.ID) })
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repositories SET used_bytes=bound_bytes WHERE id=$1`, r.ID); err != nil {
		t.Fatal(err)
	}
	if admit() == nil {
		t.Fatal("repository bound admitted")
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repositories SET used_bytes=0 WHERE id=$1`, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.targets SET max_bytes=1073741824,used_bytes=1073741824 WHERE id=$1`, w.target); err != nil {
		t.Fatal(err)
	}
	if admit() == nil {
		t.Fatal("target maximum admitted")
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.targets SET used_bytes=0,min_free_bytes=9223372036854775807 WHERE id=$1`, w.target); err != nil {
		t.Fatal(err)
	}
	if admit() == nil {
		t.Fatal("filesystem reserve admitted")
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.targets SET min_free_bytes=0 WHERE id=$1`, w.target); err != nil {
		t.Fatal(err)
	}
	if err := admit(); err != nil {
		t.Fatal(err)
	}
}
