package backups_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

var (
	digestSnapshot = strings.Repeat("a", 64)
	digestTree     = strings.Repeat("0123456789abcdef", 4)
	// invalidDigests are reported values that are not 64 lower-case hex characters.
	invalidDigests = map[string]string{
		"upper case": strings.ToUpper(digestTree), "short": digestTree[:63], "long": digestTree + "0", "not hex": "g" + digestTree[1:],
		"prefixed": "restic-tree:" + digestTree, "newline": digestTree[:63] + "\n", "NUL": digestTree[:63] + "\x00",
	}
)

// digests reads the three digest columns; an empty string is null.
func (w *world) digests(t *testing.T, backup string) string {
	t.Helper()
	return w.str(t, `SELECT concat_ws('|',coalesce(content_digest,''),coalesce(archive_sha256,''),coalesce(archive_sha256_at::text,'')) FROM backups.backups WHERE id=$1`, backup)
}

const noDigests = "||"

func backupResult(w *world, cmd *daemonv1.Command, tree string) *daemonv1.ConnectRequest {
	result := paneltest.ResultMsg(cmd.GetCommandId(), "")
	result.CompletedAt = timestamppb.New(w.p.Clock.Now())
	result.Backup = &daemonv1.BackupOutcome{SnapshotId: digestSnapshot, BytesAdded: 10, TotalBytes: 100, Files: 2, TreeId: tree, Receipt: &daemonv1.BackupReceipt{
		AttemptId: cmd.GetBackupServer().GetAttemptId(), SnapshotId: digestSnapshot, Summary: fmt.Appendf(nil, `{"message_type":"summary","snapshot_id":%q}`, digestSnapshot)}}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}
}

// The digest of a backup result is stored and shown by the list and the
// detail; a node that reports none leaves it out.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestContentDigestOfABackupResult(t *testing.T) {
	for name, tree := range map[string]string{"tree": digestTree, "no tree": ""} {
		t.Run(name, func(t *testing.T) {
			w := opsWorld(t, 2)
			b := w.createBackup(t, false)
			cmd := w.deliverBackup(t, b)
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, backupResult(w, cmd, tree)); err != nil {
				t.Fatal(err)
			}
			var detail openapi.Backup
			var list openapi.BackupList
			path := "/api/client/servers/" + w.server + "/backups"
			for path, v := range map[string]any{path: &list, path + "/" + b.Id: &detail} {
				res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.cookie})
				if res.Status != http.StatusOK {
					t.Fatalf("%s: %d %s", path, res.Status, res.Body)
				}
				res.JSON(t, v)
			}
			if len(list.Data) != 1 {
				t.Fatalf("list %+v", list)
			}
			for where, got := range map[string]openapi.Backup{"list": list.Data[0], "detail": detail} {
				if got.State != "succeeded" || got.ArchiveSha256 != nil || got.ArchiveSha256At != nil {
					t.Errorf("%s: %+v", where, got)
				}
				if tree == "" && got.ContentDigest != nil || tree != "" && (got.ContentDigest == nil || *got.ContentDigest != "restic-tree:"+tree) {
					t.Errorf("%s: content digest %v", where, got.ContentDigest)
				}
			}
		})
	}
}

