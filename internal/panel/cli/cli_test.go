package cli_test

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
)

type run struct {
	code           int
	stdout, stderr string
}

func halvo(t *testing.T, env map[string]string, stdin string, args ...string) run {
	t.Helper()
	var out, errOut bytes.Buffer
	code := cli.Main(context.Background(), args, cli.IO{
		Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut,
		Env: func(k string) string { return env[k] },
	})
	return run{code: code, stdout: out.String(), stderr: errOut.String()}
}

func signingKeys(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM platform.signing_keys").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// AC-07: migrate applies goose and River migrations and bootstraps the
// master key (0600, 32 bytes) and exactly one current signing key; it is
// idempotent; two concurrent bootstraps create one signing key and one
// master key.
// AC: SPEC-0001 AC-07
func TestMigrateBootstrapsKeys(t *testing.T) {
	url := paneltest.EmptyDatabaseURL(t)
	keyPath := filepath.Join(t.TempDir(), "panel", "master.key")
	env := map[string]string{config.EnvDatabaseURL: url.Reveal(), config.EnvMasterKeyFile: keyPath}

	var wg sync.WaitGroup
	results := make([]run, 4)
	for i := range results {
		wg.Go(func() { results[i] = halvo(t, env, "", "migrate", "--dev") })
	}
	wg.Wait()
	for i, r := range results {
		if r.code != 0 {
			t.Fatalf("migrate %d: exit %d: %s", i, r.code, r.stderr)
		}
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 || info.Size() != keys.MasterKeySize {
		t.Fatalf("master key mode %v size %d", info.Mode().Perm(), info.Size())
	}
	entries, _ := os.ReadDir(filepath.Dir(keyPath))
	if len(entries) != 1 {
		t.Fatalf("leftover files next to the master key: %v", entries)
	}
	pool := paneltest.PoolFor(t, url)
	if n := signingKeys(t, pool); n != 1 {
		t.Fatalf("signing keys = %d, want 1", n)
	}
	for _, table := range []string{"auth.users", "infra.nodes", "servers.servers", "nodelink.event_cursors", "river_job"} {
		if _, err := pool.Exec(context.Background(), "SELECT 1 FROM "+table+" LIMIT 1"); err != nil {
			t.Errorf("table %s missing: %v", table, err)
		}
	}
	if _, err := keys.LoadSigning(context.Background(), pool, keyPath); err != nil {
		t.Fatalf("load signing key: %v", err)
	}
	keyDir := os.DirFS(filepath.Dir(keyPath))
	before, _ := fs.ReadFile(keyDir, filepath.Base(keyPath))
	if r := halvo(t, env, "", "migrate"); r.code != 0 {
		t.Fatalf("second migrate: %s", r.stderr)
	}
	after, _ := fs.ReadFile(keyDir, filepath.Base(keyPath))
	if !bytes.Equal(before, after) || signingKeys(t, pool) != 1 {
		t.Fatal("a second migrate changed the keys")
	}
}

// AC-07, negative case 7: with encrypted data present and the master key
// missing, migrate and serve fail closed and never create a key.
// AC: SPEC-0001 AC-07
func TestMissingMasterKeyFailsClosed(t *testing.T) {
	url := paneltest.EmptyDatabaseURL(t)
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key")
	env := map[string]string{config.EnvDatabaseURL: url.Reveal(), config.EnvMasterKeyFile: keyPath,
		config.EnvPublicURL: "http://127.0.0.1:1"}
	if r := halvo(t, env, "", "migrate"); r.code != 0 {
		t.Fatalf("migrate: %s", r.stderr)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	r := halvo(t, env, "", "migrate")
	if r.code == 0 || !strings.Contains(r.stderr, "master key") {
		t.Fatalf("migrate without master key: exit %d: %s", r.code, r.stderr)
	}
	r = halvo(t, env, "", "serve", "--dev", "--listen", "127.0.0.1:0")
	if r.code == 0 || !strings.Contains(r.stderr, "master key") {
		t.Fatalf("serve without master key: exit %d: %s", r.code, r.stderr)
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("a new master key was generated: %v", err)
	}
	pool := paneltest.PoolFor(t, url)
	if n := signingKeys(t, pool); n != 1 {
		t.Fatalf("signing keys = %d", n)
	}
	// A wrong master key is rejected as well.
	if err := os.WriteFile(keyPath, bytes.Repeat([]byte{7}, keys.MasterKeySize), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := halvo(t, env, "", "migrate"); r.code == 0 || !strings.Contains(r.stderr, "does not match") {
		t.Fatalf("wrong master key: exit %d: %s", r.code, r.stderr)
	}
	// An unreadable (too open) key file is refused.
	if err := os.Chmod(keyPath, 0o644); err != nil { //nolint:gosec // deliberately too open: the test checks that it is refused
		t.Fatal(err)
	}
	if r := halvo(t, env, "", "migrate"); r.code == 0 {
		t.Fatal("a group-readable master key was accepted")
	}
}

// AC-08: user create reads the password from stdin, enforces 15–256 code
// points, stores an Argon2id PHC hash and never logs the password.
// AC: SPEC-0001 AC-08
func TestUserCreate(t *testing.T) {
	url := paneltest.DatabaseURL(t)
	env := map[string]string{config.EnvDatabaseURL: url.Reveal()}
	pool := paneltest.PoolFor(t, url)
	const password = "a perfectly fine passphrase"

	r := halvo(t, env, password+"\n", "user", "create", "--username", "Admin", "--email", "Admin@Example.test", "--root-admin", "--dev")
	if r.code != 0 {
		t.Fatalf("root admin: %s", r.stderr)
	}
	r2 := halvo(t, env, password, "user", "create", "--username", "normal", "--email", "normal@example.test")
	if r2.code != 0 {
		t.Fatalf("normal user: %s", r2.stderr)
	}
	for _, out := range []string{r.stdout, r.stderr, r2.stdout, r2.stderr} {
		if strings.Contains(out, password) {
			t.Fatalf("password in output: %s", out)
		}
	}
	rows, err := pool.Query(context.Background(), "SELECT username, email, root_admin, password_hash FROM auth.users ORDER BY username")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var u, e, h string
		var root bool
		if err := rows.Scan(&u, &e, &root, &h); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") || strings.Contains(h, password) {
			t.Fatalf("hash %q", h)
		}
		got = append(got, u+"/"+e+"/"+map[bool]string{true: "root", false: "user"}[root])
	}
	if strings.Join(got, " ") != "admin/admin@example.test/root normal/normal@example.test/user" {
		t.Fatalf("users %v", got)
	}

	for name, pw := range map[string]string{
		"too short":  strings.Repeat("x", 14),
		"too long":   strings.Repeat("x", 257),
		"empty":      "",
		"many bytes": strings.Repeat("€", 342), // 256 runes would be fine, 1026 bytes are not
	} {
		r := halvo(t, env, pw+"\n", "user", "create", "--username", "u"+strings.ReplaceAll(name, " ", ""), "--email", "x@example.test")
		if r.code == 0 {
			t.Errorf("%s password accepted", name)
		}
	}
	// 15 and 256 code points are the bounds.
	for i, n := range []int{15, 256} {
		r := halvo(t, env, strings.Repeat("ä", n), "user", "create", "--username", "bound"+string(rune('a'+i)), "--email", "b"+string(rune('a'+i))+"@example.test")
		if r.code != 0 {
			t.Errorf("%d code points rejected: %s", n, r.stderr)
		}
	}
	// The password is never a flag.
	if r := halvo(t, env, "", "user", "create", "--username", "x1", "--email", "x1@example.test", "--password", password); r.code == 0 {
		t.Fatal("--password accepted")
	}
}

// CLI argv and dev mode (SPEC-0001 § CLI, D9).
func TestServeFlags(t *testing.T) {
	base := map[string]string{config.EnvDatabaseURL: "postgres://unused", config.EnvPublicURL: "https://panel.example"}
	env := func(k string) string { return base[k] }
	cases := []struct {
		name string
		args []string
		pub  string
		ok   bool
	}{
		{"plain HTTP without dev", []string{"--listen", "127.0.0.1:8080"}, "", false},
		{"dev on a public address", []string{"--dev", "--listen", "0.0.0.0:8080"}, "", false},
		{"dev on loopback", []string{"--dev", "--listen", "127.0.0.1:8080"}, "http://127.0.0.1:8080", true},
		{"dev on localhost", []string{"--dev", "--listen", "localhost:8080"}, "http://localhost:8080", true},
		{"http public URL without dev", []string{"--tls-cert", "c", "--tls-key", "k"}, "http://127.0.0.1:8080", false},
		{"http public URL on a remote host", []string{"--dev", "--listen", "127.0.0.1:8080"}, "http://panel.example", false},
		{"cert without key", []string{"--tls-cert", "c"}, "", false},
		{"TLS", []string{"--tls-cert", "c", "--tls-key", "k", "--listen", ":443"}, "", true},
		{"public URL with a path", []string{"--tls-cert", "c", "--tls-key", "k"}, "https://panel.example/x", false},
		{"extra argument", []string{"--dev", "--listen", "127.0.0.1:1", "extra"}, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := env
			if c.pub != "" {
				e = func(k string) string {
					if k == config.EnvPublicURL {
						return c.pub
					}
					return base[k]
				}
			}
			_, err := config.ParseServe(c.args, e, nil)
			if (err == nil) != c.ok {
				t.Fatalf("ParseServe(%v) err = %v, want ok=%v", c.args, err, c.ok)
			}
		})
	}
	// Flags override the environment.
	s, err := config.ParseServe([]string{"--master-key-file", "/flag"}, func(k string) string {
		return map[string]string{config.EnvDatabaseURL: "x", config.EnvPublicURL: "https://p.example", config.EnvMasterKeyFile: "/env",
			config.EnvTLSCertFile: "c", config.EnvTLSKeyFile: "k"}[k]
	}, nil)
	if err != nil || s.MasterKeyFile != "/flag" || s.Listen != config.DefaultListen {
		t.Fatalf("override: %+v %v", s, err)
	}
	m, err := config.ParseMigrate(nil, func(k string) string { return map[string]string{config.EnvDatabaseURL: "x"}[k] }, nil)
	if err != nil || m.MasterKeyFile != config.DefaultMasterKeyFile {
		t.Fatalf("migrate defaults: %+v %v", m, err)
	}
	if _, err := config.ParseMigrate(nil, func(string) string { return "" }, nil); err == nil {
		t.Fatal("migrate without HALVO_DATABASE_URL")
	}
	if r := halvo(t, nil, "", "bogus"); r.code != 2 {
		t.Fatalf("unknown command exit %d", r.code)
	}
	if r := halvo(t, nil, "", "--version"); r.code != 0 || !strings.HasPrefix(r.stdout, "halvo ") {
		t.Fatalf("--version: %+v", r)
	}
}

// The database URL is a secret: an invalid one never appears in errors.
func TestDatabaseURLNotLogged(t *testing.T) {
	const pw = "s3cret-db-password" //nolint:gosec // a fake credential that must not appear in the output
	r := halvo(t, map[string]string{config.EnvDatabaseURL: "postgres://u:" + pw + "@127.0.0.1:1/x?connect_timeout=1"}, "", "migrate")
	if r.code == 0 || strings.Contains(r.stderr, pw) {
		t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
	}
	_ = secret.Redacted
}

// SPEC-0005 AC-25 (§ CLI, D17, S-12, S-13): `halvo user set-password`
// reads the password from stdin only, refuses it as an argument, sets the
// hash, clears setup_pending, bumps auth_version and records the user
// revocation in the same transaction; the password is never printed.
// AC: SPEC-0005 AC-25
func TestSetPassword(t *testing.T) {
	url := paneltest.DatabaseURL(t)
	env := map[string]string{config.EnvDatabaseURL: url.Reveal()}
	pool := paneltest.PoolFor(t, url)
	ctx := context.Background()
	const first, next = "a perfectly fine passphrase", "another perfectly fine passphrase"
	if r := halvo(t, env, first+"\n", "user", "create", "--username", "pending", "--email", "pending@example.test"); r.code != 0 {
		t.Fatalf("user create: %s", r.stderr)
	}
	// The account of an invitation (D17): no password, setup pending.
	if _, err := pool.Exec(ctx, "UPDATE auth.users SET password_hash = NULL, setup_pending = true WHERE email = 'pending@example.test'"); err != nil {
		t.Fatal(err)
	}
	state := func() (hash *string, pending bool, version, revocations int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT u.password_hash, u.setup_pending, u.auth_version,
			(SELECT count(*) FROM authz.revocation_log l WHERE l.user_id = u.id)
			FROM auth.users u WHERE u.email = 'pending@example.test'`).Scan(&hash, &pending, &version, &revocations); err != nil {
			t.Fatal(err)
		}
		return hash, pending, version, revocations
	}
	_, _, v0, rev0 := state()

	// The password is never an argument (S-12).
	for _, args := range [][]string{
		{"user", "set-password", "pending@example.test", next},
		{"user", "set-password", "--password", next, "pending@example.test"},
		{"user", "set-password"},
	} {
		if r := halvo(t, env, next+"\n", args...); r.code == 0 {
			t.Fatalf("%v accepted", args)
		}
	}
	if h, pending, v, rev := state(); h != nil || !pending || v != v0 || rev != rev0 {
		t.Fatalf("a refused call changed the account: %v %v %d %d", h, pending, v, rev)
	}
	if r := halvo(t, env, next+"\n", "user", "set-password", "nobody@example.test"); r.code == 0 {
		t.Fatal("unknown email accepted")
	}
	if r := halvo(t, env, "short\n", "user", "set-password", "pending@example.test"); r.code == 0 {
		t.Fatal("short password accepted")
	}

	r := halvo(t, env, next+"\n", "user", "set-password", "Pending@Example.test")
	if r.code != 0 {
		t.Fatalf("set-password: %s", r.stderr)
	}
	for _, out := range []string{r.stdout, r.stderr} {
		if strings.Contains(out, next) {
			t.Fatalf("password in output: %s", out)
		}
	}
	h, pending, v, rev := state()
	if h == nil || !strings.HasPrefix(*h, "$argon2id$") || strings.Contains(*h, next) || pending || v != v0+1 || rev != rev0+1 {
		t.Fatalf("after set-password: hash %v pending %v version %d (was %d) revocations %d (was %d)", h != nil, pending, v, v0, rev, rev0)
	}
}

// fakeTTY is a stdin that reports itself as a character device (an
// interactive terminal). Its descriptor is invalid, so turning echo off
// fails and changes nothing (noEcho is best effort).
type fakeTTY struct{ *strings.Reader }

func (fakeTTY) Fd() uintptr                { return ^uintptr(0) }
func (fakeTTY) Stat() (fs.FileInfo, error) { return ttyInfo{}, nil }

type ttyInfo struct{}

func (ttyInfo) Name() string       { return "tty" }
func (ttyInfo) Size() int64        { return 0 }
func (ttyInfo) Mode() fs.FileMode  { return fs.ModeDevice | fs.ModeCharDevice | 0o620 }
func (ttyInfo) ModTime() time.Time { return time.Time{} }
func (ttyInfo) IsDir() bool        { return false }
func (ttyInfo) Sys() any           { return nil }

// SPEC-0005 § CLI: on a terminal set-password prompts twice on stderr and
// both entries must match; a mismatch changes nothing. (Echo suppression
// itself needs a real pseudo-terminal and is not asserted here.)
func TestSetPasswordTerminal(t *testing.T) {
	url := paneltest.DatabaseURL(t)
	env := map[string]string{config.EnvDatabaseURL: url.Reveal()}
	pool := paneltest.PoolFor(t, url)
	const pw, other = "a perfectly fine passphrase", "a different fine passphrase"
	if r := halvo(t, env, pw+"\n", "user", "create", "--username", "tty", "--email", "tty@example.test"); r.code != 0 {
		t.Fatalf("user create: %s", r.stderr)
	}
	version := func() int64 {
		var v int64
		if err := pool.QueryRow(context.Background(), "SELECT auth_version FROM auth.users WHERE email = 'tty@example.test'").Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	setPW := func(stdin string) run {
		var out, errOut bytes.Buffer
		code := cli.Main(context.Background(), []string{"user", "set-password", "tty@example.test"}, cli.IO{
			Stdin: fakeTTY{strings.NewReader(stdin)}, Stdout: &out, Stderr: &errOut, Env: func(k string) string { return env[k] },
		})
		return run{code: code, stdout: out.String(), stderr: errOut.String()}
	}
	v0 := version()
	r := setPW(pw + "\n" + other + "\n")
	if r.code == 0 || version() != v0 {
		t.Fatalf("a mismatch was accepted: %d", r.code)
	}
	if !strings.Contains(r.stderr, "New password: ") || !strings.Contains(r.stderr, "Repeat the password: ") || !strings.Contains(r.stderr, "do not match") {
		t.Fatalf("prompts: %s", r.stderr)
	}
	if r := setPW(pw + "\n"); r.code == 0 || version() != v0 {
		t.Fatal("a single entry on a terminal was accepted")
	}
	r = setPW(other + "\n" + other + "\n")
	if r.code != 0 || version() != v0+1 {
		t.Fatalf("matching entries: %d %s", r.code, r.stderr)
	}
	for _, out := range []string{r.stdout, r.stderr} {
		if strings.Contains(out, other) {
			t.Fatalf("password in output: %s", out)
		}
	}
}
