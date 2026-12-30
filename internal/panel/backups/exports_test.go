package backups_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"

	"github.com/jackc/pgx/v5"
)

// exportWorld has one succeeded backup on a node that builds exports.
type exportWorld struct {
	*world
	backup openapi.Backup
	seq    uint64
}

func newExportWorld(t *testing.T) *exportWorld {
	t.Helper()
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	w.exec(t, `UPDATE infra.nodes SET contract_version=$2,supports_backup_exports=true WHERE id=$1`, w.node, infra.DeleteFilesContractVersion)
	return &exportWorld{world: w, backup: b}
}

func (w *exportWorld) path(id string) string {
	return "/api/client/servers/" + w.server + "/backups/" + w.backup.Id + "/downloads/" + id
}

func (w *exportWorld) create(t *testing.T) string {
	t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: strings.TrimSuffix(w.path(""), "s/"), Cookie: w.cookie})
	if res.Status != http.StatusAccepted {
		t.Fatalf("download: %d %s", res.Status, res.Body)
	}
	var grant openapi.BackupDownloadGrant
	res.JSON(t, &grant)
	if grant.State != "preparing" || grant.Resumable != nil || grant.ProgressBytes != nil {
		t.Fatalf("%+v", grant)
	}
	return grant.DownloadId
}

func (w *exportWorld) grant(t *testing.T, id string) openapi.BackupDownloadGrant {
	t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.path(id), Cookie: w.cookie})
	if res.Status != http.StatusOK {
		t.Fatalf("grant: %d %s", res.Status, res.Body)
	}
	var grant openapi.BackupDownloadGrant
	res.JSON(t, &grant)
	return grant
}

// wantState checks the state and that only a ready grant shows a token.
func (w *exportWorld) wantState(t *testing.T, when, id, state, problem string) openapi.BackupDownloadGrant {
	t.Helper()
	g := w.grant(t, id)
	code := ""
	if g.ErrorType != nil {
		code = strings.TrimPrefix(*g.ErrorType, "urn:halvo:problem:")
	}
	if string(g.State) != state || code != problem || (g.Token != nil) != (state == "ready") || (g.Url != nil) != (state == "ready") {
		t.Fatalf("%s: %+v, want %s %s", when, g, state, problem)
	}
	if state != "ready" && (g.Resumable != nil || g.SizeBytes != nil || g.Sha256 != nil) || state != "preparing" && g.ProgressBytes != nil {
		t.Fatalf("%s: fields of another state: %+v", when, g)
	}
	return g
}

// commands are the Prepares of a grant, oldest first.
func (w *exportWorld) commands(t *testing.T, id string) []string {
	t.Helper()
	rows, err := w.p.Pool.Query(t.Context(), `SELECT id FROM backups.operation_commands WHERE operation_id=$1 ORDER BY attempt_id<>operation_id,created_at,id`, id)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// deliver sends the newest Prepare of a grant; nil when none was sent.
func (w *exportWorld) deliver(t *testing.T, id string) *daemonv1.Command {
	t.Helper()
	all := w.commands(t, id)
	sender := &operationSender{}
	w.s.Sender = sender
	_ = w.s.DeliverOperation(t.Context(), all[len(all)-1])
	return sender.cmd
}

func (w *exportWorld) result(t *testing.T, command, code string) {
	t.Helper()
	res := paneltest.Result(command, code)
	res.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, res); err != nil {
		t.Fatal(err)
	}
}

func (w *exportWorld) event(t *testing.T, e *daemonv1.OperationEvent) {
	t.Helper()
	w.seq++
	e.Epoch, e.Seq = 1, w.seq
	if ack, err := w.p.App.NodeLink.ProcessOperation(t.Context(), w.node, 1, e); err != nil || ack.GetSeq() != w.seq {
		t.Fatalf("event %d: %v %v", w.seq, ack, err)
	}
}

func (w *exportWorld) lease(t *testing.T, cmd *daemonv1.Command, kind daemonv1.LeaseEventKind) {
	t.Helper()
	p := cmd.GetPrepareBackupDownload()
	at := w.p.Clock.Now()
	e := &daemonv1.LeaseEvent{LeaseId: p.GetLease().GetLeaseId(), AttemptId: p.GetDownloadId(), RepositoryId: p.GetRepository().GetRepositoryId(), Kind: kind, Epoch: 1, At: timestamppb.New(at)}
	if kind == daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED {
		e.Deadline = timestamppb.New(at.Add(time.Duration(p.GetLease().GetDurationSeconds()) * time.Second))
	} else {
		e.ProcessEnded = true
	}
	w.event(t, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Lease{Lease: e}})
}

