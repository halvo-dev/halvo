package httpapi_test

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// AC: SPEC-0006 AC-27
// AC: SPEC-0006 AC-39
func TestNoSPEC0006StubsLeft(t *testing.T) {
	t.Parallel()
	// D58's temporary 501 wiring has been replaced by the real handlers;
	// TestPermissionMatrix exercises every generated operation through them.
	set := "spec0006" + "StubbedOperations"
	root, err := os.OpenRoot("..")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		if strings.HasPrefix(entry.Name(), "spec0006_") {
			t.Errorf("stub file %s remains", path)
		}
		data, err := fs.ReadFile(root.FS(), path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), set) {
			t.Errorf("%s still names the temporary stub set", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type backupMatrixGateway struct{}

func (backupMatrixGateway) Probe(context.Context, backups.Target) error { return nil }
func (backupMatrixGateway) Sync(context.Context, backups.Target, []backups.Credential) error {
	return nil
}

func (w *world) backupTarget() string {
	id := ids.New(ids.BackupTarget)
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO backups.targets(id,name,kind,created_at) VALUES($1,'matrix','node_local',$2)`, id, w.p.Clock.Now()); err != nil {
		w.p.T.Fatal(err)
	}
	return id
}

func (w *world) backupRepository() string {
	target := w.backupTarget()
	id := ids.New(ids.BackupRepository)
	_, err := w.p.Pool.Exec(context.Background(), `INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,node_id,target_id,path,state,server_key,credential_user,credential_password,bound_bytes,created_at)
 VALUES($1,$2,'matrix',$3,$4,$1,'ready',$5,$1,$5,1073741824,$6)`, id, w.serverID, w.nodeID, target, []byte("encrypted-fixture"), w.p.Clock.Now())
	if err != nil {
		w.p.T.Fatal(err)
	}
	return id
}

// backupDownloadPath is a preparing download grant of the user u, on a node
// that builds no exports, like every grant of this suite.
func (w *world) backupDownloadPath(u paneltest.User) string {
	path := w.operationBackupPath()
	id := ids.New(ids.BackupDownload)
	backup := path[len("/api/client/servers/"+w.serverID+"/backups/"):]
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO backups.downloads(id,backup_id,user_id,token_jti,expires_at,state,created_at,resumable) VALUES($1,$2,$3,$1,$4,'preparing',$5,false)`, id, backup, u.ID, w.p.Clock.Now().Add(time.Minute), w.p.Clock.Now()); err != nil {
		w.p.T.Fatal(err)
	}
	return path + "/downloads/" + id
}

