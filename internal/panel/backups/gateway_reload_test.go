package backups_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func TestGatewaySyncRequiresAppliedProxyRevision(t *testing.T) {
	dir, state := t.TempDir(), t.TempDir()
	target := backups.Target{Revision: 2, View: openapi.BackupTarget{Id: ids.New(ids.BackupTarget), Kind: openapi.GatewayDisk}}
	probes, reloads := 0, 0
	apply := false
	g := &backups.GatewayFiles{Directory: dir, StateDirectory: state,
		ProbeCredential: func(context.Context, backups.Target, string, secret.Secret) (bool, error) { probes++; return true, nil },
		Reload: func(context.Context, string, bool) error {
			reloads++
			if apply {
				root, err := os.OpenRoot(filepath.Join(dir, target.View.Id))
				if err != nil {
					return err
				}
				defer func() { _ = root.Close() }()
				data, err := root.ReadFile("budgets.json")
				if err != nil {
					return err
				}
				var b gatewayproxy.Budgets
				if err := json.Unmarshal(data, &b); err != nil {
					return err
				}
				data, err = json.Marshal(map[string]any{"revision": 1, "applied_revision": b.Revision, "configuration_id": b.ConfigurationID})
				if err != nil {
					return err
				}
				return writePanelFile(filepath.Join(state, target.View.Id+".json"), data)
			}
			return nil
		},
	}
	credential := backups.Credential{RepositoryID: ids.New(ids.BackupRepository), Password: secret.New("fixture"), Bound: 100}
	writeState := func(revision int64) {
		t.Helper()
		data, err := json.Marshal(map[string]int64{"revision": 1, "applied_revision": revision})
		if err != nil || writePanelFile(filepath.Join(state, target.View.Id+".json"), data) != nil {
			t.Fatal("proxy state")
		}
	}
	writeState(1)
	if err := g.Sync(t.Context(), target, []backups.Credential{credential}); err == nil || probes != 0 {
		t.Fatal("Sync reported success/probed before proxy applied budgets")
	}
	root, err := os.OpenRoot(filepath.Join(dir, target.View.Id))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	before, err := root.ReadFile("htpasswd")
	if err != nil {
		t.Fatal(err)
	}
	writeState(2)
	// A stale same-revision state must not confirm a new configuration either.
	if err := g.Sync(t.Context(), target, []backups.Credential{credential}); err == nil || probes != 0 {
		t.Fatal("Sync accepted an unapplied same-revision snapshot")
	}
	apply = true
	if err := g.Sync(t.Context(), target, []backups.Credential{credential}); err != nil || probes != 1 || reloads != 3 {
		t.Fatalf("durable retry did not observe applied revision: %v", err)
	}
	after, err := root.ReadFile("htpasswd")
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("budget sync rehashed unchanged credentials, invalidating the proxy cache")
	}
}

// D71: rclone reads its htpasswd and remote configuration only at start, so a
// gateway_s3 upstream is restarted after those inputs change, never for a
// budget-only sync. Each restart drops in-flight node requests (the proxy
// answers 502), and budget syncs run after every measurement (TASK-0243).
func TestGatewayS3SyncRestartsUpstreamOnlyWhenItsInputsChange(t *testing.T) {
	dir, state := t.TempDir(), t.TempDir()
	key := secret.New("s3-secret-one")
	target := backups.Target{Revision: 1, View: openapi.BackupTarget{Id: ids.New(ids.BackupTarget), Kind: openapi.GatewayS3,
		S3: &openapi.BackupTargetS3{Endpoint: "https://s3.example.test", Region: "test", Bucket: "bucket", AccessKeyId: "public-id"}}}
	var restarts []bool
	fail := false
	g := &backups.GatewayFiles{Directory: dir, StateDirectory: state,
		TargetSecret: func(backups.Target) (secret.Secret, error) { return key, nil },
		ProbeCredential: func(_ context.Context, _ backups.Target, _ string, password secret.Secret) (bool, error) {
			return password.Reveal() != "old-password", nil
		},
		Reload: func(_ context.Context, id string, restart bool) error {
			restarts = append(restarts, restart)
			if fail {
				return os.ErrDeadlineExceeded
			}
			root, err := os.OpenRoot(filepath.Join(dir, id))
			if err != nil {
				return err
			}
			defer func() { _ = root.Close() }()
			data, err := root.ReadFile("budgets.json")
			if err != nil {
				return err
			}
			var b gatewayproxy.Budgets
			if err := json.Unmarshal(data, &b); err != nil {
				return err
			}
			data, err = json.Marshal(map[string]any{"revision": 1, "applied_revision": b.Revision, "configuration_id": b.ConfigurationID})
			if err != nil {
				return err
			}
			return writePanelFile(filepath.Join(state, id+".json"), data)
		},
	}
	repository := ids.New(ids.BackupRepository)
	credential := backups.Credential{RepositoryID: repository, Password: secret.New("old-password"), Bound: 100}
	sync := func(want bool, credentials ...backups.Credential) {
		t.Helper()
		restarts = nil
		if err := g.Sync(t.Context(), target, credentials); err != nil {
			t.Fatalf("sync: %v", err)
		}
		if len(restarts) != 1 || restarts[0] != want {
			t.Fatalf("upstream restarts %v, want one with restart=%t", restarts, want)
		}
	}
	// The first sync of this process cannot know what the running upstream read.
	sync(true, backups.Credential{RepositoryID: repository, Password: secret.New("first-password"), Bound: 100})
	// A budget-only sync (new revision, usage and bound) keeps rclone running.
	target.Revision = 2
	sync(false, backups.Credential{RepositoryID: repository, Password: secret.New("first-password"), Bound: 200, Used: 50})
	// A rotated credential changes the htpasswd file: restart, then probe.
	credential.Password, credential.Previous = secret.New("new-password"), secret.New("old-password")
	sync(true, credential)
	credential.Previous = secret.Secret{}
	sync(false, credential)
	// A new repository credential is a new htpasswd entry.
	other := backups.Credential{RepositoryID: ids.New(ids.BackupRepository), Password: secret.New("other-password"), Bound: 100}
	sync(true, credential, other)
	// A new S3 secret changes the rclone remote configuration.
	key = secret.New("s3-secret-two")
	sync(true, credential, other)
	sync(false, credential, other)
	// A restart that failed is retried by the next sync even though the
	// files on disk already carry the new inputs.
	key = secret.New("s3-secret-three")
	fail = true
	restarts = nil
	if err := g.Sync(t.Context(), target, []backups.Credential{credential, other}); err == nil || len(restarts) != 1 || !restarts[0] {
		t.Fatalf("failed restart: %v %v", err, restarts)
	}
	fail = false
	sync(true, credential, other)
	sync(false, credential, other)
	// A failed probe after a restart keeps the next sync restarting as well.
	probe := g.ProbeCredential
	g.ProbeCredential = func(context.Context, backups.Target, string, secret.Secret) (bool, error) { return false, nil }
	other.Password = secret.New("rotated-other")
	restarts = nil
	if err := g.Sync(t.Context(), target, []backups.Credential{credential, other}); err == nil || len(restarts) != 1 || !restarts[0] {
		t.Fatalf("failed probe: %v %v", err, restarts)
	}
	g.ProbeCredential = probe
	sync(true, credential, other)
}