func (w *exportWorld) progress(t *testing.T, id string, bytes uint64) {
	t.Helper()
	w.event(t, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_ExportProgress{ExportProgress: &daemonv1.BackupExportProgress{DownloadId: id, Bytes: bytes}}})
}

func (w *exportWorld) ready(t *testing.T, id string) {
	t.Helper()
	w.event(t, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_ExportReady{ExportReady: &daemonv1.BackupExportReady{DownloadId: id, ExportId: "e1", SizeBytes: 4321, Sha256: digestTree}}})
}

func (w *exportWorld) failed(t *testing.T, id, code string) {
	t.Helper()
	w.event(t, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Download{Download: &daemonv1.BackupDownloadOutcome{DownloadId: id, ServerId: w.server, ErrorCode: code}}})
}

const (
	leaseStarted = daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED
	leaseEnded   = daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED
)

// building brings a new grant to the point where the node builds its export.
func (w *exportWorld) building(t *testing.T) (id string, first *daemonv1.Command) {
	t.Helper()
	id = w.create(t)
	first = w.deliver(t, id)
	w.progress(t, id, 0)
	w.lease(t, first, leaseStarted)
	w.result(t, first.CommandId, "")
	w.wantState(t, "building", id, "preparing", "")
	return id, first
}

// openLeases counts the leases of a grant that keep its repository.
func (w *exportWorld) openLeases(t *testing.T, id string) string {
	t.Helper()
	return w.str(t, `SELECT count(*)::text FROM backups.repository_leases WHERE attempt_id=$1 AND ended_at IS NULL`, id)
}

