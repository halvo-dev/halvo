package servers_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// secondRepository gives the server a repository in another node-local target,
// as after a change of the default target, and returns its ID.
func (w *repoWorld) secondRepository(name string) string {
	w.t.Helper()
	s, ctx := w.p.App.Backups, w.t.Context()
	w.exec(`UPDATE backups.targets SET is_default=false`)
	if _, err := s.SaveTarget(ctx, w.subject(), "", backups.TargetInput{Name: name, Kind: openapi.NodeLocal, IsDefault: true}); err != nil {
		w.t.Fatal(err)
	}
	var repo string
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		r, err := s.EnsureRepositoryTx(ctx, tx, w.srv)
		repo = r.ID
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
	if repo == w.repo {
		w.t.Fatal("the server has only one repository")
	}
	w.exec(`UPDATE backups.repositories SET state='ready' WHERE id=$1`, repo)
	return repo
}

// addBackup stores a backup in a repository of the server.
func (w *repoWorld) addBackup(repo, state string, snapshot *string) string {
	w.t.Helper()
	id := ids.New(ids.Backup)
	w.exec(`INSERT INTO backups.backups (id, repository_id, server_id, name, state, snapshot_id, attempt_id, created_at) VALUES ($1, $2, $3, 'b', $4, $5, $1, now())`,
		id, repo, w.srv, state, snapshot)
	return id
}

func (w *repoWorld) batch(take bool) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/transfers/batch", Cookie: w.admin,
		Body: map[string]any{"server_ids": []string{w.srv}, "target_node_id": w.dst.NodeID, "take_node_local_repository": take,
			"allocation_strategy": map[string]any{"auto": autoAny()}}})
}

func (w *repoWorld) nodeOfRepository(repo string) string {
	return w.str(`SELECT max(node_id) FROM backups.repositories WHERE id=$1`, repo)
}

// commit drives a started transfer until the target confirmed the commit.
func (w *repoWorld) commit(id string) {
	w.t.Helper()
	w.toVerified(id)
	w.advance(id)
	w.wantState("commit sent", id, servers.TransferCommitting)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.advance(id)
	w.wantState("commit confirmed", id, servers.TransferCommitted)
}

// cleaned ends a committed transfer with the source's cleanup.
func (w *repoWorld) cleaned(id string) {
	w.t.Helper()
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", nil)
	w.advance(id)
	w.wantState("cleaned", id, servers.TransferDone)
}

// A transfer carries one repository. A server with backups in two of them
// would lose those of the other one with the cleanup of the source, so nothing
// starts. Without the repository the transfer deletes the backups as before.
//
// Task: TASK-0654 AC-01
// Task: TASK-0654 AC-03
func TestTransferWithTwoFilledRepositories(t *testing.T) {
	t.Parallel()
	digit := strings.Repeat("e", 64)
	for name, start := range map[string]func(w *repoWorld, take bool) paneltest.Response{
		"single": func(w *repoWorld, take bool) paneltest.Response {
			return w.start(w.srv, map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": autoAny()}, "take_node_local_repository": take})
		},
		"batch": (*repoWorld).batch,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newRepoWorld(t)
			w.t = t
			second := w.secondRepository("second")
			w.addBackup(second, "succeeded", &digit)
			res := start(w, true)
			wantStatus(t, "both filled", res, http.StatusUnprocessableEntity, "validation_failed")
			for _, part := range []string{`"/take_node_local_repository"`, w.srv, "more than one", "Delete", "without the node-local repository"} {
				if !strings.Contains(string(res.Body), part) {
					t.Errorf("%s does not say %q", res.Body, part)
				}
			}
			if n := w.n(`SELECT (SELECT count(*) FROM servers.transfers) + (SELECT count(*) FROM infra.allocations WHERE hold_state IS NOT NULL)`); n != 0 {
				t.Fatalf("%d rows of a refused transfer", n)
			}
			wantStatus(t, "without the repository", start(w, false), http.StatusAccepted, "")
			w.commit(w.str(`SELECT id FROM servers.transfers`))
			for _, repo := range []string{w.repo, second} {
				if got := w.nodeOfRepository(repo); got != w.src.NodeID {
					t.Errorf("repository on %s", got)
				}
			}
		})
	}
}

