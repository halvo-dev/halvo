package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/secret"
)

func TestBackupsPruneCLIReconcilesOnlyOverdueOldAttempts(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	node := p.EnrollNode("prune")
	node.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), node.NodeID, root.ID)
	target, repo := ids.New(ids.BackupTarget), ids.New(ids.BackupRepository)
	now := p.Clock.Now()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := p.Pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO backups.targets(id,name,kind,created_at) VALUES($1,'prune','node_local',$2)`, target, now)
	exec(`INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
		VALUES($1,$2,$2,'prune',$3,$4,$1,'fixture',$1,'fixture','ready',1024,$5)`, repo, server, target, node.NodeID, now)

	attempt := func(age, expiresIn time.Duration) string {
		backup, aid := ids.New(ids.Backup), ids.New(ids.BackupAttempt)
		exec(`INSERT INTO backups.backups(id,repository_id,server_id,name,state,attempt_id,created_at)
			VALUES($1,$2,$3,'prune','pending',$4,$5)`, backup, repo, server, aid, now.Add(-age))
		exec(`INSERT INTO backups.operation_commands(id,repository_id,server_id,node_id,epoch,operation,operation_id,attempt_id,expires_at,created_at)
			VALUES($1,$2,$3,$4,1,'backup',$5,$6,$7,$8)`, ids.New(ids.Command), repo, server, node.NodeID, backup, aid, now.Add(expiresIn), now.Add(-age))
		return backup
	}
	old := attempt(8*time.Hour, -time.Hour)
	recent := attempt(2*time.Hour, -time.Hour)
	unexpired := attempt(8*time.Hour, time.Hour)
	succeeded := ids.New(ids.Backup)
	exec(`INSERT INTO backups.backups(id,repository_id,server_id,name,state,created_at) VALUES($1,$2,$3,'prune','succeeded',$4)`, succeeded, repo, server, now.Add(-8*time.Hour))

	for range 2 {
		runMaintenanceCLI(t, p, "backups", "prune", "--older-than", "6h")
		for id, want := range map[string]string{old: "failed", recent: "pending", unexpired: "pending", succeeded: "succeeded"} {
			var state string
			err := p.Pool.QueryRow(t.Context(), `SELECT state FROM backups.backups WHERE id=$1 AND deleted_at IS NULL`, id).Scan(&state)
			if err != nil || state != want {
				t.Fatalf("backup %s: state %q, want %q: %v", id, state, want, err)
			}
		}
		var events int
		err := p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM activity.events WHERE server_id=$1 AND event='server:backup.fail'`, server).Scan(&events)
		if err != nil || events != 1 {
			t.Fatalf("prune recorded %d failures, want 1: %v", events, err)
		}
	}
}

func TestBackupsPruneCLIRequiresPositiveAge(t *testing.T) {
	for _, args := range [][]string{nil, {"--older-than=-1h"}, {"--older-than=0s"}, {"--older-than=tomorrow"}} {
		var logs bytes.Buffer
		code := Main(t.Context(), append([]string{"backups", "prune"}, args...), IO{Stdout: &bytes.Buffer{}, Stderr: &logs, Env: func(string) string { return "" }})
		if code == 0 || !strings.Contains(logs.String(), "older-than") {
			t.Fatalf("args %v: exit %d, logs %q", args, code, logs.String())
		}
	}
}

func TestRecoverNeedsNoDatabase(t *testing.T) {
	s, err := recovery.NewSecret(bytes.NewReader(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := s.KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	password := secret.New("offline-recovery-test-password")
	f, err := recovery.Wrap(pub, ids.New(ids.BackupRepository), password)
	if err != nil {
		t.Fatal(err)
	}
	f.OriginServerId = ids.New(ids.Server)
	f.CreatedAt = time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "recovery.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, logs bytes.Buffer
	code := Main(t.Context(), []string{"recover", "--repository", "/offline/repository", "--recovery-file", file, "--password-fd", "1"}, IO{Stdin: strings.NewReader(strings.Join(s.Words(), " ")), Stdout: &out, Stderr: &logs, Env: func(string) string { t.Error("offline recovery read environment/database config"); return "" }})
	if code != 0 || strings.TrimSpace(out.String()) != password.Reveal() {
		t.Fatalf("offline recovery failed (code %d)", code)
	}
	if strings.Contains(logs.String(), password.Reveal()) {
		t.Fatal("recovered password escaped descriptor")
	}
}

func TestRecoverySidecarReadIsBounded(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "oversized-*.json")
	if err != nil {
		t.Fatal(err)
	}
	file := f.Name()
	if err := f.Truncate(64 << 20); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := readBoundedFile(file, 4096); err == nil || data != nil {
		t.Fatal("oversized sidecar accepted")
	}
	var out, logs bytes.Buffer
	if code := Main(t.Context(), []string{"recover", "--repository", "/offline/repository", "--recovery-file", file, "--password-fd", "1"}, IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &logs}); code == 0 || out.Len() != 0 {
		t.Fatal("oversized file reached recovery")
	}
}

func TestRecoveryInitRefusesPipeWithoutAcceptRisk(t *testing.T) {
	var out, logs bytes.Buffer
	code := Main(t.Context(), []string{"recovery", "init"}, IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &logs})
	if code == 0 || out.Len() != 0 {
		t.Fatal("non-terminal init generated words without acceptance")
	}
}