func (w *exportWorld) claims(t *testing.T, token string) tokens.DataPathClaims {
	t.Helper()
	verifier, err := tokens.NewDataPathVerifier(w.node, tokens.KeySet{w.p.Signing.KID: w.p.Signing.Public}, w.p.Clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := verifier.Verify(token, tokens.ScopeBackupDownload, w.server)
	if err != nil {
		t.Fatal(err)
	}
	return claims
}

// A grant stays preparing, with its progress and far beyond ten minutes, while
// the node builds the export. Only the finished export gets a token, prepared
// under the same download and lease, and the grant shows its size and hash.
//
// Task: TASK-0551 AC-01 AC-02 (SPEC-0006 AC-70)
func TestResumableDownloadGrant(t *testing.T) {
	for name, late := range map[string]bool{"receipt first": false, "receipt after the export": true} {
		t.Run(name, func(t *testing.T) {
			w := newExportWorld(t)
			id := w.create(t)
			first := w.deliver(t, id)
			p := first.GetPrepareBackupDownload()
			if !p.GetResumableExport() || p.GetLease().GetDurationSeconds() != 12*3600 {
				t.Fatal("first Prepare", p.GetResumableExport(), p.GetLease())
			}
			if !late {
				w.result(t, first.CommandId, "")
				w.wantState(t, "receipt without an answer to the export", id, "preparing", "")
			}
			w.progress(t, id, 0)
			w.lease(t, first, leaseStarted)
			w.p.Clock.Advance(3 * time.Hour)
			w.progress(t, id, 1000)
			w.progress(t, id, 900) // never goes back
			if err := w.s.SweepOperations(t.Context()); err != nil {
				t.Fatal(err)
			}
			g := w.wantState(t, "three hours into the build", id, "preparing", "")
			if n := w.str(t, `SELECT count(token_envelope)::text FROM backups.downloads WHERE id=$1`, id); n != "0" {
				t.Fatal("the token of the first Prepare is still stored")
			}
			if g.ProgressBytes == nil || *g.ProgressBytes != 1000 || !g.ExpiresAt.After(w.p.Clock.Now().Add(8*time.Hour)) {
				t.Fatalf("%+v", g)
			}
			w.ready(t, id)
			w.lease(t, first, leaseEnded)
			w.wantState(t, "export ready, token not prepared", id, "preparing", "")
			if late {
				w.result(t, first.CommandId, "")
				w.wantState(t, "late receipt of the first Prepare", id, "preparing", "")
			}
			second := w.deliver(t, id)
			q := second.GetPrepareBackupDownload()
			if second.CommandId == first.CommandId || q.GetDownloadId() != id || q.GetLease().GetLeaseId() != p.GetLease().GetLeaseId() || q.GetTokenJti() == p.GetTokenJti() || !q.GetResumableExport() ||
				q.GetBackupId() != w.backup.Id || q.GetSnapshotId() != p.GetSnapshotId() || q.GetExpiresAt().AsTime().Sub(w.p.Clock.Now()) != 10*time.Minute {
				t.Fatal("second Prepare", q)
			}
			if n := w.openLeases(t, id); n != "0" {
				t.Fatal("the token holds a lease", n)
			}
			w.result(t, second.CommandId, "")
			g = w.wantState(t, "token prepared", id, "ready", "")
			if g.Resumable == nil || !*g.Resumable || g.SizeBytes == nil || *g.SizeBytes != 4321 || g.Sha256 == nil || *g.Sha256 != digestTree || !g.ExpiresAt.Equal(q.GetExpiresAt().AsTime()) {
				t.Fatalf("%+v", g)
			}
			if c := w.claims(t, *g.Token); c.ID != q.GetTokenJti() || c.UserID != w.subj.UserID || !c.ExpiresAt.Equal(g.ExpiresAt) {
				t.Fatalf("claims %+v", c)
			}
			if got := w.digests(t, w.backup.Id); !strings.Contains(got, digestTree) {
				t.Fatal("no archive digest", got)
			}
			if n := w.str(t, `SELECT count(*)::text FROM activity.events WHERE event='server:backup.download'`); n != "1" {
				t.Fatalf("%s activity events", n)
			}
			w.p.Clock.Advance(10 * time.Minute)
			w.wantState(t, "after ten minutes", id, "expired", "")
		})
	}
}

// A node that streams answers with the lease alone. The first token stays.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestResumableDownloadStreamedByTheNode(t *testing.T) {
	for name, receiptFirst := range map[string]bool{"receipt first": true, "lease first": false} {
		t.Run(name, func(t *testing.T) {
			w := newExportWorld(t)
			id := w.create(t)
			first := w.deliver(t, id)
			steps := []func(){func() { w.result(t, first.CommandId, "") }, func() { w.lease(t, first, leaseStarted) }}
			if !receiptFirst {
				steps[0], steps[1] = steps[1], steps[0]
			}
			steps[0]()
			w.wantState(t, "half an answer", id, "preparing", "")
			steps[1]()
			g := w.wantState(t, "stream", id, "ready", "")
			if g.Resumable == nil || *g.Resumable || g.SizeBytes != nil || g.Sha256 != nil || w.claims(t, *g.Token).ID != first.GetPrepareBackupDownload().GetTokenJti() {
				t.Fatalf("%+v", g)
			}
			if n := len(w.commands(t, id)); n != 1 {
				t.Fatalf("%d Prepares", n)
			}
			if n := w.openLeases(t, id); n != "1" {
				t.Fatal("the stream has no lease", n)
			}
		})
	}
}

// The download of a single-use link streams also from a node that builds
// exports, and names the prepared download only once the node has it.
//
// Task: TASK-0615 AC-03
func TestLinkDownloadIsAStream(t *testing.T) {
	w := newExportWorld(t)
	sess, _, err := w.p.App.Auth.Authenticate(t.Context(), secret.New(w.cookie))
	if err != nil {
		t.Fatal(err)
	}
	ctx := auth.WithSession(t.Context(), sess)
	id, err := w.s.CreateLinkDownload(ctx, w.subj, w.server, w.backup.Id)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := w.s.LinkDownload(ctx, id); err != nil || d != (backups.LinkDownload{}) {
		t.Fatalf("before the node answered: %+v, %v", d, err)
	}
	first := w.deliver(t, id)
	p := first.GetPrepareBackupDownload()
	if p.GetResumableExport() {
		t.Fatal("the node was asked for an export")
	}
	w.result(t, first.CommandId, "")
	d, err := w.s.LinkDownload(ctx, id)
	if err != nil || !d.Ready || d.TokenJTI != p.GetTokenJti() || !d.ExpiresAt.Equal(p.GetExpiresAt().AsTime()) || d.AuthVersion < 1 || d.GrantGeneration < 1 {
		t.Fatalf("%+v, %v; prepared %v", d, err, p)
	}
	w.p.Clock.Advance(tokens.DataPathLifetime)
	if d, err := w.s.LinkDownload(ctx, id); err == nil || d.Ready {
		t.Fatalf("an expired download: %+v, %v", d, err)
	}

	id, err = w.s.CreateLinkDownload(ctx, w.subj, w.server, w.backup.Id)
	if err != nil {
		t.Fatal(err)
	}
	w.result(t, w.deliver(t, id).CommandId, "backup_interrupted")
	if _, err := w.s.LinkDownload(ctx, id); problem.CodeOf(err) != apierrors.BackupInterrupted {
		t.Fatalf("a refused download: %v", err)
	}
}