// Only the malformed digest of a result is refused: the backup succeeds with
// its snapshot and without a digest, and the log names it without the value.
// The same result from another node, or for an older enrollment, changes
// nothing at all.
//
// Task: TASK-0550 AC-02 (SPEC-0006 AC-72, S-04)
func TestContentDigestRefusals(t *testing.T) {
	for name, tree := range invalidDigests {
		t.Run(name, func(t *testing.T) {
			w := opsWorld(t, 2)
			b := w.createBackup(t, false)
			cmd := w.deliverBackup(t, b)
			logged := w.captureLog(t)
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, backupResult(w, cmd, tree)); err != nil {
				t.Fatal(err)
			}
			if got := w.digests(t, b.Id); got != noDigests {
				t.Errorf("stored %s", got)
			}
			if got := w.str(t, `SELECT state||' '||coalesce(snapshot_id,'none') FROM backups.backups WHERE id=$1`, b.Id); got != "succeeded "+digestSnapshot {
				t.Errorf("the malformed digest left the backup %s", got)
			}
			refusedDigestLogged(t, logged.String())
		})
	}
	t.Run("another node", func(t *testing.T) {
		w := opsWorld(t, 2)
		other := w.p.EnrollNode("other")
		other.MustHello(t)
		b := w.createBackup(t, false)
		cmd := w.deliverBackup(t, b)
		row := func() string {
			return w.str(t, `SELECT to_jsonb(b)::text||to_jsonb(c)::text FROM backups.backups b JOIN backups.operation_commands c ON c.operation_id=b.id WHERE b.id=$1`, b.Id)
		}
		before := row()
		if _, err := w.p.App.NodeLink.Process(t.Context(), other.NodeID, 1, backupResult(w, cmd, digestTree)); err != nil {
			t.Fatal(err)
		}
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			found, err := w.s.ApplyOperationResultTx(t.Context(), tx, w.node, 2, backupResult(w, cmd, digestTree).GetCommandResult())
			if found {
				t.Error("a result of another enrollment was accepted")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if after := row(); after != before {
			t.Errorf("a foreign report changed the backup:\n%s\n%s", before, after)
		}
		// The node the backup ran on still settles it.
		if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, backupResult(w, cmd, digestTree)); err != nil {
			t.Fatal(err)
		}
		if got := w.digests(t, b.Id); got != "restic-tree:"+digestTree+noDigests {
			t.Errorf("stored %s", got)
		}
	})
}

// captureLog collects what the backups service logs from here on.
func (w *world) captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	before := w.s.Logger
	w.s.Logger = slog.New(slog.NewJSONHandler(&out, nil))
	t.Cleanup(func() { w.s.Logger = before })
	return &out
}

func refusedDigestLogged(t *testing.T, log string) {
	t.Helper()
	if strings.Count(log, "Ignored malformed backup content digests") != 1 {
		t.Errorf("logged %q", log)
	}
	// Every invalid value contains this part of the tree in either case.
	if strings.Contains(strings.ToLower(log), digestTree[1:40]) {
		t.Errorf("the log shows the raw value: %s", log)
	}
}

