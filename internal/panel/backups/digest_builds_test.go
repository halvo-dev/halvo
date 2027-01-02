package backups_test

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// digestWorld is exportWorld on a node with after_backup. Its first backup
// succeeded before the setting was turned on.
type digestWorld struct{ *exportWorld }

func newDigestWorld(t *testing.T) *digestWorld {
	t.Helper()
	w := &digestWorld{newExportWorld(t)}
	w.exec(t, `UPDATE infra.nodes SET backup_archive_digest='after_backup' WHERE id=$1`, w.node)
	w.exec(t, `UPDATE servers.servers SET backup_limit=20 WHERE id=$1`, w.server)
	return w
}

// succeed creates a backup that succeeds with a snapshot of its own.
func (w *digestWorld) succeed(t *testing.T) string {
	t.Helper()
	w.exec(t, `UPDATE backups.backups SET snapshot_id=md5(id)||md5(id) WHERE snapshot_id=$1`, strings.Repeat("a", 64))
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	return b.Id
}

// sweep runs the minute sweep while the node is connected.
func (w *digestWorld) sweep(t *testing.T) {
	t.Helper()
	w.exec(t, `UPDATE infra.nodes SET last_seen_at=$2 WHERE id=$1`, w.node, w.p.Clock.Now())
	if err := w.s.SweepOperations(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// build is the state of the build of a backup: "-" without one, "waiting" or
// the ID of its download, and its attempts.
func (w *digestWorld) build(t *testing.T, backup string) (download string, attempts string) {
	t.Helper()
	got := w.str(t, `SELECT coalesce((SELECT coalesce(download_id,'waiting')||' '||attempts FROM backups.digest_builds WHERE backup_id=$1),'- 0')`, backup)
	download, attempts, _ = strings.Cut(got, " ")
	return download, attempts
}

func (w *digestWorld) wantBuild(t *testing.T, when, backup, want string) {
	t.Helper()
	download, attempts := w.build(t, backup)
	if strings.HasPrefix(download, "bdl_") {
		download = "running"
	}
	if got := download + " " + attempts; got != want {
		t.Fatalf("%s: the build is %q, want %q", when, got, want)
	}
}

// started sweeps, delivers the Prepare of the build and lets the node build.
func (w *digestWorld) started(t *testing.T, backup string) (download string, cmd *daemonv1.Command) {
	t.Helper()
	w.sweep(t)
	download, _ = w.build(t, backup)
	if !strings.HasPrefix(download, "bdl_") {
		t.Fatalf("no build runs: %s", download)
	}
	if cmd = w.deliver(t, download); cmd == nil {
		t.Fatal("the Prepare was not sent")
	}
	w.progress(t, download, 0)
	w.lease(t, cmd, leaseStarted)
	w.result(t, cmd.CommandId, "")
	return download, cmd
}

func (w *digestWorld) wantBackup(t *testing.T, id, digest string) {
	t.Helper()
	b, err := w.s.Get(t.Context(), w.subj, w.server, id)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	if b.ArchiveSha256 != nil {
		got = *b.ArchiveSha256
	}
	if b.State != "succeeded" || b.ErrorType != nil || got != digest || (b.ArchiveSha256At != nil) != (digest != "") {
		t.Fatalf("backup %+v, want the digest %q", b, digest)
	}
}

// A backup that succeeds on a node with after_backup gets its export and its
// digest without a grant: no token, no download, no activity entry, and only
// one Prepare. The backup before the setting gets none.
//
// Task: TASK-0637 AC-02 (SPEC-0006 AC-72)
func TestDigestAfterBackup(t *testing.T) {
	w := newDigestWorld(t)
	backup := w.succeed(t)
	w.wantBuild(t, "before the sweep", backup, "waiting 0")
	w.wantBuild(t, "an older backup", w.backup.Id, "- 0")
	w.sweep(t)
	download, _ := w.build(t, backup)
	cmd := w.deliver(t, download)
	p := cmd.GetPrepareBackupDownload()
	if p.GetDownloadId() != download || p.GetBackupId() != backup || p.GetServerId() != w.server || len(p.GetSnapshotId()) != 64 || !p.GetResumableExport() ||
		p.GetLease().GetDurationSeconds() != 6*3600 || p.GetLease().GetLeaseId() == "" || !p.GetExpiresAt().AsTime().Equal(cmd.GetExpiresAt().AsTime()) ||
		!regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`).MatchString(p.GetTokenJti()) {
		t.Fatalf("Prepare %v", p)
	}
	// Another node cannot answer for it (S-04).
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	if _, err := w.p.App.NodeLink.ProcessOperation(t.Context(), other.NodeID, 1, &daemonv1.OperationEvent{Seq: 1, Epoch: 1,
		Event: &daemonv1.OperationEvent_ExportReady{ExportReady: &daemonv1.BackupExportReady{DownloadId: download, ExportId: "e1", SizeBytes: 1, Sha256: digestTree}}}); err != nil {
		t.Fatal(err)
	}
	w.wantBackup(t, backup, "")
	refused := func() int { return strings.Count(w.p.Logs.String(), "invalid OperationEvent rejected") }
	before := refused()
	w.progress(t, download, 0)
	w.lease(t, cmd, leaseStarted)
	w.result(t, cmd.CommandId, "")
	w.p.Clock.Advance(time.Hour)
	w.progress(t, download, 1000)
	w.sweep(t)
	w.wantBuild(t, "an hour into the build", backup, "running 1")
	w.ready(t, download)
	w.lease(t, cmd, leaseEnded)
	if refused() != before {
		t.Error("an event of the build was refused")
	}
	w.wantBackup(t, backup, digestTree)
	w.wantBuild(t, "after the digest", backup, "- 0")
	w.sweep(t)
	if n := len(w.commands(t, download)); n != 1 {
		t.Errorf("%d Prepares", n)
	}
	for what, query := range map[string]string{
		"downloads":       `SELECT count(*)::text FROM backups.downloads`,
		"download events": `SELECT count(*)::text FROM activity.events WHERE event='server:backup.download'`,
		"open leases":     `SELECT count(*)::text FROM backups.repository_leases WHERE kind='download' AND ended_at IS NULL`,
	} {
		if n := w.str(t, query); n != "0" {
			t.Errorf("%s %s", n, what)
		}
	}
}

// Nothing is built by default, for a node without exports or without room for
// any, and for a failed backup.
//
// Task: TASK-0637 AC-02 AC-03
func TestNoDigestAfterBackup(t *testing.T) {
	w := newDigestWorld(t)
	reset := func() {
		w.exec(t, `UPDATE infra.nodes SET backup_archive_digest='after_backup',backup_export_max_bytes=NULL,supports_backup_exports=true WHERE id=$1`, w.node)
	}
	for _, c := range []struct{ name, set string }{
		{"on_download", `backup_archive_digest='on_download'`},
		{"exports off", `backup_export_max_bytes=0`},
		{"node without it", `supports_backup_exports=false`},
	} {
		w.exec(t, `UPDATE infra.nodes SET `+c.set+` WHERE id=$1`, w.node)
		w.wantBuild(t, c.name, w.succeed(t), "- 0")
		reset()
	}
	w.exec(t, `UPDATE infra.nodes SET backup_export_max_bytes=1 WHERE id=$1`, w.node)
	failed := w.createBackup(t, false)
	w.result(t, w.deliverBackup(t, failed).CommandId, "backup_failed")
	w.wantBuild(t, "a failed backup", failed.Id, "- 0")

	// A node rolled back to an older daemon after the backup is not asked.
	backup := w.succeed(t)
	w.exec(t, `UPDATE infra.nodes SET contract_version='v1.12' WHERE id=$1`, w.node)
	w.sweep(t)
	w.wantBuild(t, "an older daemon", backup, "waiting 0")
}

// A build waits while the node serves a download somebody asked for, and for
// the build before it. It takes no place in the limit of downloads.
//
// Task: TASK-0637 AC-02
func TestDigestBuildWaitsBehindDownloads(t *testing.T) {
	w := newDigestWorld(t)
	first, second := w.succeed(t), w.succeed(t)
	id := w.create(t)
	w.sweep(t)
	w.wantBuild(t, "a download is not delivered yet", first, "waiting 0")
	cmd := w.deliver(t, id)
	w.progress(t, id, 0)
	w.lease(t, cmd, leaseStarted)
	w.result(t, cmd.CommandId, "")
	w.p.Clock.Advance(time.Hour)
	w.sweep(t)
	w.wantBuild(t, "a download is being built", first, "waiting 0")
	w.failed(t, id, "operation_interrupted")
	w.lease(t, cmd, leaseEnded)
	download, build := w.started(t, first)
	w.p.Clock.Advance(time.Minute)
	w.sweep(t)
	w.wantBuild(t, "another build runs", second, "waiting 0")
	w.create(t)
	w.create(t) // two for each server, beside the build
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: strings.TrimSuffix(w.path(""), "s/"), Cookie: w.cookie}); res.Status != http.StatusTooManyRequests {
		t.Fatalf("third download: %d %s", res.Status, res.Body)
	}
	w.ready(t, download)
	w.lease(t, build, leaseEnded)
	w.wantBackup(t, first, digestTree)
	w.sweep(t)
	w.wantBuild(t, "two downloads are open", second, "waiting 0")
	w.p.Clock.Advance(6 * time.Minute) // nobody delivered them
	w.sweep(t)
	w.wantBuild(t, "the node is idle", second, "running 1")
}

// A build that fails never fails its backup. It is tried three times, 15
// minutes apart; then the backup keeps no digest. A node that streams instead
// says so with the end of the unused token.
//
// Task: TASK-0637 AC-02 (SPEC-0006 AC-72)
func TestDigestBuildFailures(t *testing.T) {
	event := func(code string) func(*testing.T, *digestWorld, string) {
		return func(t *testing.T, w *digestWorld, backup string) {
			download, cmd := w.started(t, backup)
			w.failed(t, download, code)
			w.lease(t, cmd, leaseEnded)
		}
	}
	for name, fail := range map[string]func(*testing.T, *digestWorld, string){
		"over the budget": event("backup_storage_limit"),
		"disk full":       event("disk_reserve_exceeded"),
		"interrupted":     event("operation_interrupted"),
		"refused Prepare": func(t *testing.T, w *digestWorld, backup string) {
			w.sweep(t)
			download, _ := w.build(t, backup)
			w.result(t, w.deliver(t, download).GetCommandId(), "rate_limited")
		},
		"not delivered": func(t *testing.T, w *digestWorld, backup string) {
			w.sweep(t)
			w.p.Clock.Advance(6 * time.Minute)
			w.sweep(t)
		},
		"streamed": func(t *testing.T, w *digestWorld, backup string) {
			w.sweep(t)
			download, _ := w.build(t, backup)
			cmd := w.deliver(t, download)
			w.result(t, cmd.CommandId, "")
			w.lease(t, cmd, leaseStarted)
			w.wantBuild(t, "before the token expires", backup, "running "+w.str(t, `SELECT attempts::text FROM backups.digest_builds WHERE backup_id=$1`, backup))
			w.failed(t, download, "token_expired")
			w.lease(t, cmd, leaseEnded)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newDigestWorld(t)
			backup := w.succeed(t)
			for _, after := range []string{"waiting 1", "waiting 2", "- 0"} {
				fail(t, w, backup)
				w.wantBuild(t, "after the failure", backup, after)
				w.wantBackup(t, backup, "")
				w.p.Clock.Advance(14 * time.Minute)
				w.sweep(t)
				w.wantBuild(t, "too early", backup, after)
				w.p.Clock.Advance(time.Minute)
			}
			w.sweep(t)
			w.wantBuild(t, "given up", backup, "- 0")
		})
	}
}

// A build whose node enrolled again, or whose lease is over without a word
// about the export, is not running any more.
//
// Task: TASK-0637 AC-02
func TestLostDigestBuild(t *testing.T) {
	for name, lose := range map[string]func(*testing.T, *digestWorld, string, *daemonv1.Command){
		"enrolled again": func(t *testing.T, w *digestWorld, _ string, _ *daemonv1.Command) {
			w.exec(t, `UPDATE infra.nodes SET enrollment_epoch=2 WHERE id=$1`, w.node)
		},
		"lease ended": func(t *testing.T, w *digestWorld, _ string, cmd *daemonv1.Command) {
			w.lease(t, cmd, leaseEnded)
			w.p.Clock.Advance(10 * time.Minute)
			w.sweep(t)
			w.p.Clock.Advance(time.Second)
		},
		"lease expired": func(t *testing.T, w *digestWorld, backup string, _ *daemonv1.Command) {
			w.p.Clock.Advance(6*time.Hour + 2*time.Minute)
			w.sweep(t)
			w.wantBuild(t, "within the lease", backup, "running 1")
			w.p.Clock.Advance(time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newDigestWorld(t)
			backup := w.succeed(t)
			_, cmd := w.started(t, backup)
			lose(t, w, backup, cmd)
			w.wantBuild(t, "before the sweep", backup, "running 1")
			w.sweep(t)
			w.wantBuild(t, "after the sweep", backup, "waiting 1")
			w.wantBackup(t, backup, "")
		})
	}
}

// A backup whose digest is not wanted any more is forgotten, also when its
// Prepare waits for its delivery.
//
// Task: TASK-0637 AC-02
func TestDigestBuildNotWantedAnyMore(t *testing.T) {
	for name, set := range map[string]string{
		"setting off":         `UPDATE infra.nodes SET backup_archive_digest='on_download' WHERE id=(SELECT node_id FROM servers.servers WHERE id=(SELECT server_id FROM backups.backups WHERE id=$1))`,
		"exports off":         `UPDATE infra.nodes SET backup_export_max_bytes=0 WHERE id=(SELECT node_id FROM servers.servers WHERE id=(SELECT server_id FROM backups.backups WHERE id=$1))`,
		"backup deleted":      `UPDATE backups.backups SET deleted_at=now() WHERE id=$1`,
		"digest known":        `UPDATE backups.backups SET archive_sha256=repeat('b',64),archive_sha256_at=now() WHERE id=$1`,
		"a day without start": `UPDATE backups.digest_builds SET created_at=created_at-interval '1 day' WHERE backup_id=$1`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newDigestWorld(t)
			waiting := w.succeed(t)
			w.exec(t, set, waiting)
			w.sweep(t)
			w.wantBuild(t, "waiting", waiting, "- 0")
		})
	}
	for name, set := range map[string]string{
		"setting off":     `UPDATE infra.nodes SET backup_archive_digest='on_download' WHERE id=(SELECT node_id FROM servers.servers WHERE id=(SELECT server_id FROM backups.backups WHERE id=$1))`,
		"exports off":     `UPDATE infra.nodes SET backup_export_max_bytes=0 WHERE id=(SELECT node_id FROM servers.servers WHERE id=(SELECT server_id FROM backups.backups WHERE id=$1))`,
		"backup deleted":  `UPDATE backups.backups SET deleted_at=now() WHERE id=$1`,
		"backup deleting": `UPDATE backups.backups SET deletion_state='failed' WHERE id=$1`,
	} {
		t.Run(name+" before the delivery", func(t *testing.T) {
			w := newDigestWorld(t)
			backup := w.succeed(t)
			w.sweep(t)
			download, _ := w.build(t, backup)
			w.exec(t, set, backup)
			if cmd := w.deliver(t, download); cmd != nil {
				t.Fatalf("sent %v", cmd)
			}
			if got := w.str(t, `SELECT state FROM backups.operation_commands WHERE operation_id=$1`, download); got != "failed" {
				t.Errorf("the command is %s", got)
			}
			w.p.Clock.Advance(15 * time.Minute)
			w.sweep(t)
			if download, _ := w.build(t, backup); strings.HasPrefix(download, "bdl_") {
				t.Error("asked again")
			}
		})
	}
}

// What refuses a download of a user puts a build off without an attempt, and
// an offline node is not asked at all.
//
// Task: TASK-0637 AC-02
func TestDigestBuildPutOff(t *testing.T) {
	for name, c := range map[string]struct{ set, reset string }{
		"maintenance":        {`UPDATE infra.nodes SET maintenance_mode=true`, `UPDATE infra.nodes SET maintenance_mode=false`},
		"suspended server":   {`UPDATE servers.servers SET suspended_at=now()`, `UPDATE servers.servers SET suspended_at=NULL`},
		"repository in use":  {`UPDATE backups.repositories SET exclusive_op='prune'`, `UPDATE backups.repositories SET exclusive_op=NULL`},
		"backup is deleting": {`UPDATE backups.backups SET deletion_state='failed'`, `UPDATE backups.backups SET deletion_state=NULL`},
		"another is deleting": {`UPDATE backups.backups SET deletion_state='pending' WHERE id NOT IN (SELECT backup_id FROM backups.digest_builds)`,
			`UPDATE backups.backups SET deletion_state=NULL`},
		"prune waits": {`INSERT INTO river_job(state,attempt,max_attempts,kind,args,queue,priority) SELECT 'retryable',1,25,'backups.infrastructure',jsonb_build_object('operation','prune','repository_id',id),'default',1 FROM backups.repositories`,
			`DELETE FROM river_job WHERE args->>'operation'='prune'`},
		"transfer": {`INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,state,take_node_local_repository,start_on_completion,created_at) SELECT 'trf_'||repeat('0',26),id,node_id,(SELECT id FROM infra.nodes WHERE name='other'),'pending',false,false,now() FROM servers.servers`,
			`DELETE FROM servers.transfers`},
	} {
		t.Run(name, func(t *testing.T) {
			w := newDigestWorld(t)
			w.p.EnrollNode("other")
			backup := w.succeed(t)
			w.exec(t, c.set)
			w.sweep(t)
			w.wantBuild(t, "refused", backup, "waiting 0")
			w.exec(t, c.reset)
			w.sweep(t)
			w.wantBuild(t, "too early", backup, "waiting 0")
			w.p.Clock.Advance(5 * time.Minute)
			w.sweep(t)
			w.wantBuild(t, "allowed again", backup, "running 1")
		})
	}
	w := newDigestWorld(t)
	backup := w.succeed(t)
	w.exec(t, `UPDATE infra.nodes SET last_seen_at=$2 WHERE id=$1`, w.node, w.p.Clock.Now().Add(-time.Hour))
	if err := w.s.SweepOperations(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.wantBuild(t, "offline", backup, "waiting 0")
}

// A backup that is put off does not use up the minute of its node.
//
// Task: TASK-0637 AC-02
func TestDigestBuildAfterOneThatIsPutOff(t *testing.T) {
	w := newDigestWorld(t)
	first, second := w.succeed(t), w.succeed(t)
	w.exec(t, `UPDATE backups.digest_builds SET next_at=next_at-interval '1 second' WHERE backup_id=$1`, first)
	w.exec(t, `UPDATE backups.backups SET deletion_state='failed' WHERE id=$1`, first)
	w.sweep(t)
	w.wantBuild(t, "deleting", first, "waiting 0")
	w.wantBuild(t, "the next one", second, "running 1")
}

// Two sweeps at once start one build on a node: the second one waits for the
// node before it looks for open downloads.
//
// Task: TASK-0637 AC-02
func TestDigestBuildsOfConcurrentSweeps(t *testing.T) {
	w := newDigestWorld(t)
	w.succeed(t)
	w.succeed(t)
	w.exec(t, `UPDATE infra.nodes SET last_seen_at=$2 WHERE id=$1`, w.node, w.p.Clock.Now())
	pool, ready, release := pausedPool(w.p, 1, containing("SELECT b.id,v.id,b.repository_id FROM backups.digest_builds"))
	paused := *w.s
	paused.Pool = pool
	errFirst, errSecond := raceLocks(t, w.p, ready, release,
		func() error { return paused.SweepOperations(context.Background()) },
		func() error { return w.s.SweepOperations(context.Background()) })
	if errFirst != nil || errSecond != nil {
		t.Fatal(errFirst, errSecond)
	}
	if n := w.str(t, `SELECT count(*)::text FROM backups.digest_builds WHERE download_id IS NOT NULL`); n != "1" {
		t.Errorf("%s builds run", n)
	}
}

// Events of the node after a new enrollment do not answer for a build of the
// enrollment before (S-04).
//
// Task: TASK-0637 AC-02
func TestDigestOfAnotherEnrollment(t *testing.T) {
	w := newDigestWorld(t)
	backup := w.succeed(t)
	download, _ := w.started(t, backup)
	w.exec(t, `UPDATE infra.nodes SET enrollment_epoch=2 WHERE id=$1`, w.node)
	for seq, e := range []*daemonv1.OperationEvent{
		{Event: &daemonv1.OperationEvent_ExportReady{ExportReady: &daemonv1.BackupExportReady{DownloadId: download, ExportId: "e1", SizeBytes: 1, Sha256: digestTree}}},
		{Event: &daemonv1.OperationEvent_Download{Download: &daemonv1.BackupDownloadOutcome{DownloadId: download, ServerId: w.server, ErrorCode: "backup_failed"}}},
	} {
		e.Epoch, e.Seq = 2, uint64(seq+1)
		if _, err := w.p.App.NodeLink.ProcessOperation(t.Context(), w.node, 2, e); err != nil {
			t.Fatal(err)
		}
	}
	w.wantBackup(t, backup, "")
	w.wantBuild(t, "after foreign events", backup, "running 1")
}

// rotation is a server that may keep one backup: every new one replaces the one
// before, which has to be forgotten before the next.
func (w *digestWorld) rotation(t *testing.T) {
	t.Helper()
	w.exec(t, `UPDATE servers.servers SET backup_limit=1 WHERE id=$1`, w.server)
	w.exec(t, `UPDATE backups.backups SET snapshot_id=md5(id)||md5(id)`)
}

// scheduled creates the next scheduled backup.
func (w *digestWorld) scheduled(t *testing.T) (openapi.Backup, error) {
	t.Helper()
	return w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{Rotate: true, Scheduled: true})
}

func (w *digestWorld) forget(t *testing.T, backup string) error {
	t.Helper()
	return w.s.Work(t.Context(), backups.JobArgs{Operation: "forget_backup", CommandID: backup})
}

// A build does not take the repository from a deletion that waits for it, so
// the next scheduled backup finds its place. Being put off costs no attempt.
//
// Task: TASK-0637 AC-02
func TestDigestBuildWaitsBehindADeletion(t *testing.T) {
	w := newDigestWorld(t)
	w.rotation(t)
	b, err := w.scheduled(t)
	if err != nil {
		t.Fatal(err)
	}
	cmd := w.deliverBackup(t, b)
	if err := w.forget(t, w.backup.Id); err == nil {
		t.Fatal("forgotten beside a running backup")
	}
	w.succeedBackup(t, b, cmd, false)
	w.sweep(t)
	w.wantBuild(t, "the old backup is not forgotten yet", b.Id, "waiting 0")
	if err := w.forget(t, w.backup.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.scheduled(t); err != nil {
		t.Fatalf("the next scheduled backup: %v", err)
	}
}

// The deletion was asked for between the start of a build and its delivery.
//
// Task: TASK-0637 AC-02
func TestDigestBuildGivesWayBeforeItsDelivery(t *testing.T) {
	w := newDigestWorld(t)
	backup := w.succeed(t)
	w.sweep(t)
	download, _ := w.build(t, backup)
	if err := w.s.Delete(t.Context(), w.subj, w.server, w.backup.Id, false); err != nil {
		t.Fatal(err)
	}
	if cmd := w.deliver(t, download); cmd != nil {
		t.Fatalf("sent %v", cmd)
	}
	w.wantBuild(t, "after the delivery", backup, "waiting 0")
	if err := w.forget(t, w.backup.Id); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(5 * time.Minute)
	w.sweep(t)
	w.wantBuild(t, "after the deletion", backup, "running 1")
}

// A build that already runs is stopped as soon as only it keeps a deletion from
// the repository, so it costs no scheduled backup either. The lease ends with
// the word of the node, never before.
//
// Task: TASK-0637 AC-02
func TestDeletionStopsTheDigestBuild(t *testing.T) {
	w := newDigestWorld(t)
	w.rotation(t)
	first, err := w.scheduled(t)
	if err != nil {
		t.Fatal(err)
	}
	w.succeedBackup(t, first, w.deliverBackup(t, first), false)
	if err := w.forget(t, w.backup.Id); err != nil {
		t.Fatal(err)
	}
	for _, id := range w.drops(t) { // of the forgotten backup
		w.result(t, id, "")
	}
	w.p.Clock.Advance(5 * time.Minute)
	download, prepare := w.started(t, first.Id)
	w.p.Clock.Advance(time.Hour)
	w.exec(t, `UPDATE backups.backups SET snapshot_id=md5(id)||md5(id)`)

	second, err := w.scheduled(t)
	if err != nil {
		t.Fatal(err)
	}
	backup := w.deliverBackup(t, second)
	if err := w.forget(t, first.Id); err == nil || len(w.drops(t)) != 0 {
		t.Fatal("the build is stopped although the backup still holds the repository", err)
	}
	w.succeedBackup(t, second, backup, false)
	for range 2 {
		if err := w.forget(t, first.Id); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			t.Fatalf("beside the build: %v", err)
		}
	}
	drops := w.drops(t)
	if len(drops) != 1 {
		t.Fatalf("%d commands", len(drops))
	}
	d := w.drop(t, drops[0]).GetDropBackupExport()
	if d.GetServerId() != w.server || d.GetBackupId() != first.Id {
		t.Fatal(d)
	}
	if err := w.forget(t, first.Id); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
		t.Fatalf("before the node reports the end: %v", err)
	}
	w.failed(t, download, "operation_interrupted")
	w.lease(t, prepare, leaseEnded)
	w.result(t, drops[0], "")
	if n := len(w.drops(t)); n != 0 {
		t.Errorf("%d commands are left", n)
	}
	if err := w.forget(t, first.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.scheduled(t); err != nil {
		t.Fatalf("the next scheduled backup: %v", err)
	}
}

// Deleting all backups answers at once, and the build that nobody asked for is
// stopped for the next try. The build has used its attempt.
//
// Task: TASK-0637 AC-02
func TestDeleteAllStopsTheDigestBuild(t *testing.T) {
	w := newDigestWorld(t)
	backup := w.succeed(t)
	download, prepare := w.started(t, backup)
	if err := w.s.DeleteAll(t.Context(), w.subj, w.server); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
		t.Fatal(err)
	}
	drops := w.drops(t)
	if len(drops) != 1 {
		t.Fatalf("%d commands", len(drops))
	}
	w.failed(t, download, "operation_interrupted")
	w.wantBuild(t, "stopped", backup, "waiting 1")
	w.lease(t, prepare, leaseEnded)
	// Nothing is left to stop: the command ends without the node.
	if cmd := w.drop(t, drops[0]); cmd != nil || len(w.drops(t)) != 0 {
		t.Errorf("sent %v, %d commands left", cmd, len(w.drops(t)))
	}
	if err := w.s.DeleteAll(t.Context(), w.subj, w.server); err != nil {
		t.Fatal(err)
	}
}

// The job that forgets the backups a transfer left out needs the repository in
// the same way.
//
// Task: TASK-0637 AC-02
func TestForgetAfterATransferStopsTheDigestBuild(t *testing.T) {
	w := newDigestWorld(t)
	backup := w.succeed(t)
	w.started(t, backup)
	w.exec(t, `UPDATE backups.targets SET kind='node_local',root=NULL,gateway_url=NULL WHERE id=$1`, w.target)
	w.exec(t, `UPDATE backups.backups SET deletion_state='pending' WHERE id=$1`, w.backup.Id)
	err := w.s.Work(t.Context(), backups.JobArgs{Operation: "forget_transferred", CommandID: "trf_1", BackupIDs: []string{w.backup.Id},
		RepositoryID: w.str(t, `SELECT repository_id FROM backups.backups WHERE id=$1`, backup)})
	if problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
		t.Fatal(err)
	}
	if n := len(w.drops(t)); n != 1 {
		t.Errorf("%d commands", n)
	}
}

// Stopping a build would also cancel the download of a user of the same backup.
// It waits for it, also when a stream outlives its token.
//
// Task: TASK-0637 AC-02
func TestDigestBuildIsNotStoppedBelowADownload(t *testing.T) {
	w := newDigestWorld(t)
	backup := w.succeed(t)
	_, prepare := w.started(t, backup)
	if err := w.s.DeleteAll(t.Context(), w.subj, w.server); err == nil {
		t.Fatal("deleted beside a build")
	}
	stop := w.drops(t)[0]
	w.backup.Id = backup
	id := w.create(t)
	if cmd := w.drop(t, stop); cmd != nil {
		t.Fatal("stopped before the delivery of a download")
	}
	stream := w.deliver(t, id)
	w.result(t, stream.CommandId, "")
	w.lease(t, stream, leaseStarted)
	w.p.Clock.Advance(time.Hour)
	w.sweep(t)
	if cmd := w.drop(t, stop); cmd != nil {
		t.Fatal("stopped below a stream")
	}
	w.lease(t, stream, leaseEnded)
	if cmd := w.drop(t, stop); cmd == nil {
		t.Fatal("not stopped after the download")
	}
	w.lease(t, prepare, leaseEnded)
}

// offlineSender has no connection to the node.
type offlineSender struct{}

func (offlineSender) SendEpoch(context.Context, string, int64, *daemonv1.Command) error {
	return errors.New("not connected")
}

// A Prepare that was built but never handed to a connection cannot run on the
// node, so its lease ends when the command expires. One that was sent once may
// run, whatever became of the later sends: its lease stays for its whole time.
//
// Task: TASK-0637 AC-02
func TestUndeliveredPrepareReleasesTheRepository(t *testing.T) {
	for name, prepare := range map[string]func(*testing.T, *digestWorld) string{
		"digest build": func(t *testing.T, w *digestWorld) string {
			backup := w.succeed(t)
			w.sweep(t)
			download, _ := w.build(t, backup)
			return download
		},
		"download": func(t *testing.T, w *digestWorld) string { return w.create(t) },
	} {
		for _, sent := range []bool{false, true} {
			t.Run(name+map[bool]string{false: " never sent", true: " sent once"}[sent], func(t *testing.T) {
				w := newDigestWorld(t)
				download := prepare(t, w)
				if sent {
					w.deliver(t, download)
				}
				w.s.Sender = offlineSender{}
				for range 2 {
					if err := w.s.DeliverOperation(t.Context(), w.commands(t, download)[0]); err == nil {
						t.Fatal("delivered")
					}
				}
				w.sweep(t)
				if n := w.openLeases(t, download); n != "1" {
					t.Fatalf("%s leases before the expiry", n)
				}
				w.p.Clock.Advance(6 * time.Minute)
				w.sweep(t)
				err := w.s.DeleteAll(t.Context(), w.subj, w.server)
				if left := w.openLeases(t, download); (left == "1") != sent || (err != nil) != sent {
					t.Errorf("%s leases after the expiry, deleting says %v", left, err)
				}
			})
		}
	}
}

// Running builds of a deleted account keep their place in the limit of their
// server; a digest build takes none, also when its own row is gone while its
// lease still runs.
//
// Task: TASK-0637 AC-02
func TestDownloadLimitWithoutTheirRows(t *testing.T) {
	w := newDigestWorld(t)
	backup := w.succeed(t)
	digest, _ := w.started(t, backup)
	w.exec(t, `DELETE FROM backups.digest_builds WHERE backup_id=$1`, backup)
	if n := w.openLeases(t, digest); n != "1" {
		t.Fatalf("%s leases of the digest build", n)
	}
	w.p.CreateUser("left", false)
	w.building(t)
	w.building(t)
	w.exec(t, `UPDATE backups.downloads SET user_id=(SELECT id FROM auth.users WHERE username='left')`)
	w.exec(t, `DELETE FROM auth.users WHERE username='left'`)
	if n := w.str(t, `SELECT count(*)::text FROM backups.downloads`); n != "0" {
		t.Fatalf("%s downloads", n)
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: strings.TrimSuffix(w.path(""), "s/"), Cookie: w.cookie}); res.Status != http.StatusTooManyRequests {
		t.Fatalf("third download: %d %s", res.Status, res.Body)
	}
}

// local puts the repository on the node, where the panel cannot measure the
// size of a restore itself.
func (w *digestWorld) local(t *testing.T) {
	t.Helper()
	w.exec(t, `UPDATE backups.targets SET kind='node_local',root=NULL,gateway_url=NULL WHERE id=$1`, w.target)
}

// wantWaiting delivers a restore that has to wait for a build.
func (w *digestWorld) wantWaiting(t *testing.T, restore string) {
	t.Helper()
	var snooze *river.JobSnoozeError
	if err := w.s.DeliverOperation(t.Context(), operationID(t, w.world, restore)); !errors.As(err, &snooze) {
		t.Fatalf("beside a build: %v", err)
	}
	if got := w.str(t, `SELECT state||' '||coalesce(error_code,'-') FROM backups.restores WHERE id=$1`, restore); got != "pending -" {
		t.Fatalf("the restore is %s", got)
	}
}

// wantRestored lets the node measure the restore and expects its command.
func (w *digestWorld) wantRestored(t *testing.T, restore string) {
	t.Helper()
	sender := &operationSender{}
	w.s.Sender = sender
	command := operationID(t, w.world, restore)
	_ = w.s.DeliverOperation(t.Context(), command)
	stats := w.str(t, `SELECT coalesce(max(command_id),'') FROM backups.management_commands WHERE effect='restore-size/'||$1`, restore)
	if stats == "" {
		t.Fatal("the node is not asked for the size of the restore")
	}
	res := &daemonv1.CommandResult{CommandId: stats, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, Management: &daemonv1.ManagementOutcome{RestoreSizeBytes: 1 << 20}}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}}); err != nil {
		t.Fatal(err)
	}
	_ = w.s.DeliverOperation(t.Context(), command)
	if sender.cmd.GetRestoreBackup().GetRestoreId() != restore {
		t.Fatalf("sent %v", sender.cmd)
	}
}

func (w *digestWorld) restore(t *testing.T, backup string) string {
	t.Helper()
	r, err := w.s.Restore(t.Context(), w.subj, w.server, backup, "replace", false)
	if err != nil {
		t.Fatal(err)
	}
	return r.Id
}

// The size of a restore in a node_local repository goes before a build. One that
// runs is stopped and the restore waits for its end; it does not fail for the
// sake of a digest. The same holds for a server that is created from a backup.
//
// Task: TASK-0637 AC-02
func TestRestoreStopsTheDigestBuild(t *testing.T) {
	for name, admit := range map[string]func(*testing.T, *digestWorld, string) string{
		"restore": func(t *testing.T, w *digestWorld, backup string) string { return w.restore(t, backup) },
		"new server": func(t *testing.T, w *digestWorld, backup string) string {
			res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.cookie,
				Body: map[string]any{"name": "from backup", "node_id": w.node, "egg": "halvo-test-server", "from_backup_id": backup, "limits": map[string]int{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}}})
			if res.Status != http.StatusCreated {
				t.Fatalf("%d %s", res.Status, res.Body)
			}
			var created openapi.Server
			res.JSON(t, &created)
			w.result(t, w.str(t, `SELECT id FROM servers.commands WHERE server_id=$1 AND action='create'`, created.Id), "")
			w.exec(t, `UPDATE servers.servers SET runtime_state='offline' WHERE id=$1`, created.Id)
			return w.str(t, `SELECT id FROM backups.restores WHERE server_id=$1`, created.Id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newDigestWorld(t)
			w.local(t)
			backup := w.succeed(t)
			download, prepare := w.started(t, backup)
			restore := admit(t, w, backup)
			w.wantWaiting(t, restore)
			w.wantWaiting(t, restore)
			drops := w.drops(t)
			if len(drops) != 1 {
				t.Fatalf("%d commands", len(drops))
			}
			if d := w.drop(t, drops[0]).GetDropBackupExport(); d.GetBackupId() != backup {
				t.Fatal(d)
			}
			w.failed(t, download, "operation_interrupted")
			w.lease(t, prepare, leaseEnded)
			w.wantRestored(t, restore)
		})
	}
}

// No build starts while a restore waits for its server to stop, or while a
// server is being created from a backup.
//
// Task: TASK-0637 AC-02
func TestDigestBuildWaitsBehindARestore(t *testing.T) {
	w := newDigestWorld(t)
	backup := w.succeed(t)
	w.exec(t, `UPDATE servers.servers SET from_backup_id=$2,provisioning='pending' WHERE id=$1`, w.server, w.backup.Id)
	w.sweep(t)
	w.wantBuild(t, "a server is created", backup, "waiting 0")
	w.exec(t, `UPDATE servers.servers SET provisioning='ready' WHERE id=$1`, w.server)
	restore := w.restore(t, w.backup.Id)
	for _, state := range []string{"pending", "running", "uncertain"} {
		w.exec(t, `UPDATE backups.restores SET state=$2 WHERE id=$1`, restore, state)
		w.p.Clock.Advance(5 * time.Minute)
		w.sweep(t)
		w.wantBuild(t, "a restore is "+state, backup, "waiting 0")
	}
	w.exec(t, `UPDATE backups.restores SET state='succeeded' WHERE id=$1`, restore)
	w.p.Clock.Advance(5 * time.Minute)
	w.sweep(t)
	w.wantBuild(t, "after the restore", backup, "running 1")
}

// The node never got the Prepare. It is withdrawn, and the repository is free
// at once: when a restore needs it, and when the connection is back after
// somebody asked for the restore. It costs the build no attempt.
//
// Task: TASK-0637 AC-02
func TestUndeliveredDigestBuildIsWithdrawn(t *testing.T) {
	for _, reconnected := range []bool{false, true} {
		w := newDigestWorld(t)
		w.local(t)
		backup := w.succeed(t)
		w.sweep(t)
		download, _ := w.build(t, backup)
		w.s.Sender = offlineSender{}
		if err := w.s.DeliverOperation(t.Context(), w.commands(t, download)[0]); err == nil {
			t.Fatal("delivered")
		}
		restore := w.restore(t, backup)
		if reconnected {
			if cmd := w.deliver(t, download); cmd != nil {
				t.Fatalf("sent %v", cmd)
			}
		} else {
			w.wantWaiting(t, restore)
		}
		w.wantBuild(t, "withdrawn", backup, "waiting 0")
		if leases, drops := w.openLeases(t, download), len(w.drops(t)); leases != "0" || drops != 0 {
			t.Errorf("%s leases, %d commands", leases, drops)
		}
		w.wantRestored(t, restore)
	}
}

// A digest is background work that nobody asked for. What an admin asked for
// stops it, routine maintenance waits.
//
// Task: TASK-0637 AC-02
func TestWhatStopsADigestBuild(t *testing.T) {
	w := newDigestWorld(t)
	backup := w.succeed(t)
	repo := w.str(t, `SELECT repository_id FROM backups.backups WHERE id=$1`, backup)
	w.started(t, backup)
	w.exec(t, `INSERT INTO backups.suspicious_snapshots(id,repository_id,snapshot_id,time,first_seen_at) VALUES(7,$1,$2,now(),now())`, repo, strings.Repeat("c", 64))
	job := func(op string) func() error {
		return func() error {
			return w.s.Work(t.Context(), backups.JobArgs{Operation: op, RepositoryID: repo, SuspiciousID: 7})
		}
	}
	for _, c := range []struct {
		name string
		run  func() error
		want int
	}{
		{"credential", func() error { return w.s.RotateCredential(t.Context(), w.subj, repo) }, 1},
		{"credential job", job("credential_rotate"), 1},
		{"suspicious data", func() error { return w.s.ReviewSuspicious(t.Context(), w.subj, 7, "delete") }, 1},
		{"suspicious data job", job("suspicious_delete"), 1},
		{"unlock", job("unlock"), 1},
		{"prune", job("prune"), 0},
		{"check", job("check"), 0},
		{"sample", job("sample"), 0},
	} {
		w.exec(t, `DELETE FROM backups.export_drops`)
		if err := c.run(); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			t.Errorf("%s: %v", c.name, err)
		}
		if n := len(w.drops(t)); n != c.want {
			t.Errorf("%s: %d commands, want %d", c.name, n, c.want)
		}
	}
}

// The export of a download failed, and its second Prepare streams. The first
// one is over, but stopping the build would cancel the stream.
//
// Task: TASK-0637 AC-02
func TestDigestBuildIsNotStoppedBelowAFallbackStream(t *testing.T) {
	w := newDigestWorld(t)
	backup := w.succeed(t)
	w.started(t, backup)
	if err := w.s.DeleteAll(t.Context(), w.subj, w.server); err == nil {
		t.Fatal("deleted beside a build")
	}
	stop := w.drops(t)[0]
	w.backup.Id = backup
	id, first := w.building(t)
	w.failed(t, id, "backup_storage_limit")
	w.lease(t, first, leaseEnded)
	stream := w.deliver(t, id)
	w.lease(t, stream, leaseStarted)
	w.result(t, stream.CommandId, "")
	w.wantState(t, "stream", id, "ready", "")
	w.p.Clock.Advance(time.Hour) // the token is over, the stream is not
	w.sweep(t)
	if cmd := w.drop(t, stop); cmd != nil {
		t.Fatal("stopped below the stream")
	}
	w.lease(t, stream, leaseEnded)
	if cmd := w.drop(t, stop); cmd == nil {
		t.Fatal("not stopped after the stream")
	}
}

// markSender reads the mark of a command while it is being sent.
type markSender struct{ read func(command string) string }

func (s markSender) SendEpoch(_ context.Context, _ string, _ int64, cmd *daemonv1.Command) error {
	return errors.New(s.read(cmd.GetCommandId()))
}

// The mark goes before the send: a panel that stops in between must not take a
// Prepare for unsent that the node has.
//
// Task: TASK-0637 AC-02
func TestPrepareCountsAsSentDuringTheSend(t *testing.T) {
	w := newDigestWorld(t)
	command := w.commands(t, w.create(t))[0]
	var during []string
	w.s.Sender = markSender{func(id string) string {
		mark := w.str(t, `SELECT unsent::text FROM backups.operation_commands WHERE id=$1`, id)
		during = append(during, mark)
		return "not connected"
	}}
	for range 2 {
		if err := w.s.DeliverOperation(t.Context(), command); err == nil {
			t.Fatal("delivered")
		}
		if got := w.str(t, `SELECT unsent::text FROM backups.operation_commands WHERE id=$1`, command); got != "true" {
			t.Errorf("unsent is %s after a send that failed", got)
		}
	}
	if strings.Join(during, " ") != "false false" {
		t.Errorf("unsent during the sends: %v", during)
	}
}