func (w *world) backupRequests() map[string]func(string, paneltest.User) paneltest.Request {
	w.p.App.Backups.Gateway = backupMatrixGateway{}
	w.p.App.Backups.ThrottleSettings = nil // the fields below, not the settings store (TASK-0092)
	w.p.App.Backups.ThrottleLimit = 10000
	target := w.backupTarget()
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE backups.targets SET is_default=true WHERE id=$1`, target); err != nil {
		w.p.T.Fatal(err)
	}
	bulk := w
	if w.victimID != "" {
		bulk = &world{p: w.p, serverID: w.victimID, nodeID: w.nodeID, owner: w.owner}
	}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"listBackups": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "GET", Path: "/api/client/servers/" + w.serverID + "/backups", Cookie: c}
		},
		"createBackup": func(c string, _ paneltest.User) paneltest.Request {
			if _, err := w.p.Pool.Exec(context.Background(), `UPDATE servers.servers SET backup_limit=1000,install_state='succeeded' WHERE id=$1`, w.serverID); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: "POST", Path: "/api/client/servers/" + w.serverID + "/backups", Cookie: c, Body: map[string]any{}}
		},
		"getBackup": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "GET", Path: w.operationBackupPath(), Cookie: c}
		},
		"updateBackup": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "PATCH", Path: w.operationBackupPath(), Cookie: c, Body: map[string]any{"name": "renamed", "locked": false}}
		},
		"deleteBackup": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "DELETE", Path: w.operationBackupPath(), Cookie: c}
		},
		"deleteAllServerBackups": func(c string, _ paneltest.User) paneltest.Request {
			// Use a server without the main fixture's backup attempts and leases.
			// The transfer matrix covers this server alongside the main one.
			if w.victimID != "" {
				w.reviveVictim()
			}
			bulk.operationBackup()
			return paneltest.Request{Method: "DELETE", Path: "/api/client/servers/" + bulk.serverID + "/backups", Cookie: c}
		},
		"restoreBackup": func(c string, _ paneltest.User) paneltest.Request {
			w.installDone()
			return paneltest.Request{Method: "POST", Path: w.operationBackupPath() + "/restore", Cookie: c, Body: map[string]any{"mode": "replace"}}
		},
		"createBackupDownload": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "POST", Path: w.operationBackupPath() + "/download", Cookie: c}
		},
		"getBackupDownload": func(c string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "GET", Path: w.backupDownloadPath(u), Cookie: c}
		},
		"cancelBackupDownload": func(c string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "DELETE", Path: w.backupDownloadPath(u), Cookie: c}
		},
		"getBackupDescription": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "GET", Path: "/api/application/backups/" + w.operationBackup() + "/description", Cookie: c}
		},
		"updateAdminBackup": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "PATCH", Path: "/api/application/backups/" + w.operationBackup(), Cookie: c, Body: map[string]any{"locked": false}}
		},
		"deleteAdminBackup": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "DELETE", Path: "/api/application/backups/" + w.operationBackup(), Cookie: c}
		},
		"restoreAdminBackup": func(c string, _ paneltest.User) paneltest.Request {
			w.installDone()
			return paneltest.Request{Method: "POST", Path: "/api/application/backups/" + w.operationBackup() + "/restore", Cookie: c, Body: map[string]any{"mode": "replace", "server_id": w.serverID}}
		},
		"forceFailBackup": func(c string, _ paneltest.User) paneltest.Request {
			backup := w.operationBackup()
			command := ids.New(ids.Command)
			attempt := ids.New(ids.BackupAttempt)
			if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO backups.operation_commands(id,repository_id,server_id,node_id,epoch,operation,operation_id,attempt_id,state,expires_at,created_at) SELECT $1,repository_id,server_id,$2,1,'backup',id,$3,'failed',$4,$4 FROM backups.backups WHERE id=$5`, command, w.nodeID, attempt, w.p.Clock.Now(), backup); err != nil {
				w.p.T.Fatal(err)
			}
			if _, err := w.p.Pool.Exec(context.Background(), `UPDATE backups.backups SET state='uncertain',attempt_id=$2 WHERE id=$1`, backup, attempt); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: "POST", Path: "/api/application/backups/" + backup + "/force-fail", Cookie: c}
		},
		"updateServerFeatureLimits": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "PATCH", Path: "/api/application/servers/" + w.serverID + "/feature-limits", Cookie: c, Body: map[string]any{"backup_limit": 1000}}
		},
		"listBackupTargets": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/backup-targets", Cookie: c}
		},
		"createBackupTarget": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/backup-targets", Cookie: c, Body: map[string]any{"name": "matrix", "kind": "node_local"}}
		},
		"getBackupTarget": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/backup-targets/" + w.backupTarget(), Cookie: c}
		},
		"updateBackupTarget": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/application/backup-targets/" + w.backupTarget(), Cookie: c, Body: map[string]any{"name": "updated"}}
		},
		"deleteBackupTarget": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/application/backup-targets/" + w.backupTarget(), Cookie: c}
		},
		"testBackupTarget": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/backup-targets/" + w.backupTarget() + "/test", Cookie: c}
		},
		"setNodeBackupTarget": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPut, Path: "/api/application/nodes/" + w.nodeID + "/backup-target", Cookie: c, Body: map[string]any{"target_id": nil}}
		},
		"rotateBackupRepositoryCredential": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/backup-repositories/" + w.backupRepository() + "/rotate-credential", Cookie: c}
		},
		"listAdminBackups": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/backups", Cookie: c}
		},
		"listSuspiciousBackups": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/backups/suspicious", Cookie: c}
		},
		"reviewSuspiciousBackup": func(c string, _ paneltest.User) paneltest.Request {
			var id int64
			if err := w.p.Pool.QueryRow(context.Background(), `INSERT INTO backups.suspicious_paths(repository_id,path,bytes,first_seen_at) VALUES($1,'unknown',1,$2) RETURNING id`, w.backupRepository(), w.p.Clock.Now()).Scan(&id); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodPost, Path: fmt.Sprintf("/api/application/backups/suspicious/%d/review", id), Cookie: c, Body: map[string]any{"action": "reviewed"}}
		},
		"getRecoveryStatus": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/recovery", Cookie: c}
		},
		"listNodeServerTombstones": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.nodeID + "/server-tombstones", Cookie: c}
		},
	}
}