// oldBackups inserts one succeeded backup without a digest per snapshot, as an
// earlier release left them.
func (w *world) oldBackups(t *testing.T, repository string, snapshots ...string) []string {
	t.Helper()
	var out []string
	for _, snapshot := range snapshots {
		id := ids.New(ids.Backup)
		if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at) VALUES($1,$2,$3,'old','succeeded',$4,$5)`, id, repository, w.server, snapshot, w.p.Clock.Now()); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// scan runs one scan job; the same run reuses its command and its result.
func (w *world) scan(t *testing.T, repository, run string) error {
	t.Helper()
	return w.s.Work(t.Context(), backups.JobArgs{Operation: "scan", RepositoryID: repository, RunID: run})
}

// nodeListing is a node's result for the pending listing of the repository.
func (w *world) nodeListing(t *testing.T, repository string, trees map[string]string) *daemonv1.CommandResult {
	t.Helper()
	res := &daemonv1.CommandResult{Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, Snapshots: &daemonv1.SnapshotList{},
		CommandId: w.str(t, `SELECT command_id FROM backups.management_commands WHERE repository_id=$1 AND operation='snapshots' AND state='pending'`, repository)}
	for id, tree := range trees {
		res.Snapshots.Snapshots = append(res.Snapshots.Snapshots, &daemonv1.SnapshotInfo{Id: id, Time: timestamppb.New(w.p.Clock.Now()), Tags: []string{"halvo:backup=x"}, TreeId: tree})
	}
	return res
}

func (w *world) applyListing(t *testing.T, node string, epoch int64, res *daemonv1.CommandResult) (found bool, err error) {
	t.Helper()
	err = db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		var e error
		found, e = w.s.ApplyManagementResultTx(t.Context(), tx, node, epoch, res)
		return e
	})
	return found, err
}

// A backup made before the digest existed gets it from the next listing of its
// node-local repository. A stored digest stays, and so do the backups of other
// repositories.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestContentDigestFromTheNodeListing(t *testing.T) {
	w := opsWorld(t, 5)
	gateway := w.repository(t)
	foreign := w.oldBackups(t, gateway.ID, digestSnapshot)[0]
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repositories SET server_id=NULL WHERE id=$1`, gateway.ID); err != nil {
		t.Fatal(err)
	}
	r := nodeRepository(t, w)
	b, c := strings.Repeat("b", 64), strings.Repeat("c", 64)
	old := w.oldBackups(t, r.ID, digestSnapshot, b, c)
	stored := "restic-tree:" + strings.Repeat("e", 64)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET content_digest=$2 WHERE id=$1`, old[1], stored); err != nil {
		t.Fatal(err)
	}
	if err := w.scan(t, r.ID, "run"); err == nil {
		t.Fatal("the scan finished without the node")
	}
	res := w.nodeListing(t, r.ID, map[string]string{digestSnapshot: digestTree, b: digestTree, c: "", strings.Repeat("d", 64): digestTree})
	if found, err := w.applyListing(t, w.node, 1, res); !found || err != nil {
		t.Fatal(found, err)
	}
	if err := w.scan(t, r.ID, "run"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{old[0]: "restic-tree:" + digestTree + noDigests, old[1]: stored + noDigests, old[2]: noDigests, foreign: noDigests} {
		if got := w.digests(t, id); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	// A snapshot no backup knows is still only evidence.
	if got := w.str(t, `SELECT string_agg(snapshot_id,',') FROM backups.suspicious_snapshots WHERE repository_id=$1`, r.ID); got != strings.Repeat("d", 64) {
		t.Errorf("suspicious snapshots %s", got)
	}
}

// Only the malformed digest of a listing is refused: its backup stays without
// one, the other entries are applied and the scan finishes.
//
// Task: TASK-0550 AC-02 (SPEC-0006 AC-72)
func TestContentDigestListingRefusals(t *testing.T) {
	w := opsWorld(t, 5)
	r := nodeRepository(t, w)
	b, unknown := strings.Repeat("b", 64), strings.Repeat("d", 64)
	old := w.oldBackups(t, r.ID, digestSnapshot, b)
	for name, tree := range invalidDigests {
		t.Run(name, func(t *testing.T) {
			if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET content_digest=NULL`); err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.Pool.Exec(t.Context(), `DELETE FROM backups.suspicious_snapshots`); err != nil {
				t.Fatal(err)
			}
			if err := w.scan(t, r.ID, name); err == nil {
				t.Fatal("the scan finished without the node")
			}
			logged := w.captureLog(t)
			res := w.nodeListing(t, r.ID, map[string]string{digestSnapshot: digestTree, b: tree, unknown: tree})
			if found, err := w.applyListing(t, w.node, 1, res); !found || err != nil {
				t.Fatal(found, err)
			}
			refusedDigestLogged(t, logged.String())
			var stored daemonv1.CommandResult
			var raw []byte
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT result FROM backups.management_commands WHERE command_id=$1`, res.CommandId).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if err := proto.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			for _, info := range stored.GetSnapshots().GetSnapshots() {
				if want := map[string]string{digestSnapshot: digestTree}[info.Id]; info.TreeId != want {
					t.Errorf("the stored listing has tree %q for %s", info.TreeId, info.Id)
				}
			}
			if err := w.scan(t, r.ID, name); err != nil {
				t.Fatal(err)
			}
			for i, want := range []string{"restic-tree:" + digestTree + noDigests, noDigests} {
				if got := w.digests(t, old[i]); got != want {
					t.Errorf("backup %d: %s, want %s", i, got, want)
				}
			}
			if got := w.str(t, `SELECT string_agg(snapshot_id,',') FROM backups.suspicious_snapshots WHERE repository_id=$1`, r.ID); got != unknown {
				t.Errorf("suspicious snapshots %s", got)
			}
		})
	}
}

// A listing from another node or enrollment is not applied at all.
//
// Task: TASK-0550 AC-02 (SPEC-0006 AC-72, S-04)
func TestContentDigestForeignListing(t *testing.T) {
	w := opsWorld(t, 5)
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	r := nodeRepository(t, w)
	w.oldBackups(t, r.ID, digestSnapshot)
	if err := w.scan(t, r.ID, "run"); err == nil {
		t.Fatal("the scan finished without the node")
	}
	state := func() string {
		return w.str(t, `SELECT (SELECT jsonb_agg(to_jsonb(b) ORDER BY id) FROM backups.backups b)::text||(SELECT jsonb_agg(to_jsonb(c) ORDER BY command_id) FROM backups.management_commands c)::text`)
	}
	before := state()
	good := w.nodeListing(t, r.ID, map[string]string{digestSnapshot: digestTree})
	if found, err := w.applyListing(t, other.NodeID, 1, good); found || err != nil {
		t.Errorf("another node: %v %v", found, err)
	}
	if found, err := w.applyListing(t, w.node, 2, good); found || err != nil {
		t.Errorf("another enrollment: %v %v", found, err)
	}
	if err := w.scan(t, r.ID, "run"); err == nil {
		t.Fatal("a refused listing finished the scan")
	}
	if after := state(); after != before {
		t.Errorf("a refused listing changed something:\n%s\n%s", before, after)
	}
}

// A v1.13 node that reports a listing with a malformed digest in its Hello
// stays online and the rest of the listing is applied.
//
// Task: TASK-0550 AC-02 (SPEC-0006 AC-72)
func TestContentDigestMalformedInHello(t *testing.T) {
	allowContractV113(t)
	w := opsWorld(t, 5)
	d := w.p.EnrollNode("wire")
	d.Contract = infra.DeleteFilesContractVersion
	d.MustHello(t)
	w.node = d.NodeID
	w.server, _ = w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
	r := nodeRepository(t, w)
	b := strings.Repeat("b", 64)
	old := w.oldBackups(t, r.ID, digestSnapshot, b)
	if err := w.scan(t, r.ID, "run"); err == nil {
		t.Fatal("the scan finished without the node")
	}
	res := w.nodeListing(t, r.ID, map[string]string{digestSnapshot: digestTree, b: strings.ToUpper(digestTree)})
	if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: res.CommandId, Result: res}}); err != nil {
		t.Fatalf("the Hello was refused: %v", err)
	}
	if err := w.scan(t, r.ID, "run"); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"restic-tree:" + digestTree + noDigests, noDigests} {
		if got := w.digests(t, old[i]); got != want {
			t.Errorf("backup %d: %s, want %s", i, got, want)
		}
	}
}

// allowContractV113 negotiates v1.13, which no release does yet.
func allowContractV113(t *testing.T) {
	t.Helper()
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.DeleteFilesContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })
}

// The panel lists a gateway repository itself: it reads the trees of the
// backups without a digest and of no other known snapshot. A snapshot it
// cannot read does not fail the scan and is tried again by the next one.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestContentDigestFromTheGatewayListing(t *testing.T) {
	w := opsWorld(t, 5)
	r := w.repository(t)
	b, c, d := strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)
	old := w.oldBackups(t, r.ID, digestSnapshot, b, c, d)
	stored := "restic-tree:" + strings.Repeat("e", 64)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET content_digest=$2 WHERE id=$1`, old[1], stored); err != nil {
		t.Fatal(err)
	}
	for id, tree := range map[string]string{digestSnapshot: digestTree, b: digestTree, c: digestTree, d: strings.ToUpper(digestTree)} {
		w.runner.snapshots[id] = backups.Snapshot{ID: id, Tree: tree, Time: w.p.Clock.Now()}
	}
	reads := &readingRunner{runner: w.runner, unreadable: []string{c}}
	w.s.Runner = reads
	want := func(third string) {
		t.Helper()
		for i, digest := range []string{"restic-tree:" + digestTree, stored, third, ""} {
			if got := w.digests(t, old[i]); got != digest+noDigests {
				t.Errorf("backup %d: %s, want %s", i, got, digest)
			}
		}
	}
	if err := w.s.ScanSnapshots(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	want("")
	if !slices.Equal(reads.read, []string{digestSnapshot, c, d}) {
		t.Errorf("read %v", reads.read)
	}
	reads.unreadable, reads.read = nil, nil
	if err := w.s.ScanSnapshots(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	want("restic-tree:" + digestTree)
	if !slices.Equal(reads.read, []string{c, d}) {
		t.Errorf("read again %v", reads.read)
	}
}

// gatewayBackups inserts n old backups whose snapshots the runner can read and
// returns the snapshots in the order the scan takes them.
func (w *world) gatewayBackups(t *testing.T, repository string, n int) []string {
	t.Helper()
	for i := range n {
		id := fmt.Sprintf("%064x", i+1)
		w.oldBackups(t, repository, id)
		w.runner.snapshots[id] = backups.Snapshot{ID: id, Tree: digestTree, Time: w.p.Clock.Now()}
	}
	return strings.Split(w.str(t, `SELECT string_agg(snapshot_id,',' ORDER BY id) FROM backups.backups WHERE repository_id=$1`, repository), ",")
}

// An unreadable target costs a scan three reads, not one per backup.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestGatewayDigestScanStopsOnAnUnreadableTarget(t *testing.T) {
	w := opsWorld(t, 5)
	r := w.repository(t)
	order := w.gatewayBackups(t, r.ID, 60)
	reads := &readingRunner{runner: w.runner, unreadable: order}
	w.s.Runner = reads
	for _, want := range [][]string{order[:3], order[3:6]} {
		reads.read = nil
		if err := w.s.ScanSnapshots(t.Context(), r.ID); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(reads.read, want) {
			t.Errorf("read %d snapshots: %v, want %v", len(reads.read), reads.read, want)
		}
	}
}

