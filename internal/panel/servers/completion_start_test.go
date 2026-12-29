package servers_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0533 AC-03
func TestStartOnCompletion(t *testing.T) {
	f := newEggFixture(t)
	checkCompletionStart(t, f, false, false)
	for _, tc := range []struct {
		name        string
		skipInstall bool
		createCode  string
		installCode string
		wantStart   bool
	}{
		{name: "failed install", installCode: "install_failed"},
		{name: "skipped install", skipInstall: true, wantStart: true},
		{name: "failed provisioning", createCode: "internal"},
		{name: "successful install after restart", wantStart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.newServer(map[string]any{"start_on_completion": true, "skip_install": tc.skipInstall})
			wantStatus(t, "create with initial start", res, http.StatusCreated, "")
			var srv apiServer
			res.JSON(t, &srv)
			f.srv, f.create = srv.ID, srv.LastCommand.ID
			checkCompletionStart(t, f, true, false)
			if tc.createCode != "" || tc.skipInstall {
				f.send(paneltest.Result(f.create, tc.createCode))
			} else {
				install := f.provision()
				checkCompletionStart(t, f, true, false)
				if tc.wantStart {
					restarted, err := app.New(app.Options{
						Pool: paneltest.PoolFor(t, f.p.DBURL), Clock: f.p.Clock, Logger: f.p.Logger,
						PublicURL: f.p.PublicURL, Dev: true, Signing: f.p.Signing,
						Master: f.p.App.Servers.Master, Registry: f.p.App.Registry,
					})
					if err != nil {
						t.Fatal(err)
					}
					f.p.App = restarted
					checkCompletionStart(t, f, true, false)
				}
				exit := int32(0)
				if tc.installCode != "" {
					exit = 1
				}
				result := installResult(install, tc.installCode, &exit)
				if tc.wantStart {
					epoch, _ := f.p.Cursor(f.d.NodeID)
					for range 2 {
						if _, err := f.p.App.NodeLink.Process(t.Context(), f.d.NodeID, epoch, result); err != nil {
							t.Fatal(err)
						}
					}
				} else {
					f.send(result, result)
				}
			}
			job := checkCompletionStart(t, f, false, tc.wantStart)
			if tc.wantStart {
				for range 2 {
					if err := f.p.App.Servers.StartOnCompletion(t.Context(), job); err != nil {
						t.Fatal(err)
					}
				}
			}
			var count int
			if err := f.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM servers.commands WHERE server_id=$1 AND action='start'`, srv.ID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if tc.wantStart {
				if count != 1 {
					t.Fatalf("queued starts = %d, want 1", count)
				}
				f.deliver(job.StartID)
				cmd := f.expectCommand(job.StartID)
				if cmd.GetStartServer().GetServerId() != srv.ID {
					t.Fatal("expected a start for the new server")
				}
			} else if count != 0 {
				t.Fatalf("failed provisioning queued %d starts", count)
			}
		})
	}
}

// The start waits in a job. What the panel itself brings to the node meanwhile
// does not call it off; a change made on the server still does.
//
// Task: TASK-0535 AC-02
func TestStartOnCompletionAfterAChange(t *testing.T) {
	f := newEggFixture(t)
	patch := func(path string, body map[string]any) {
		t.Helper()
		okStatus(t, path, f.p.Do(paneltest.Request{Method: http.MethodPatch, Path: path, Cookie: f.admin, Body: body}), http.StatusOK)
	}
	count := func(action string) (n int) {
		t.Helper()
		if err := f.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = $2`, f.srv, action).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i, tc := range []struct {
		name          string
		change        func()
		syncs, starts int
	}{
		{"crash defaults of the node", func() {
			patch("/api/application/nodes/"+f.d.NodeID, map[string]any{"disk_overallocation_percent": nil, "memory_overallocation_percent": nil,
				"reserved_shared_cores": nil, "memory_reserve_mib": nil, "crash_defaults": crash(false, true, 60, 2)})
			// The node reports the new server before the sweep.
			if _, err := f.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET runtime_state = 'offline' WHERE id = $1`, f.srv); err != nil {
				t.Fatal(err)
			}
			if err := f.p.App.Servers.Sweep(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, 1, 1},
		{"image of the server", func() {
			patch("/api/application/servers/"+f.srv+"/startup", map[string]any{"expected_generation": 1, "custom_image": "ghcr.io/x/y:1"})
		}, 0, 0},
	} {
		res := f.newServer(map[string]any{"start_on_completion": true, "skip_install": true})
		wantStatus(t, "create", res, http.StatusCreated, "")
		var srv apiServer
		res.JSON(t, &srv)
		f.srv, f.create = srv.ID, srv.LastCommand.ID
		f.send(paneltest.Result(f.create, ""))
		job := checkCompletionStart(t, f, false, true)
		tc.change()
		if err := f.p.App.Servers.StartOnCompletion(t.Context(), job); err != nil {
			t.Fatal(err)
		}
		if syncs, starts := count("update_resources"), count("start"); syncs != tc.syncs || starts != tc.starts {
			t.Errorf("%d, %s: %d syncs and %d starts, want %d and %d", i, tc.name, syncs, starts, tc.syncs, tc.starts)
		}
	}
}

func checkCompletionStart(t *testing.T, f *eggFixture, wantFlag, wantJob bool) servers.CompletionStartArgs {
	t.Helper()
	var flag bool
	if err := f.p.Pool.QueryRow(t.Context(), `SELECT start_on_completion FROM servers.servers WHERE id=$1`, f.srv).Scan(&flag); err != nil || flag != wantFlag {
		t.Fatalf("start flag = %v, want %v: %v", flag, wantFlag, err)
	}
	var job servers.CompletionStartArgs
	rows, err := f.p.Pool.Query(t.Context(), `SELECT args FROM river_job WHERE kind=$1 AND args->>'server_id'=$2`,
		job.Kind(), f.srv)
	if err != nil {
		t.Fatal(err)
	}
	if !wantJob {
		_, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[[]byte])
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("expected no completion job: %v", err)
		}
		return job
	}
	raw, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatal(err)
	}
	return job
}

// Task: TASK-0533 AC-03
func TestStartOnCompletionWaitsForRestore(t *testing.T) {
	f := newEggFixture(t)
	ctx := t.Context()
	now := f.p.Clock.Now()
	target, repo, backup := ids.New(ids.BackupTarget), ids.New(ids.BackupRepository), ids.New(ids.Backup)
	if _, err := f.p.Pool.Exec(ctx, `INSERT INTO backups.targets(id,name,kind,created_at)
		VALUES($1,'initial restore fixture','node_local',$2)`, target, now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.p.Pool.Exec(ctx, `INSERT INTO backups.repositories
		(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,
		credential_password,state,bound_bytes,created_at)
		VALUES($1,$2,$2,'source',$3,$4,$1,''::bytea,'fixture',''::bytea,'ready',1073741824,$5)`,
		repo, f.srv, target, f.d.NodeID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at)
		VALUES($1,$2,$3,'initial restore fixture','succeeded',repeat('a',64),$4)`, backup, repo, f.srv, now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		code  string
		phase daemonv1.RestorePhase
	}{
		{name: "failed restore", code: "backup_failed", phase: daemonv1.RestorePhase_RESTORE_PHASE_ACCEPTED},
		{name: "successful restore", phase: daemonv1.RestorePhase_RESTORE_PHASE_DONE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.newServer(map[string]any{"start_on_completion": true, "from_backup_id": backup})
			wantStatus(t, "create from backup with initial start", res, http.StatusCreated, "")
			var srv apiServer
			res.JSON(t, &srv)
			f.srv = srv.ID
			f.send(paneltest.Result(srv.LastCommand.ID, ""))
			var restoreCommand string
			if err := f.p.Pool.QueryRow(ctx, `SELECT id FROM backups.operation_commands WHERE server_id=$1 AND operation='restore'`, srv.ID).
				Scan(&restoreCommand); err != nil {
				t.Fatal(err)
			}
			checkCompletionStart(t, f, true, false)
			result := paneltest.ResultMsg(restoreCommand, tc.code)
			result.CompletedAt = timestamppb.New(now)
			result.Restore = &daemonv1.RestoreOutcome{PhaseReached: tc.phase}
			msg := &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}
			f.send(msg, msg)
			job := checkCompletionStart(t, f, false, tc.code == "")
			if tc.code != "" {
				return
			}
			if err := f.p.App.Servers.StartOnCompletion(ctx, job); err != nil {
				t.Fatal(err)
			}
			f.deliver(job.StartID)
			if cmd := f.expectCommand(job.StartID); cmd.GetStartServer().GetServerId() != srv.ID {
				t.Fatal("expected a start after the initial restore")
			}
		})
	}
}