func (w *world) operationBackup() string {
	id := ids.New(ids.Backup)
	var repo string
	_ = w.p.Pool.QueryRow(context.Background(), `SELECT id FROM backups.repositories WHERE server_id=$1 AND path='operation-matrix'`, w.serverID).Scan(&repo)
	if repo == "" {
		repo = w.backupRepository()
		if _, err := w.p.Pool.Exec(context.Background(), `UPDATE backups.repositories SET path='operation-matrix' WHERE id=$1`, repo); err != nil {
			w.p.T.Fatal(err)
		}
	}
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE backups.repositories SET server_id=$2 WHERE id=$1`, repo, w.serverID); err != nil {
		w.p.T.Fatal(err)
	}
	w.n++
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,description,created_at) VALUES($1,$2,$3,'matrix','succeeded',$4,$5,$6)`, id, repo, w.serverID, fmt.Sprintf("%064x", w.n), []byte(`{"format":"halvo.server-description/v1"}`), w.p.Clock.Now()); err != nil {
		w.p.T.Fatal(err)
	}
	return id
}
func (w *world) operationBackupPath() string {
	return "/api/client/servers/" + w.serverID + "/backups/" + w.operationBackup()
}

func TestDeleteAllServerBackupsPreflightsWholeBatch(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root, owner := p.CreateUser("root", true), p.CreateUser("owner", false)
	node := p.EnrollNode("bulk-backup")
	node.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), node.NodeID, owner.ID)
	w := &world{p: p, serverID: server, nodeID: node.NodeID, owner: owner}
	first, second, failed := w.operationBackup(), w.operationBackup(), w.operationBackup()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := p.Pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE backups.backups SET state='failed',snapshot_id=NULL WHERE id=$1`, failed)
	req := paneltest.Request{Method: "DELETE", Path: "/api/client/servers/" + server + "/backups", Cookie: p.Login(owner)}
	assertBatch := func(jobs, events, removed int) {
		t.Helper()
		var gotJobs, gotEvents, gotRemoved int
		err := p.Pool.QueryRow(t.Context(), `SELECT
			(SELECT count(*) FROM river_job WHERE kind='backups.infrastructure' AND args->>'operation'='forget_backup' AND args->>'command_id' IN ($1,$2)),
			(SELECT count(*) FROM activity.events WHERE server_id=$3 AND event='server:backup.delete'),
			(SELECT count(*) FROM backups.backups WHERE server_id=$3 AND deleted_at IS NOT NULL)`, first, second, server).
			Scan(&gotJobs, &gotEvents, &gotRemoved)
		if err != nil || gotJobs != jobs || gotEvents != events || gotRemoved != removed {
			t.Fatalf("batch wrote %d jobs, %d events, %d tombstones, want %d/%d/%d: %v", gotJobs, gotEvents, gotRemoved, jobs, events, removed, err)
		}
	}
	assertRefusal := func(code apierrors.Code) {
		t.Helper()
		if res := p.Do(req); res.Status != http.StatusConflict || res.Code() != string(code) {
			t.Fatalf("batch refusal: %d %s, want %s", res.Status, res.Body, code)
		}
		assertBatch(0, 0, 0)
	}
	exec(`UPDATE backups.backups SET locked=true WHERE id=$1`, second)
	assertRefusal(apierrors.BackupLocked)
	exec(`UPDATE backups.backups SET locked=false,state='running' WHERE id=$1`, second)
	assertRefusal(apierrors.BackupBusy)
	exec(`UPDATE backups.backups SET state='succeeded' WHERE id=$1`, second)
	lease := ids.New(ids.Command)
	exec(`INSERT INTO backups.repository_leases(id,repository_id,kind,node_id,epoch,attempt_id,max_duration_seconds,command_expires_at,state,created_at)
		SELECT $1,repository_id,'check',$2,0,$1,60,$3,'started',$3 FROM backups.backups WHERE id=$4`, lease, node.NodeID, p.Clock.Now(), first)
	assertRefusal(apierrors.BackupRepositoryBusy)
	exec(`UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1`, lease, p.Clock.Now())
	for range 2 {
		if res := p.Do(req); res.Status != http.StatusAccepted {
			t.Fatalf("delete-all: %d %s", res.Status, res.Body)
		}
		assertBatch(2, 3, 1)
	}
}
func (w *world) resetBackupConflicts() {
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE backups.operation_commands SET state='failed' WHERE node_id=$1 AND operation='download' AND state='pending'`, w.nodeID); err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE servers.servers SET restore_state=NULL,restore_id=NULL WHERE id=$1 AND restore_state IS NOT NULL`, w.serverID); err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(context.Background(), `DELETE FROM backups.restores WHERE server_id=$1`, w.serverID); err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE backups.backups SET deleted_at=$2 WHERE server_id=$1 AND deleted_at IS NULL`, w.serverID, w.p.Clock.Now()); err != nil {
		w.p.T.Fatal(err)
	}
}
