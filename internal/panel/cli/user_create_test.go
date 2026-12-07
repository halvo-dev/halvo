package cli_test

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/keys"
)

func masterKeyFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "master.key")
	key := make([]byte, keys.MasterKeySize)
	_, _ = rand.Read(key)
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TASK-0072 AC-2 (readiness audit, SPEC-0008 D17): `halvo user create
// --no-password` creates a setup-pending account through
// auth.Service.CreateUserPasswordless, records admin:user.create with
// source cli and setup_pending true, and queues the account_setup mail in
// the same transaction. It reads no password.
func TestUserCreateNoPassword(t *testing.T) {
	url := paneltest.DatabaseURL(t)
	key := masterKeyFile(t)
	env := map[string]string{config.EnvDatabaseURL: url.Reveal(), config.EnvMasterKeyFile: key}
	pool := paneltest.PoolFor(t, url)
	ctx := context.Background()

	r := halvo(t, env, "this stdin is never read as a password\n", "user", "create", "--username", "Pending", "--email", "Pending@Example.test", "--no-password")
	if r.code != 0 {
		t.Fatalf("no-password: %s", r.stderr)
	}
	id := strings.TrimSpace(r.stdout)
	var pending bool
	var hash *string
	if err := pool.QueryRow(ctx, `SELECT setup_pending, password_hash FROM auth.users WHERE id=$1 AND username='pending'`, id).Scan(&pending, &hash); err != nil {
		t.Fatal(err)
	}
	if !pending || hash != nil {
		t.Fatalf("setup_pending=%v password_hash set=%v", pending, hash != nil)
	}
	activitytest.AssertOne(t, pool, genactivity.AdminUserCreate, activitytest.HasSubject("user", id), activitytest.Actor(genactivity.SystemActor, ""),
		activitytest.Props(map[string]any{"source": "cli", "setup_pending": true}))
	var mails, payloads int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(p.outbox_id) FROM mail.outbox o LEFT JOIN mail.auth_payloads p ON p.outbox_id=o.id WHERE o.template='account_setup' AND o.recipient_user_id=$1 AND o.state='pending'`, id).Scan(&mails, &payloads); err != nil {
		t.Fatal(err)
	}
	if mails != 1 || payloads != 1 {
		t.Fatalf("account_setup mails=%d payloads=%d, want one queued with its sealed link", mails, payloads)
	}
	if !strings.Contains(r.stderr, "No SMTP server is configured") {
		t.Fatalf("no hint about the missing SMTP configuration: %s", r.stderr)
	}

	// The password path records the same event with setup_pending false.
	r = halvo(t, env, "a perfectly fine passphrase\n", "user", "create", "--username", "withpw", "--email", "withpw@example.test")
	if r.code != 0 {
		t.Fatalf("password user: %s", r.stderr)
	}
	activitytest.AssertOne(t, pool, genactivity.AdminUserCreate, activitytest.HasSubject("user", strings.TrimSpace(r.stdout)),
		activitytest.Props(map[string]any{"source": "cli", "setup_pending": false}))

	// --no-password needs the master key (it seals the setup link) and
	// creates nothing without it.
	missing := map[string]string{config.EnvDatabaseURL: url.Reveal(), config.EnvMasterKeyFile: filepath.Join(t.TempDir(), "absent.key")}
	if r := halvo(t, missing, "", "user", "create", "--username", "nokey", "--email", "nokey@example.test", "--no-password"); r.code == 0 {
		t.Fatal("created without a master key")
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM auth.users WHERE username='nokey'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("users=%d %v", n, err)
	}
	// The master key file is only a --no-password flag.
	if r := halvo(t, env, "a perfectly fine passphrase\n", "user", "create", "--username", "x2", "--email", "x2@example.test", "--master-key-file", key); r.code == 0 {
		t.Fatal("--master-key-file accepted without --no-password")
	}
}