// Only read errors in a row stop a scan: single unreadable snapshots between
// readable ones do not.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestGatewayDigestScanSkipsSingleUnreadableSnapshots(t *testing.T) {
	w := opsWorld(t, 5)
	r := w.repository(t)
	order := w.gatewayBackups(t, r.ID, 8)
	reads := &readingRunner{runner: w.runner, unreadable: []string{order[0], order[1], order[3], order[4], order[6]}}
	w.s.Runner = reads
	if err := w.s.ScanSnapshots(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reads.read, order) {
		t.Errorf("read %v, want %v", reads.read, order)
	}
}

// A scan reads at most 50 snapshots, and permanently unreadable ones in front
// do not keep the next scans from the others.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestGatewayDigestScanRotates(t *testing.T) {
	w := opsWorld(t, 5)
	r := w.repository(t)
	order := w.gatewayBackups(t, r.ID, 60)
	bad := slices.Clone(order[:5])
	reads := &readingRunner{runner: w.runner, unreadable: bad}
	w.s.Runner = reads
	scan := func(want []string, missing int) {
		t.Helper()
		reads.read = nil
		if err := w.s.ScanSnapshots(t.Context(), r.ID); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(reads.read, want) {
			t.Errorf("read %d snapshots: %v, want %v", len(reads.read), reads.read, want)
		}
		if got := w.str(t, `SELECT count(*)::text FROM backups.backups WHERE repository_id=$1 AND content_digest IS NULL`, r.ID); got != fmt.Sprint(missing) {
			t.Errorf("%s backups without a digest, want %d", got, missing)
		}
	}
	scan(bad[:3], 60)
	scan(order[3:53], 12)
	scan(append(slices.Clone(order[53:]), bad[:3]...), 5)
	scan([]string{bad[3], bad[4], bad[0]}, 5)
	reads.unreadable = nil
	scan([]string{bad[1], bad[2], bad[3], bad[4], bad[0]}, 0)
	if got := w.str(t, `SELECT count(*)::text FROM backups.maintenance_results WHERE repository_id=$1 AND operation LIKE 'digest/%'`, r.ID); got != "0" {
		t.Errorf("%s markers of read snapshots are left", got)
	}
}

