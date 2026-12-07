package servers_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

func TestProvisioningRetryGuardsAndRollback(t *testing.T) {
	f := newFixture(t)
	f.send(paneltest.Result(f.create, "runtime_failed"))
	for _, tc := range []struct {
		path, cookie, code string
		status             int
	}{
		{"/api/client/servers/" + f.srv + "/reinstall", f.owner, "server_not_ready", http.StatusConflict},
		{"/api/application/servers/" + f.srv + "/reinstall", f.owner, "forbidden", http.StatusForbidden},
	} {
		res := f.p.Do(paneltest.Request{Method: http.MethodPost, Path: tc.path, Cookie: tc.cookie})
		if res.Status != tc.status || res.Code() != tc.code {
			t.Fatalf("retry guard: %d %s", res.Status, res.Body)
		}
	}
	f.p.App.Servers.SetBeforeCommit(func(context.Context, pgx.Tx) error { return errors.New("injected retry rollback") })
	res := f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + f.srv + "/reinstall", Cookie: f.admin})
	if res.Status != http.StatusInternalServerError {
		t.Fatalf("rollback: %d %s", res.Status, res.Body)
	}
	f.p.App.Servers.SetBeforeCommit(nil)
	if s := f.get(); s.Provisioning != "failed" || s.LastCommand.ID != f.create || s.ProvisioningErrorType == nil {
		t.Fatalf("rollback changed provisioning: %+v", s)
	}
	var commands, jobs int
	if err := f.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM servers.commands WHERE server_id=$1`, f.srv).Scan(&commands); err != nil {
		t.Fatal(err)
	}
	if err := f.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM river_job WHERE kind='servers.deliver_command'`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if commands != 1 || jobs != 1 {
		t.Fatalf("retry rollback leaked intent/outbox: %d commands, %d jobs", commands, jobs)
	}
}

func TestAdminReinstallRetriesFailedProvisioning(t *testing.T) {
	for _, failure := range []string{"runtime_failed", "expired", "lost"} {
		t.Run(failure, func(t *testing.T) {
			f := newFixture(t)
			switch failure {
			case "expired":
				if _, err := f.p.Pool.Exec(t.Context(), `UPDATE servers.commands SET expires_at=$2 WHERE id=$1`, f.create, f.p.Clock.Now().Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
				f.p.Clock.Advance(time.Minute)
				f.deliver(f.create)
				f.send(paneltest.Heartbeat())
			case "lost":
				deadline := f.p.Clock.Now().Add(time.Minute)
				f.send(paneltest.Accepted(f.create, deadline))
				f.p.Clock.Advance(time.Minute + servers.LostGrace)
				if err := f.p.App.Servers.Sweep(t.Context()); err != nil {
					t.Fatal(err)
				}
				f.send(paneltest.Heartbeat())
			default:
				f.send(paneltest.Result(f.create, failure))
			}
			if f.get().Provisioning != "failed" {
				t.Fatal("fixture did not fail provisioning")
			}
			path := "/api/application/servers/" + f.srv + "/reinstall"
			var wg sync.WaitGroup
			responses := make(chan paneltest.Response, 2)
			for range 2 {
				wg.Go(func() { responses <- f.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: f.admin}) })
			}
			wg.Wait()
			close(responses)
			var retry string
			for res := range responses {
				if res.Status == http.StatusAccepted {
					if retry != "" {
						t.Fatal("concurrent retry queued twice")
					}
					var out struct {
						CommandID string `json:"command_id"`
					}
					res.JSON(t, &out)
					retry = out.CommandID
				} else if res.Status != http.StatusConflict || res.Code() != "server_not_ready" {
					t.Fatalf("retry: %d %s", res.Status, res.Body)
				}
			}
			if retry == "" || retry == f.create {
				t.Fatal("no fresh create command")
			}
			if s := f.get(); s.Provisioning != "pending" || s.ProvisioningErrorType != nil || s.LastCommand.ID != retry || s.LastCommand.Action != "create" {
				t.Fatalf("retry state: %+v", s)
			}
			f.send(paneltest.Accepted(f.create, f.p.Clock.Now().Add(time.Minute)), paneltest.Result(f.create, ""))
			if f.get().Provisioning != "pending" {
				t.Fatal("superseded result settled the new attempt")
			}
			f.deliver(retry)
			if cmd := f.expectCommand(retry); cmd.GetCreateServer().GetServerId() != f.srv {
				t.Fatal("retry changed server identity or command type")
			}
			f.send(paneltest.Result(retry, ""))
			if f.get().Provisioning != "ready" {
				t.Fatal("retry did not recover server")
			}
		})
	}
}

func TestTransferSweepFairnessAndBackoff(t *testing.T) {
	w := newTW(t)
	old := w.p.Clock.Now().Add(-time.Hour)
	// More than a sweep batch can remain committed while the source is lost.
	for range 501 {
		id := ids.New(ids.Transfer)
		w.exec(`INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,state,take_node_local_repository,start_on_completion,created_at)
 VALUES($1,$2,$3,$4,'committed',false,false,$5)`, id, w.srv, w.src.NodeID, w.dst.NodeID, old)
		w.exec(`INSERT INTO servers.transfer_cleanups(transfer_id,node_id,server_id,kind,created_at) VALUES($1,$2,$3,'pending_transfer_cleanup',$4)`, id, w.src.NodeID, w.srv, old)
	}
	future := ids.New(ids.Transfer)
	deadline := w.p.Clock.Now().Add(time.Hour)
	w.exec(`INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,state,take_node_local_repository,start_on_completion,created_at,next_step_at)
 VALUES($1,$2,$3,$4,'committed',false,false,$5,$6)`, future, w.srv, w.src.NodeID, w.dst.NodeID, old, deadline)
	latest := w.mustStart()
	w.exec(`UPDATE river_job SET state='discarded',finalized_at=$1 WHERE kind='servers.transfer_advance'`, w.p.Clock.Now())
	for range 2 {
		if err := w.p.App.Servers.SweepTransfers(t.Context()); err != nil {
			t.Fatal(err)
		}
		w.p.Clock.Advance(10 * time.Second)
	}
	if n := w.n(`SELECT count(*) FROM servers.transfers WHERE id<>$1 AND next_step_at IS NOT NULL`, future); n != 501 {
		t.Fatalf("only %d/501 stuck transfers received a sweep turn", n)
	}
	var got time.Time
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT next_step_at FROM servers.transfers WHERE id=$1`, future).Scan(&got); err != nil || !got.Equal(deadline) {
		t.Fatalf("future backoff changed: %s %v", got, err)
	}
	if w.str(`SELECT prepare_command_id FROM servers.transfers WHERE id=$1`, latest) == "" {
		t.Fatal("new transfer starved behind stuck cleanups after its wake job failed")
	}
}

func TestTransferSweepPreservesCommitRetryDelay(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	command := w.cmd(id, "commit_command_id")
	// A sweep while the command is still pending leaves a fairness timestamp.
	if err := w.p.App.Servers.SweepTransfers(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(10 * time.Second)
	w.result(w.dst, command, "node_offline", nil)
	if err := w.p.App.Servers.SweepTransfers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := w.cmd(id, "commit_command_id"); got != command {
		t.Fatal("sweep bypassed the commit retry backoff")
	}
	w.p.Clock.Advance(time.Minute)
	if err := w.p.App.Servers.SweepTransfers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := w.cmd(id, "commit_command_id"); got == command {
		t.Fatal("due commit did not retry after the full backoff")
	}
}