// An export without room ends in a stream of the same grant, any other
// failure ends the grant.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestResumableDownloadFailedExport(t *testing.T) {
	for code, want := range map[string]string{"backup_storage_limit": "", "disk_reserve_exceeded": "", "operation_interrupted": "operation_interrupted", "backup_timeout": "backup_timeout", "made_up": "backup_failed"} {
		t.Run(code, func(t *testing.T) {
			w := newExportWorld(t)
			id, first := w.building(t)
			w.failed(t, id, code)
			w.lease(t, first, leaseEnded)
			if n := w.openLeases(t, id); n != "0" {
				t.Fatal("the build kept its lease")
			}
			if want != "" {
				w.wantState(t, "failed", id, "failed", want)
				if n := len(w.commands(t, id)); n != 1 {
					t.Fatalf("%d Prepares", n)
				}
				return
			}
			w.wantState(t, "falling back", id, "preparing", "")
			second := w.deliver(t, id)
			q := second.GetPrepareBackupDownload()
			if q.GetResumableExport() || q.GetLease().GetLeaseId() == first.GetPrepareBackupDownload().GetLease().GetLeaseId() || q.GetLease().GetDurationSeconds() != 6*3600+600 || q.GetTokenJti() == first.GetPrepareBackupDownload().GetTokenJti() {
				t.Fatal("second Prepare", q)
			}
			w.lease(t, second, leaseStarted)
			w.result(t, second.CommandId, "")
			g := w.wantState(t, "stream", id, "ready", "")
			if g.Resumable == nil || *g.Resumable || w.claims(t, *g.Token).ID != q.GetTokenJti() {
				t.Fatalf("%+v", g)
			}
			// A reconnect reports both commands with the same attempt: the
			// finished build must not end the lease of the running stream.
			hello := func(command string) {
				t.Helper()
				if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
					return w.s.FenceAttemptTx(t.Context(), tx, w.node, 1, command, id)
				}); err != nil {
					t.Fatal(err)
				}
			}
			hello(first.CommandId)
			if n := w.openLeases(t, id); n != "1" {
				t.Fatal("the build ended the lease of the stream")
			}
			hello(second.CommandId)
			if n := w.openLeases(t, id); n != "0" {
				t.Fatal("the end of the stream was ignored")
			}
		})
	}
}

// Task: TASK-0551 AC-01
func TestResumableDownloadRefusedPrepare(t *testing.T) {
	w := newExportWorld(t)
	id := w.create(t)
	w.result(t, w.deliver(t, id).CommandId, "server_suspended")
	w.wantState(t, "first Prepare refused", id, "failed", "server_suspended")

	id, _ = w.building(t)
	w.ready(t, id)
	w.result(t, w.deliver(t, id).CommandId, "operation_interrupted")
	w.wantState(t, "second Prepare refused", id, "failed", "operation_interrupted")
}