// A context that expires at any point of the digest reads ends them without an
// error, which would repeat the finished prune before the scan. A snapshot
// whose read used up the time goes behind the others.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestGatewayDigestScanEndsWithItsContext(t *testing.T) {
	const store = "UPDATE backups.backups SET content_digest"
	for name, statement := range map[string]string{
		"selection": "SELECT b.snapshot_id FROM backups.backups", "marker": "INSERT INTO backups.maintenance_results", "read": "", "store": store, "cleanup": "DELETE FROM backups.maintenance_results",
	} {
		t.Run(name, func(t *testing.T) {
			w := opsWorld(t, 5)
			r := w.repository(t)
			order := w.gatewayBackups(t, r.ID, 2)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reads := &readingRunner{runner: w.runner}
			w.s.Runner = reads
			if statement == "" {
				reads.before = cancel
			}
			pool := w.s.Pool
			w.s.Pool = w.p.TracedPool(func(sql string) {
				if statement != "" && strings.Contains(sql, statement) {
					cancel()
				}
			})
			if err := w.s.ScanSnapshots(ctx, r.ID); err != nil {
				t.Fatal(err)
			}
			if ctx.Err() == nil {
				t.Fatal("the context did not expire")
			}
			if name != "read" {
				return
			}
			w.s.Pool, reads.before, reads.read = pool, nil, nil
			if err := w.s.ScanSnapshots(t.Context(), r.ID); err != nil {
				t.Fatal(err)
			}
			if want := []string{order[1], order[0]}; !slices.Equal(reads.read, want) {
				t.Errorf("read %v, want %v", reads.read, want)
			}
		})
	}
}

