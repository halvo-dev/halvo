package backups_test

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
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
	for name, set := range map[string]string{
		"on_download":     `backup_archive_digest='on_download'`,
		"exports off":     `backup_export_max_bytes=0`,
		"node without it": `supports_backup_exports=false`,
	} {
		w.exec(t, `UPDATE infra.nodes SET backup_archive_digest='after_backup',backup_export_max_bytes=NULL,supports_backup_exports=true WHERE id=$1`, w.node)
		w.exec(t, `UPDATE infra.nodes SET `+set+` WHERE id=$1`, w.node)
		w.wantBuild(t, name, w.succeed(t), "- 0")
	}
	w.exec(t, `UPDATE infra.nodes SET backup_export_max_bytes=1,supports_backup_exports=true WHERE id=$1`, w.node)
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
	w := newDigestWorld(t)
	backup := w.succeed(t)
	w.sweep(t)
	download, _ := w.build(t, backup)
	w.exec(t, `UPDATE infra.nodes SET backup_archive_digest='on_download' WHERE id=$1`, w.node)
	if cmd := w.deliver(t, download); cmd != nil {
		t.Fatalf("sent %v", cmd)
	}
	if got := w.str(t, `SELECT state FROM backups.operation_commands WHERE operation_id=$1`, download); got != "failed" {
		t.Errorf("the command is %s", got)
	}
	w.sweep(t)
	w.wantBuild(t, "turned off before the delivery", backup, "- 0")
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
		"backup is deleting": {`UPDATE backups.backups SET deletion_state='pending'`, `UPDATE backups.backups SET deletion_state=NULL`},
	} {
		t.Run(name, func(t *testing.T) {
			w := newDigestWorld(t)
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