// The repository that is streamed is the one that moves: the one with the
// backups, whichever is the newer one. An empty one next to it, also with a
// failed attempt or a deleted backup in it, does not count and is deleted with
// the server on the source.
//
// Task: TASK-0654 AC-02
func TestTransferMovesOnlyTheStreamedRepository(t *testing.T) {
	t.Parallel()
	digit := strings.Repeat("e", 64)
	for name, filled := range map[string]string{"the older one": "first", "the newer one": "second"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newRepoWorld(t)
			second := w.secondRepository("second")
			moves, stays := w.repo, second
			if filled == "second" {
				w.addBackup(second, "succeeded", &digit)
				w.exec(`UPDATE backups.backups SET deleted_at=now(), deletion_state=NULL WHERE repository_id=$1`, w.repo)
				moves, stays = second, w.repo
			} else {
				w.exec(`UPDATE backups.backups SET deleted_at=now() WHERE id=$1`, w.addBackup(second, "succeeded", &digit))
			}
			w.addBackup(stays, "failed", nil)

			in, out := w.dst.Connect(t), w.src.Connect(t)
			id := w.begin()
			prep := w.cmd(id, "prepare_command_id")
			if got := w.deliver(in, prep).GetPrepareTransferIn(); !got.GetTakeNodeLocalRepository() || got.GetRepositoryId() != moves || got.GetRepository().GetRepositoryId() != moves {
				t.Fatalf("the target prepares for %s, want %s", got.GetRepositoryId(), moves)
			}
			w.accept(w.dst, prep)
			w.advance(id)
			if got := w.deliver(out, w.cmd(id, "out_command_id")).GetTransferOut(); !got.GetTakeNodeLocalRepository() || got.GetRepositoryId() != moves {
				t.Fatalf("the source streams %s, want %s", got.GetRepositoryId(), moves)
			}
			w.commit(id)
			if got := w.nodeOfRepository(moves); got != w.dst.NodeID {
				t.Fatalf("the streamed repository is on %s", got)
			}
			if got := w.nodeOfRepository(stays); got != w.src.NodeID {
				t.Fatalf("the other repository is on %s", got)
			}
			w.cleaned(id)
			if got := w.str(`SELECT coalesce(server_id,'none')||' '||delete_requested::text FROM backups.repositories WHERE id=$1`, stays); got != "none true" {
				t.Fatalf("the repository on the source: %s", got)
			}
			if got := w.str(`SELECT server_id FROM backups.repositories WHERE id=$1`, moves); got != w.srv {
				t.Fatal("the streamed repository left the server")
			}
		})
	}
}

// A revert brings back what the commit moved and nothing else.
//
// Task: TASK-0654 AC-02
func TestRevertMovesOnlyTheStreamedRepository(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	second := w.secondRepository("second")
	elsewhere := w.p.EnrollNode("elsewhere")
	w.exec(`UPDATE backups.repositories SET node_id=$2 WHERE id=$1`, second, elsewhere.NodeID) // an earlier source, not cleaned up yet
	id := w.begin()
	w.toVerified(id)
	w.advance(id)
	if got := w.nodeOfRepository(w.repo); got != w.dst.NodeID {
		t.Fatalf("the repository is on %s after the commit", got)
	}
	w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
	w.advance(id)
	wantStatus(t, "revert", w.post("revert"), http.StatusAccepted, "")
	w.advance(id)
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
	w.advance(id)
	w.sourceReleased(id)
	if first, other := w.nodeOfRepository(w.repo), w.nodeOfRepository(second); first != w.src.NodeID || other != elsewhere.NodeID {
		t.Fatalf("repositories on %s and %s", first, other)
	}
}

// A transfer that an older panel started for such a server ends on the source
// instead of losing a repository.
//
// Task: TASK-0654 AC-01
func TestRunningTransferWithTwoFilledRepositoriesFails(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	second := w.secondRepository("second")
	id := w.begin()
	w.toVerified(id)
	digit := strings.Repeat("e", 64)
	w.addBackup(second, "succeeded", &digit)
	w.advance(id)
	w.wantState("two filled repositories", id, servers.TransferCanceling)
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", func(r *daemonv1.CommandResult) {
		r.CancelTransfer = &daemonv1.CancelTransferOutcome{FenceReleased: true}
	})
	w.advance(id)
	w.wantState("the end", id, servers.TransferFailed)
	for _, repo := range []string{w.repo, second} {
		if got := w.nodeOfRepository(repo); got != w.src.NodeID {
			t.Errorf("repository on %s", got)
		}
	}
}
