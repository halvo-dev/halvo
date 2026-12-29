package migrations_test

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/shared/secret"
)

// apiKeyFormatVersion is the migration under test.
const apiKeyFormatVersion = 142

// nativeTestKey is a well-formed native key with the random part (SPEC-0009
// D56), as an earlier release issued it.
func nativeTestKey(kind, random string) secret.Secret {
	body := "halvo_" + kind + "_" + random
	// 7 characters of 5 bits from the 32 bits of the checksum: 3 zero bits in
	// front.
	var sum [8]byte
	binary.BigEndian.PutUint64(sum[:], uint64(crc32.ChecksumIEEE([]byte(body)))<<29)
	return secret.New(body + "_" + base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding).EncodeToString(sum[:])[:7])
}

// Every key of an earlier release becomes a key in the format halvo and works
// as before, also after a rollback and the next update. The earlier release
// creates keys in the new schema. A key in another format exists only with the
// identifier that belongs to it, and only after the migration.
//
// Task: TASK-0614 AC-07
func TestApiKeyFormatMigrationUpDown(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, apiKeyFormatVersion-1); err != nil {
		t.Fatal(err)
	}
	const user = "usr_01m834d12we2e8b2v8d8353hcz"
	if _, err := pool.Exec(ctx, `INSERT INTO auth.users (id, username, email, root_admin, created_at)
		VALUES ($1, 'previous-panel', 'previous-panel@example.test', true, now())`, user); err != nil {
		t.Fatal(err)
	}
	id := func(name string) string { return "key_" + strings.Repeat("0", 26-len(name)) + name }
	// earlier is the statement of the release before this migration.
	earlier := func(name, kind string, key secret.Secret, scopes []string) error {
		raw := key.Reveal()
		hash := sha256.Sum256([]byte(raw))
		_, err := pool.Exec(ctx, `INSERT INTO auth.api_keys (id, kind, user_id, prefix, key_sha256, description, scopes, allowed_ips, created_at)
			VALUES ($1, $2, $3, $4, $5, $1, $6, '{192.0.2.0/24}', now())`, id(name), kind, user, raw[8:16], hash[:], scopes)
		return err
	}
	insert := func(name, kind, format string, identifier *string, prefix string) error {
		hash := sha256.Sum256([]byte(name))
		_, err := pool.Exec(ctx, `INSERT INTO auth.api_keys (id, kind, user_id, prefix, key_sha256, description, scopes, created_at, format, identifier)
			VALUES ($1, $2, $3, $4, $5, '', '{admin.nodes.read}', now(), $6, $7)`, id(name), kind, user, prefix, hash[:], format, identifier)
		return err
	}
	refused := func(what, code string, err error) {
		t.Helper()
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Errorf("%s: got %v, want SQLSTATE %s", what, err, code)
		}
	}
	const check, unique = "23514", "23505"

	account, application := nativeTestKey("k", strings.Repeat("a2b3", 8)), nativeTestKey("a", strings.Repeat("c4d5", 8))
	later := nativeTestKey("k", strings.Repeat("e6f7", 8))
	scopes := []string{string(permissions.AdminNodesRead)}
	if err := errors.Join(earlier("account", "account", account, nil), earlier("application", "application", application, scopes)); err != nil {
		t.Fatal(err)
	}

	if _, err := p.UpTo(ctx, apiKeyFormatVersion); err != nil {
		t.Fatal(err)
	}
	if err := earlier("later", "account", later, nil); err != nil {
		t.Fatalf("the earlier release creates a key in the new schema: %v", err)
	}
	for _, c := range []struct{ name, kind, format, identifier string }{
		{"ptlc", "account", "pterodactyl", "ptlc_AAAAaaaa000"}, {"ptla", "application", "pterodactyl", "ptla_BBBBbbbb111"},
		{"pacc", "account", "pelican", "pacc_CCCCcccc222"}, {"papp", "application", "pelican", "papp_DDDDdddd999"},
	} {
		if err := insert(c.name, c.kind, c.format, &c.identifier, c.identifier[5:13]); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	text := func(s string) *string { return &s }
	for what, err := range map[string]error{
		"an unknown format":                      insert("x", "account", "wings", text("ptlc_EEEEeeee333"), "EEEEeeee"),
		"no identifier":                          insert("x", "account", "pelican", nil, "EEEEeeee"),
		"a native key with an identifier":        insert("x", "account", "halvo", text("halvo_k_eeeeeeee"), "eeeeeeee"),
		"a native key with an upper-case prefix": insert("x", "account", "halvo", nil, "EEEEeeee"),
		"the identifier of the other kind":       insert("x", "account", "pelican", text("papp_EEEEeeee333"), "EEEEeeee"),
		"the identifier of the other panel":      insert("x", "account", "pelican", text("ptlc_EEEEeeee333"), "EEEEeeee"),
		"a short identifier":                     insert("x", "account", "pelican", text("pacc_EEEEeeee33"), "EEEEeeee"),
		"another alphabet":                       insert("x", "account", "pelican", text("pacc_EEEEeeee3-3"), "EEEEeeee"),
		"a prefix that is not its own":           insert("x", "account", "pelican", text("pacc_EEEEeeee333"), "FFFFffff"),
	} {
		refused(what, check, err)
	}
	refused("the same identifier twice", unique, insert("x", "account", "pelican", text("pacc_CCCCcccc222"), "CCCCcccc"))

	if _, err := p.DownTo(ctx, apiKeyFormatVersion-1); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := pool.QueryRow(ctx, `SELECT string_agg(description, ' ' ORDER BY description COLLATE "C") FROM auth.api_keys`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != strings.Join([]string{id("later"), id("account"), id("application")}, " ") {
		t.Fatalf("after the rollback of the schema: %s", left)
	}
	refused("the old prefix check after the rollback", check, func() error {
		_, err := pool.Exec(ctx, "UPDATE auth.api_keys SET prefix = 'EEEEeeee' WHERE id = $1", id("later"))
		return err
	}())

	// The next update brings the rest of the schema; the keys work.
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("the next update: %v", err)
	}
	svc, err := auth.NewService(pool, clock.System{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		key   secret.Secret
		kind  auth.KeyKind
		class permissions.RouteClass
	}{
		"account":     {account, auth.KeyAccount, permissions.ClassClient},
		"application": {application, auth.KeyApplication, permissions.ClassApplication},
		"later":       {later, auth.KeyAccount, permissions.ClassClient},
	} {
		req := auth.KeyRequest{Presented: c.key, Class: c.class, Client: auth.Client{IP: netip.MustParseAddr("192.0.2.7")}}
		got, err := svc.AuthenticateKey(ctx, req)
		if err != nil || got.ID != id(name) || got.Kind != c.kind || got.Format != auth.FormatHalvo || got.User.ID != user {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		req.Client.IP = netip.MustParseAddr("198.51.100.7")
		if _, err := svc.AuthenticateKey(ctx, req); !errors.Is(err, auth.ErrKeyIPDenied) {
			t.Errorf("%s from an address outside its list: %v", name, err)
		}
		var format string
		var identifier *string
		var used *time.Time
		if err := pool.QueryRow(ctx, "SELECT format, identifier, last_used_at FROM auth.api_keys WHERE id = $1", id(name)).Scan(&format, &identifier, &used); err != nil || format != "halvo" || identifier != nil || used == nil {
			t.Errorf("%s: format %q, identifier %v, last used %v (%v)", name, format, identifier, used, err)
		}
	}
}