// A cancel ends only the caller's own grant, in the panel. The node's export
// may still finish, but no token for it is signed.
//
// Task: TASK-0551 AC-02 (SPEC-0006 AC-70)
func TestCancelBackupDownload(t *testing.T) {
	w := newExportWorld(t)
	cancel := func(path, cookie string) int {
		t.Helper()
		return w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: path, Cookie: cookie}).Status
	}
	id, _ := w.building(t)
	other := w.p.Login(w.p.CreateUser("otheradmin", true))
	second := w.createBackup(t, false)
	for name, c := range map[string]struct{ path, cookie string }{
		"another user":   {w.path(id), other},
		"another backup": {strings.Replace(w.path(id), w.backup.Id, second.Id, 1), w.cookie},
		"unknown grant":  {w.path(ids.New(ids.BackupDownload)), w.cookie},
		"unknown server": {strings.Replace(w.path(id), w.server, ids.New(ids.Server), 1), w.cookie},
	} {
		if status := cancel(c.path, c.cookie); status != http.StatusNotFound {
			t.Errorf("%s: %d", name, status)
		}
	}
	w.wantState(t, "after foreign cancels", id, "preparing", "")
	events := w.str(t, `SELECT count(*)::text FROM activity.events`)
	for range 2 { // the second one finds it canceled
		if status := cancel(w.path(id), w.cookie); status != http.StatusNoContent {
			t.Fatal(status)
		}
		w.wantState(t, "canceled", id, "failed", "operation_canceled")
	}
	if got := w.str(t, `SELECT count(*)::text FROM activity.events`); got != events {
		t.Error("the cancel was recorded")
	}
	canceled := w.str(t, `SELECT to_jsonb(d)::text FROM backups.downloads d WHERE id=$1`, id)
	w.progress(t, id, 5)
	w.ready(t, id)
	if got := w.str(t, `SELECT to_jsonb(d)::text FROM backups.downloads d WHERE id=$1`, id); got != canceled {
		t.Fatalf("the build changed a canceled grant\n%s\n%s", canceled, got)
	}
	w.wantState(t, "export ready after the cancel", id, "failed", "operation_canceled")
	if n := len(w.commands(t, id)); n != 1 {
		t.Fatal("a token was prepared for a canceled grant")
	}

	// Before the node knows the grant, it never hears of it.
	id = w.create(t)
	if status := cancel(w.path(id), w.cookie); status != http.StatusNoContent {
		t.Fatal(status)
	}
	if cmd := w.deliver(t, id); cmd != nil {
		t.Fatal("a canceled grant was prepared")
	}
	w.wantState(t, "canceled before its Prepare", id, "failed", "operation_canceled")

	// The token of a ready grant is not shown any more, a late receipt does
	// not bring it back.
	id, _ = w.building(t)
	w.ready(t, id)
	cmd := w.deliver(t, id)
	if status := cancel(w.path(id), w.cookie); status != http.StatusNoContent {
		t.Fatal(status)
	}
	w.result(t, cmd.CommandId, "")
	w.wantState(t, "late receipt", id, "failed", "operation_canceled")
}

// Canceled builds, whose nodes work on for hours, count for their own server
// but take no place of the node: another server gets its download. A canceled
// stream may still be sent, so it counts for the node.
//
// Task: TASK-0551 AC-02 (S-09, S-11)
func TestCanceledBuildsLeaveTheNodeToOthers(t *testing.T) {
	w := newExportWorld(t)
	// Every row moves to a server and a user of its own on the same node, so
	// the limits of a server and of a user do not hide the one of the node.
	fill := func(n int, cancel bool) []string {
		var grants []string
		for range n {
			id, _ := w.building(t)
			grants = append(grants, id)
			if cancel {
				if status := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: w.path(id), Cookie: w.cookie}).Status; status != http.StatusNoContent {
					t.Fatal(status)
				}
			}
			w.exec(t, `UPDATE backups.operation_commands SET server_id=NULL WHERE operation_id=$1`, id)
			w.exec(t, `UPDATE backups.downloads SET user_id=$2 WHERE id=$1`, id, w.p.CreateUser(fmt.Sprintf("other%d", len(grants)), false).ID)
		}
		return grants
	}
	limited := func() bool {
		t.Helper()
		status := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: strings.TrimSuffix(w.path(""), "s/"), Cookie: w.cookie}).Status
		if status != http.StatusAccepted && status != http.StatusTooManyRequests {
			t.Fatal(status)
		}
		return status == http.StatusTooManyRequests
	}
	canceled := fill(4, true)
	w.p.Clock.Advance(20 * time.Minute) // no token counts any more, the builds go on
	if n := w.str(t, `SELECT count(*)::text FROM backups.repository_leases WHERE kind='download' AND ended_at IS NULL`); n != "4" {
		t.Fatal("builds", n)
	}
	if limited() {
		t.Fatal("canceled builds of others hold up a download")
	}
	// The same grants as streams.
	w.exec(t, `UPDATE backups.downloads SET resumable=false WHERE id=ANY($1)`, canceled)
	if !limited() {
		t.Fatal("canceled streams do not count")
	}
	// Of one server the canceled builds still count.
	w.exec(t, `UPDATE backups.downloads SET resumable=true WHERE id=ANY($1)`, canceled)
	w.exec(t, `UPDATE backups.repository_leases SET ended_at=$1 WHERE attempt_id<>ALL($2) AND ended_at IS NULL`, w.p.Clock.Now(), canceled[:2])
	w.exec(t, `UPDATE backups.operation_commands SET server_id=$1 WHERE operation_id=ANY($2)`, w.server, canceled[:2])
	if !limited() {
		t.Fatal("a server starts builds without end by canceling them")
	}
}