// readingRunner records the snapshots it reads and fails some of them.
type readingRunner struct {
	*runner
	unreadable []string
	read       []string
	before     func()
}

func (r *readingRunner) CatSnapshot(ctx context.Context, repo backups.Repo, id string) (backups.Snapshot, error) {
	r.read = append(r.read, id)
	if r.before != nil {
		r.before()
	}
	if slices.Contains(r.unreadable, id) {
		return backups.Snapshot{}, errors.New("unreadable")
	}
	return r.runner.CatSnapshot(ctx, repo, id)
}

// The archive digest is null until the node of a prepared download reports its
// export. The same bytes keep the first time, other bytes replace both. A
// malformed digest, another node, another enrollment and an unknown download
// change nothing.
//
// Task: TASK-0550 AC-01 AC-02 (SPEC-0006 AC-72, S-04)
func TestArchiveDigestFromAnExport(t *testing.T) {
	w := opsWorld(t, 2)
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/backups/" + b.Id + "/download", Cookie: w.cookie})
	if res.Status != http.StatusAccepted {
		t.Fatalf("download: %d %s", res.Status, res.Body)
	}
	var grant openapi.BackupDownloadGrant
	res.JSON(t, &grant)
	seq := map[string]uint64{}
	report := func(node string, download, sha string) {
		t.Helper()
		seq[node]++
		ack, err := w.p.App.NodeLink.ProcessOperation(t.Context(), node, 1, &daemonv1.OperationEvent{Epoch: 1, Seq: seq[node], Event: &daemonv1.OperationEvent_ExportReady{
			ExportReady: &daemonv1.BackupExportReady{DownloadId: download, ExportId: "exp_1", SizeBytes: 10, Sha256: sha}}})
		if err != nil || ack.GetSeq() != seq[node] {
			t.Fatalf("event %d of %s: %v %v", seq[node], node, ack, err)
		}
	}
	refusals := func(when string) {
		t.Helper()
		before := w.digests(t, b.Id)
		sha := strings.Repeat("9", 64)
		report(w.node, grant.DownloadId, "")
		for _, bad := range invalidDigests {
			report(w.node, grant.DownloadId, bad)
		}
		report(w.node, "bdl_unknown", sha)
		report(other.NodeID, grant.DownloadId, sha)
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			return w.s.ApplyExportReadyTx(t.Context(), tx, w.node, 2, &daemonv1.BackupExportReady{DownloadId: grant.DownloadId, Sha256: sha})
		}); problem.CodeOf(err) != apierrors.NotFound {
			t.Errorf("another enrollment: %v", err)
		}
		if after := w.digests(t, b.Id); after != before {
			t.Errorf("%s: a refused report changed %s to %s", when, before, after)
		}
	}
	check := func(sha string, at time.Time) {
		t.Helper()
		got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id)
		if err != nil {
			t.Fatal(err)
		}
		if got.ArchiveSha256 == nil || *got.ArchiveSha256 != sha || got.ArchiveSha256At == nil || !got.ArchiveSha256At.Equal(at) {
			t.Errorf("archive digest %v at %v, want %s at %v", got.ArchiveSha256, got.ArchiveSha256At, sha, at)
		}
	}
	if got := w.digests(t, b.Id); got != noDigests {
		t.Fatalf("before an export: %s", got)
	}
	refusals("before an export")
	first := w.p.Clock.Now()
	report(w.node, grant.DownloadId, digestTree)
	check(digestTree, first)
	refusals("after an export")
	w.p.Clock.Advance(time.Minute)
	report(w.node, grant.DownloadId, digestTree)
	check(digestTree, first)
	report(w.node, grant.DownloadId, digestSnapshot)
	check(digestSnapshot, w.p.Clock.Now())
}

