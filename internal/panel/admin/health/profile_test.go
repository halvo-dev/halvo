package health_test

import (
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/panel/admin/health"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0006 D120 (TASK-0415): a failing panel profile location turns the
// backup_gateway check into a warning, below an unreachable gateway.
// AC: SPEC-0006 AC-66
// Task: TASK-0415 AC-05
func TestBackupGatewayReportsFailingProfiles(t *testing.T) {
	w := newWorld(t)
	out := w.want(health.CheckBackupGateway, health.OK, "health.backup_gateway.ok")
	if !slices.Contains(out.Details, health.Detail{Name: "profile_failing", Value: "0"}) {
		t.Fatalf("details %v", out.Details)
	}
	target := ids.New(ids.BackupTarget)
	w.exec(`INSERT INTO backups.targets (id, name, kind, root, gateway_url, created_at) VALUES ($1, 'gw', 'gateway_disk', '/srv/b', 'https://gw.example:8443', now())`, target)
	w.exec(`INSERT INTO backups.profile_locations (location, target_id, failures, error_code, next_attempt_at, created_at) VALUES ($1, $1, 2, 'target_unavailable', now(), now())`, target)
	out = w.want(health.CheckBackupGateway, health.Warning, "health.backup_gateway.profile_failing")
	if !slices.Contains(out.Details, health.Detail{Name: "profile_failing", Value: "1"}) {
		t.Fatalf("details %v", out.Details)
	}
	for _, d := range out.Details {
		if d.Name != "targets" && d.Name != "unreachable" && d.Name != "profile_failing" && d.Name != "profile_daemon_outdated" {
			t.Fatalf("unexpected detail %v", d)
		}
	}
	w.exec(`UPDATE backups.profile_locations SET failures = 0, error_code = NULL, next_attempt_at = NULL`)
	w.want(health.CheckBackupGateway, health.OK, "health.backup_gateway.ok")
}

// SPEC-0006 D123 (TASK-0415): nodes whose daemon is too old for the profile
// commands are a separate warning, below profile_failing.
// AC: SPEC-0006 AC-69
// Task: TASK-0415 AC-05
func TestBackupGatewayReportsOutdatedProfileDaemons(t *testing.T) {
	w := newWorld(t)
	out := w.want(health.CheckBackupGateway, health.OK, "health.backup_gateway.ok")
	if !slices.Contains(out.Details, health.Detail{Name: "profile_daemon_outdated", Value: "0"}) {
		t.Fatalf("details %v", out.Details)
	}
	target := ids.New(ids.BackupTarget)
	node := ids.New(ids.Node)
	w.exec(`INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at) VALUES ($1, 'old', 'https://old.example:8443', 0, 0, now())`, node)
	w.exec(`INSERT INTO backups.targets (id, name, kind, created_at) VALUES ($1, 'local', 'node_local', now())`, target)
	w.exec(`INSERT INTO backups.profile_locations (location, target_id, node_id, daemon_outdated, created_at) VALUES ($1 || '/' || $2, $1, $2, true, now())`, target, node)
	out = w.want(health.CheckBackupGateway, health.Warning, "health.backup_gateway.profile_daemon_outdated")
	if !slices.Contains(out.Details, health.Detail{Name: "profile_daemon_outdated", Value: "1"}) || !slices.Contains(out.Details, health.Detail{Name: "profile_failing", Value: "0"}) {
		t.Fatalf("details %v", out.Details)
	}
	// A failing location takes precedence.
	w.exec(`UPDATE backups.profile_locations SET failures = 1, error_code = 'node_refused', next_attempt_at = now()`)
	w.want(health.CheckBackupGateway, health.Warning, "health.backup_gateway.profile_failing")
}