// A server has at most eight export tokens on its node. Each counts until it
// expires there, also when its grant was canceled, and builds count as well.
//
// Task: TASK-0551 AC-02 (S-08)
func TestExportTokensPerServer(t *testing.T) {
	w := newExportWorld(t)
	var last string
	for range 7 {
		id, first := w.building(t)
		w.ready(t, id)
		w.lease(t, first, leaseEnded)
		w.result(t, w.deliver(t, id).CommandId, "")
		w.wantState(t, "token", id, "ready", "")
		w.p.Clock.Advance(time.Second)
		last = id
	}
	if status := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: w.path(last), Cookie: w.cookie}).Status; status != http.StatusNoContent {
		t.Fatal(status)
	}
	id, first := w.building(t)
	refused := func(when, after string) {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: strings.TrimSuffix(w.path(""), "s/"), Cookie: w.cookie})
		if res.Status != http.StatusTooManyRequests || res.Header.Get("Retry-After") != after {
			t.Fatalf("%s: %d %q %s", when, res.Status, res.Header.Get("Retry-After"), res.Body)
		}
	}
	// The first token was signed 7 s ago and lives 10 min; the node drops it
	// a few seconds later.
	refused("seven tokens and a build", "603")
	w.ready(t, id)
	w.lease(t, first, leaseEnded)
	w.result(t, w.deliver(t, id).CommandId, "")
	w.wantState(t, "eighth token", id, "ready", "")
	refused("eight tokens", "603")
	w.p.Clock.Advance(602 * time.Second)
	refused("the node may still hold the first token", "1")
	w.p.Clock.Advance(time.Second)
	w.create(t)
}

// The token of a finished export needs the authorization the grant was issued
// with: after a revocation during the build there is none.
//
// Task: TASK-0551 AC-02 (S-03)
func TestResumableDownloadRevokedDuringTheBuild(t *testing.T) {
	for name, revoke := range map[string]string{
		"user":   `UPDATE auth.users SET auth_version=auth_version+1 WHERE id=(SELECT user_id FROM backups.downloads WHERE id=$1)`,
		"server": `UPDATE servers.servers SET grant_generation=grant_generation+1 WHERE id=(SELECT b.server_id FROM backups.downloads d JOIN backups.backups b ON b.id=d.backup_id WHERE d.id=$1)`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newExportWorld(t)
			id, _ := w.building(t)
			w.exec(t, revoke, id)
			w.ready(t, id)
			if got := w.str(t, `SELECT state||coalesce(encode(token_envelope,'hex'),'') FROM backups.downloads WHERE id=$1`, id); got != "expired" {
				t.Fatal(got)
			}
			if n := len(w.commands(t, id)); n != 1 {
				t.Fatal("a revoked grant got a token")
			}
		})
	}
}