// Over the wire a digest needs a v1.13 node. From an older one the panel drops
// it and keeps the result, as it does with a malformed one.
//
// Task: TASK-0550 AC-01 AC-02 (SPEC-0006 AC-72)
func TestContentDigestNeedsContractV113(t *testing.T) {
	allowContractV113(t)
	for _, c := range []struct{ contract, tree, state, want string }{
		{infra.DeleteFilesContractVersion, digestTree, "succeeded", "restic-tree:" + digestTree},
		{infra.DeleteFilesContractVersion, strings.ToUpper(digestTree), "succeeded", ""},
		{infra.UploadSFTPContractVersion, digestTree, "succeeded", ""},
		{infra.UploadSFTPContractVersion, strings.ToUpper(digestTree), "succeeded", ""},
	} {
		t.Run(c.contract+" "+c.tree[10:16], func(t *testing.T) {
			w := opsWorld(t, 5)
			d := w.p.EnrollNode("wire")
			d.Contract = c.contract
			d.MustHello(t)
			w.node = d.NodeID
			w.server, _ = w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
			if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='offline',backup_limit=5 WHERE id=$1`, w.server); err != nil {
				t.Fatal(err)
			}
			b := w.createBackup(t, false)
			cmd := w.deliverBackup(t, b)
			if err := d.Connect(t).Send(backupResult(w, cmd, c.tree)); err != nil {
				t.Fatal(err)
			}
			paneltest.Eventually(t, 10*time.Second, "the backup to be settled", func() bool {
				return w.str(t, `SELECT state FROM backups.backups WHERE id=$1`, b.Id) == c.state
			})
			if got := w.digests(t, b.Id); got != c.want+noDigests {
				t.Errorf("stored %s, want %s", got, c.want)
			}
		})
	}
}

// A listing stores digests under the lock of the repository, taken before any
// backup is locked, as every other writer of several backups does.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestContentDigestListingLocksTheRepositoryFirst(t *testing.T) {
	w := opsWorld(t, 5)
	r := nodeRepository(t, w)
	old := w.oldBackups(t, r.ID, digestSnapshot)[0]
	if err := w.scan(t, r.ID, "run"); err == nil {
		t.Fatal("the scan finished without the node")
	}
	if found, err := w.applyListing(t, w.node, 1, w.nodeListing(t, r.ID, map[string]string{digestSnapshot: digestTree})); !found || err != nil {
		t.Fatal(found, err)
	}
	holder, err := w.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	// This lock conflicts with FOR UPDATE only, not with the foreign keys.
	if _, err := holder.Exec(t.Context(), `SELECT 1 FROM backups.repositories WHERE id=$1 FOR KEY SHARE`, r.ID); err != nil {
		t.Fatal(err)
	}
	done, finished := make(chan error, 1), make(chan struct{})
	go func() {
		done <- w.s.Work(t.Context(), backups.JobArgs{Operation: "scan", RepositoryID: r.ID, RunID: "run"})
		close(finished)
	}()
	w.p.WaitReadyOrBlocked(t, finished)
	select {
	case <-finished:
		t.Fatal("the listing did not wait for the repository")
	default:
	}
	if _, err := holder.Exec(t.Context(), `SELECT 1 FROM backups.backups WHERE id=$1 FOR UPDATE NOWAIT`, old); err != nil {
		t.Fatalf("a backup is locked before its repository: %v", err)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, done); err != nil {
		t.Fatal(err)
	}
	if got := w.digests(t, old); got != "restic-tree:"+digestTree+noDigests {
		t.Errorf("stored %s", got)
	}
}

// Only a succeeded backup takes a digest from a listing.
//
// Task: TASK-0550 AC-02 (SPEC-0006 AC-72)
func TestContentDigestListingSkipsUnfinishedBackups(t *testing.T) {
	w := opsWorld(t, 5)
	r := nodeRepository(t, w)
	b := strings.Repeat("b", 64)
	old := w.oldBackups(t, r.ID, digestSnapshot, b)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET state='failed' WHERE id=$1`, old[1]); err != nil {
		t.Fatal(err)
	}
	if err := w.scan(t, r.ID, "run"); err == nil {
		t.Fatal("the scan finished without the node")
	}
	if found, err := w.applyListing(t, w.node, 1, w.nodeListing(t, r.ID, map[string]string{digestSnapshot: digestTree, b: digestTree})); !found || err != nil {
		t.Fatal(found, err)
	}
	if err := w.scan(t, r.ID, "run"); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"restic-tree:" + digestTree + noDigests, noDigests} {
		if got := w.digests(t, old[i]); got != want {
			t.Errorf("backup %d: %s, want %s", i, got, want)
		}
	}
}

// An export that finishes after its backup was deleted or lost its success
// stores no archive digest.
//
// Task: TASK-0550 AC-02 (SPEC-0006 AC-72)
func TestArchiveDigestSkipsDeletedAndFailedBackups(t *testing.T) {
	w := opsWorld(t, 2)
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/backups/" + b.Id + "/download", Cookie: w.cookie})
	if res.Status != http.StatusAccepted {
		t.Fatalf("download: %d %s", res.Status, res.Body)
	}
	var grant openapi.BackupDownloadGrant
	res.JSON(t, &grant)
	for _, c := range []struct{ name, change, want string }{
		{"failed", `state='failed',deleted_at=NULL`, ""},
		{"deleted", `state='succeeded',deleted_at=now()`, ""},
		{"kept", `state='succeeded',deleted_at=NULL`, digestTree},
	} {
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET `+c.change+` WHERE id=$1`, b.Id); err != nil {
			t.Fatal(err)
		}
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			return w.s.ApplyExportReadyTx(t.Context(), tx, w.node, 1, &daemonv1.BackupExportReady{DownloadId: grant.DownloadId, Sha256: digestTree})
		}); err != nil {
			t.Fatal(err)
		}
		if got := w.str(t, `SELECT coalesce(archive_sha256,'') FROM backups.backups WHERE id=$1`, b.Id); got != c.want {
			t.Errorf("%s: stored %q, want %q", c.name, got, c.want)
		}
	}
}