// Another node, another enrollment and an unknown download change no grant.
//
// Task: TASK-0551 AC-02 (S-04)
func TestExportEventsAreBoundToTheNode(t *testing.T) {
	w := newExportWorld(t)
	id, _ := w.building(t)
	w.p.EnrollNode("other").MustHello(t)
	other := w.str(t, `SELECT id FROM infra.nodes WHERE name='other'`)
	before := w.str(t, `SELECT to_jsonb(d)::text FROM backups.downloads d WHERE id=$1`, id)
	for name, c := range map[string]struct {
		node, id string
		epoch    int64
	}{"another node": {other, id, 1}, "another enrollment": {w.node, id, 2}, "unknown": {w.node, ids.New(ids.BackupDownload), 1}} {
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			return w.s.ApplyExportProgressTx(t.Context(), tx, c.node, c.epoch, &daemonv1.BackupExportProgress{DownloadId: c.id, Bytes: 7})
		}); err == nil {
			t.Errorf("%s: progress accepted", name)
		}
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			return w.s.ApplyExportReadyTx(t.Context(), tx, c.node, c.epoch, &daemonv1.BackupExportReady{DownloadId: c.id, ExportId: "e", SizeBytes: 1, Sha256: digestTree})
		}); err == nil {
			t.Errorf("%s: export accepted", name)
		}
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			return w.s.ApplyDownloadOutcomeTx(t.Context(), tx, c.node, c.epoch, &daemonv1.BackupDownloadOutcome{DownloadId: c.id, ServerId: w.server, ErrorCode: "backup_failed"})
		}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	w.event(t, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Download{Download: &daemonv1.BackupDownloadOutcome{DownloadId: id, ServerId: ids.New(ids.Server), ErrorCode: "backup_failed"}}})
	w.progress(t, id, 1<<63)
	if after := w.str(t, `SELECT to_jsonb(d)::text FROM backups.downloads d WHERE id=$1`, id); after != before {
		t.Fatalf("changed\n%s\n%s", before, after)
	}
	if n := w.openLeases(t, id); n != "1" {
		t.Fatal("a foreign outcome ended the lease")
	}
	// The node's own report of an impossible export ends the grant.
	w.event(t, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_ExportReady{ExportReady: &daemonv1.BackupExportReady{DownloadId: id, ExportId: strings.Repeat("e", 65), SizeBytes: 1, Sha256: digestTree}}})
	w.wantState(t, "malformed export", id, "failed", "backup_failed")
}

// An operation event with a malformed ID is refused and acknowledged, as any
// other invalid one. An event that is not acknowledged comes again on every
// stream and holds back the ones after it.
//
// Task: TASK-0661 AC-01
func TestOperationEventWithAMalformedIDIsAcknowledged(t *testing.T) {
	w := newExportWorld(t)
	id, first := w.building(t)
	const nul = "raw-value\x00"
	lease := func(edit func(*daemonv1.LeaseEvent)) *daemonv1.OperationEvent {
		p, now := first.GetPrepareBackupDownload(), timestamppb.New(w.p.Clock.Now())
		e := &daemonv1.LeaseEvent{LeaseId: p.GetLease().GetLeaseId(), AttemptId: id, RepositoryId: p.GetRepository().GetRepositoryId(), Kind: leaseEnded, Epoch: 1, At: now, ProcessEnded: true}
		edit(e)
		return &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Lease{Lease: e}}
	}
	sent, want := uint64(0), int64(0)
	for _, e := range []*daemonv1.OperationEvent{
		lease(func(e *daemonv1.LeaseEvent) { e.LeaseId = nul }),
		lease(func(e *daemonv1.LeaseEvent) { e.RepositoryId = nul }),
		lease(func(e *daemonv1.LeaseEvent) { e.AttemptId = nul }),
		{Event: &daemonv1.OperationEvent_ExportProgress{ExportProgress: &daemonv1.BackupExportProgress{DownloadId: nul, Bytes: 1 << 20}}},
		{Event: &daemonv1.OperationEvent_ExportReady{ExportReady: &daemonv1.BackupExportReady{DownloadId: nul, ExportId: "e1", SizeBytes: 1, Sha256: digestTree}}},
		{Event: &daemonv1.OperationEvent_Download{Download: &daemonv1.BackupDownloadOutcome{DownloadId: nul, ServerId: w.server}}},
		{Event: &daemonv1.OperationEvent_Download{Download: &daemonv1.BackupDownloadOutcome{DownloadId: id, ServerId: nul}}},
	} {
		w.event(t, e)
		// The good event after it counts.
		sent++
		want++
		w.progress(t, id, sent)
		if g := w.grant(t, id); g.ProgressBytes == nil || *g.ProgressBytes != want {
			t.Fatalf("progress %v after a malformed event, want %d", g.ProgressBytes, want)
		}
	}
	if n := w.openLeases(t, id); n != "1" {
		t.Error("a malformed event ended the lease")
	}
	if logs := w.p.Logs.String(); strings.Contains(logs, "raw-value") || strings.Count(logs, "invalid OperationEvent rejected") != 1 {
		t.Errorf("want one summary without the value:\n%s", logs)
	}
}

// A build whose node enrolled again, or whose lease ended without a report,
// does not keep the grant preparing for its whole window.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestResumableDownloadLostBuild(t *testing.T) {
	sweep := func(w *exportWorld) {
		t.Helper()
		if err := w.s.SweepOperations(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("lease", func(t *testing.T) {
		w := newExportWorld(t)
		id, first := w.building(t)
		w.lease(t, first, leaseEnded)
		sweep(w)
		w.wantState(t, "the report may still arrive", id, "preparing", "")
		w.p.Clock.Advance(11 * time.Minute)
		sweep(w)
		w.wantState(t, "lost", id, "failed", "operation_interrupted")
	})
	t.Run("enrollment", func(t *testing.T) {
		w := newExportWorld(t)
		id, _ := w.building(t)
		w.exec(t, `UPDATE infra.nodes SET enrollment_epoch=2 WHERE id=$1`, w.node)
		sweep(w)
		w.wantState(t, "enrolled again", id, "failed", "operation_interrupted")
	})
	t.Run("window", func(t *testing.T) {
		w := newExportWorld(t)
		id, _ := w.building(t)
		w.p.Clock.Advance(13 * time.Hour)
		w.wantState(t, "after the lease", id, "expired", "")
	})
}

// Only a node that said so in a v1.13 Hello is asked for an export; every
// other one gets the Prepare and grant of before, ready at its receipt.
//
// Task: TASK-0551 AC-01 (SPEC-0006 D124)
func TestExportNeedsACapableNode(t *testing.T) {
	w := &exportWorld{world: opsWorld(t, 5)}
	w.backup = w.createBackup(t, false)
	w.succeedBackup(t, w.backup, w.deliverBackup(t, w.backup), false)
	d := w.p.EnrollNode("wire")
	for _, c := range []struct {
		contract  string
		supported bool
		want      string
	}{{"v1.10", true, "false"}, {"v1.11", true, "false"}, {"v1.12", true, "false"}, {"v1.13", false, "false"}, {"v1.13", true, "true"}, {"v1.12", true, "false"}} {
		if _, err := d.Client().Hello(t.Context(), &daemonv1.HelloRequest{SupportsPanelOrigins: true, Version: "test", ContractVersion: c.contract, EnrollmentEpoch: d.Epoch, System: paneltest.System(), SupportsBackupExports: c.supported}); err != nil {
			t.Fatal(err)
		}
		if got := w.str(t, `SELECT supports_backup_exports::text FROM infra.nodes WHERE id=$1`, d.NodeID); got != c.want {
			t.Errorf("Hello %s %v recorded %s", c.contract, c.supported, got)
		}
	}
	for _, c := range []struct {
		contract  string
		supported bool
	}{{"v1.11", false}, {"v1.12", true}, {"v1.13", false}} {
		w.exec(t, `UPDATE infra.nodes SET contract_version=$2,supports_backup_exports=$3 WHERE id=$1`, w.node, c.contract, c.supported)
		id := w.create(t)
		cmd := w.deliver(t, id)
		if p := cmd.GetPrepareBackupDownload(); p.GetResumableExport() || p.GetLease().GetDurationSeconds() != 6*3600+600 {
			t.Errorf("%s: %v", c.contract, p)
		}
		w.result(t, cmd.CommandId, "")
		g := w.wantState(t, c.contract, id, "ready", "")
		if g.Resumable == nil || *g.Resumable {
			t.Errorf("%s: %+v", c.contract, g)
		}
		w.failed(t, id, "")
		w.wantState(t, "after the stream", id, "ready", "")
		if n := w.openLeases(t, id); n != "0" {
			t.Error("the stream kept its lease")
		}
		const ended = `SELECT ended_at::text FROM backups.repository_leases WHERE attempt_id=$1`
		at := w.str(t, ended, id)
		w.p.Clock.Advance(time.Second)
		w.failed(t, id, "")
		if got := w.str(t, ended, id); got != at {
			t.Errorf("a repeated outcome moved the end of the lease from %s to %s", at, got)
		}
	}
}
