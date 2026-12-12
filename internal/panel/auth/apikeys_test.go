package auth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0009 AC-10, AC-12 (API key), AC-22 (TASK-0084): the API key
// service — format and checksum, hashed storage, constant-time lookup, IP
// allowlist, expiry, last use, the D56 limits, scopes, rate limits per
// key, the D20 revocation cases, compliance, deletion with revocation
// (D41) and the lock order against concurrent account changes.

var keyPattern = regexp.MustCompile(`^halvo_[ka]_[a-z2-7]{32}_[a-z2-7]{7}$`)

// independentChecksum is D56's checksum computed another way: the CRC-32
// as a 35-bit number, base32 of its 40-bit left-aligned form, 7 digits.
func independentChecksum(body string) string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(crc32.ChecksumIEEE([]byte(body)))<<5<<24)
	enc := base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)
	return enc.EncodeToString(b[:5])[:7]
}

func TestApiKeyFormat(t *testing.T) {
	seen := map[string]bool{}
	for _, kind := range []auth.KeyKind{auth.KeyAccount, auth.KeyApplication} {
		for range 200 {
			key, parsed := auth.NewKey(kind)
			raw := key.Reveal()
			if !keyPattern.MatchString(raw) || len(raw) != auth.KeyLen {
				t.Fatalf("key %q does not match the contract pattern", raw)
			}
			if tag := map[auth.KeyKind]string{auth.KeyAccount: "halvo_k_", auth.KeyApplication: "halvo_a_"}[kind]; !strings.HasPrefix(raw, tag) {
				t.Fatalf("%s key %q", kind, raw)
			}
			body := raw[:strings.LastIndex(raw, "_")]
			if got := raw[len(body)+1:]; got != independentChecksum(body) || got != auth.KeyChecksum(body) {
				t.Fatalf("checksum of %q: %s, independent %s", raw, got, independentChecksum(body))
			}
			if !strings.ContainsAny(raw[len(body)+1:len(body)+2], "abcd") {
				t.Fatalf("the checksum's top 3 bits are not zero: %q", raw)
			}
			back, ok := auth.ParseKey(key)
			if !ok || back != parsed || back.Kind != kind || back.Prefix != raw[8:16] || back.Hash != sha256.Sum256([]byte(raw)) {
				t.Fatalf("parse %q: %+v %v", raw, back, ok)
			}
			if seen[raw] {
				t.Fatal("a key repeated")
			}
			seen[raw] = true
		}
	}
	// A fixed vector (an all-"a" random part).
	body := "halvo_k_" + strings.Repeat("a", 32)
	if want := independentChecksum(body); auth.KeyChecksum(body) != want {
		t.Fatalf("vector: %s, want %s", auth.KeyChecksum(body), want)
	}
	if _, ok := auth.ParseKey(secret.New(body + "_" + auth.KeyChecksum(body))); !ok {
		t.Fatal("the vector does not parse")
	}

	key, _ := auth.NewKey(auth.KeyAccount)
	raw := key.Reveal()
	flip := func(s string, i int) string {
		c := byte('a')
		if s[i] == 'a' {
			c = 'b'
		}
		return s[:i] + string(c) + s[i+1:]
	}
	top := raw[:41] + "z" + raw[42:] // a top digit with non-zero top bits
	for name, bad := range map[string]string{
		"empty": "", "short": raw[:47], "long": raw + "a", "random flipped": flip(raw, 20), "check flipped": flip(raw, 45),
		"prefix flipped": flip(raw, 9), "uppercase": strings.ToUpper(raw), "other tag": "halvo_x_" + raw[8:],
		"kind swapped": "halvo_a_" + raw[8:], "separator": raw[:40] + "-" + raw[41:], "top bits": top,
		"padding": raw[:47] + "=", "digit 1": raw[:20] + "1" + raw[21:], "unicode": raw[:46] + "é",
	} {
		if _, ok := auth.ParseKey(secret.New(bad)); ok {
			t.Errorf("%s: %q parsed", name, bad)
		}
	}
}

// keyWorld is a panel with the authfake recorder and helpers for keys.
type keyWorld struct {
	t   *testing.T
	p   *paneltest.Panel
	rec *authfake.Recorder
}

func newKeyWorld(t *testing.T) *keyWorld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	rec, _ := authfake.Install(p)
	return &keyWorld{t: t, p: p, rec: rec}
}

// sudo is a fresh authenticated session of u in sudo mode.
func (w *keyWorld) sudo(u paneltest.User) auth.Session {
	w.t.Helper()
	sess := mustAuthenticate(w.t, w.p, loginAs(w.t, w.p, u, false).Token)
	return mustAuthenticate(w.t, w.p, enterSudo(w.t, w.p, sess, u.Password).Token)
}

func (w *keyWorld) create(sess auth.Session, in auth.CreateKeyInput) (auth.KeyInfo, secret.Secret) {
	w.t.Helper()
	if in.Kind == "" {
		in.Kind = auth.KeyAccount
	}
	info, key, err := w.p.App.Auth.CreateKey(context.Background(), sess, in)
	if err != nil {
		w.t.Fatal(err)
	}
	return info, key
}

func (w *keyWorld) auth(key secret.Secret, ip string, class permissions.RouteClass) (auth.APIKey, error) {
	w.t.Helper()
	return w.p.App.Auth.AuthenticateKey(context.Background(), auth.KeyRequest{Presented: key, Client: clientAt(ip), Class: class})
}

func (w *keyWorld) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

// AC-10, S-13: only the SHA-256 is stored; the key appears in no row, no
// event and no log line; the creation records account:api-key.create.
// AC: SPEC-0009 AC-10
func TestAttackApiKeyStorage(t *testing.T) {
	w := newKeyWorld(t)
	u := w.p.CreateUser("keystore", false)
	info, key := w.create(w.sudo(u), auth.CreateKeyInput{Description: "storage", Client: testClient})
	raw := key.Reveal()
	secretPart := raw[16:40] // the random part beyond the public prefix
	var stored []byte
	var dump string
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT key_sha256, row_to_json(k)::text FROM auth.api_keys k WHERE id = $1", info.ID).Scan(&stored, &dump); err != nil {
		t.Fatal(err)
	}
	if h := sha256.Sum256([]byte(raw)); string(stored) != string(h[:]) {
		t.Fatal("the stored hash is not SHA-256 of the key")
	}
	if strings.Contains(dump, secretPart) || strings.Contains(dump, raw) || !strings.Contains(dump, info.Prefix) {
		t.Fatalf("the row holds the key: %s", dump)
	}
	// The whole database (every text and bytea column of every table) has
	// no copy of the key.
	var leaks int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM (
		SELECT row_to_json(e)::text AS j FROM authfake.events e
		UNION ALL SELECT row_to_json(k)::text FROM auth.api_keys k
		UNION ALL SELECT row_to_json(a)::text FROM activity.events a) x WHERE strpos(x.j, $1) > 0`, secretPart).Scan(&leaks); err != nil {
		t.Fatal(err)
	}
	if leaks != 0 {
		t.Fatalf("%d rows hold the key", leaks)
	}
	if strings.Contains(w.p.Logs.String(), secretPart) {
		t.Fatal("a log line holds the key")
	}
	evs := w.rec.Events(t, activity.AccountApiKeyCreate)
	if len(evs) != 1 || evs[0].Subject("api_key") != info.ID || evs[0].Subject("user") != u.ID || evs[0].Actor.Kind != "user" || strings.Contains(evs[0].Raw, secretPart) {
		t.Fatalf("events %+v", evs)
	}
	// A wrong secret with the right prefix (and a valid checksum) is
	// refused like an unknown key.
	body := raw[:16] + strings.Repeat("a", 24)
	forged := secret.New("halvo_k_" + body[8:] + "_" + auth.KeyChecksum("halvo_k_"+body[8:]))
	if _, err := w.auth(forged, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Fatalf("forged key: %v", err)
	}
	if _, err := w.auth(key, "192.0.2.10", permissions.ClassClient); err != nil {
		t.Fatal(err)
	}
}

// AC-10: IP allowlist (IPv4 and IPv6 CIDRs, before anything else, with
// auth:api-key.ip-denied), expiry, last-use throttling, malformed keys.
// AC: SPEC-0009 AC-10
func TestAttackApiKeyAllowlistExpiryAndLastUse(t *testing.T) {
	w := newKeyWorld(t)
	u := w.p.CreateUser("keyips", false)
	exp := w.p.Clock.Now().Add(time.Hour)
	info, key := w.create(w.sudo(u), auth.CreateKeyInput{
		Description: "ips", AllowedIPs: []string{"192.0.2.0/24", "2001:db8::/32", "198.51.100.7", "192.0.2.9/24"}, ExpiresAt: &exp,
	})
	if strings.Join(info.AllowedIPs, ",") != "192.0.2.0/24,2001:db8::/32,198.51.100.7/32" {
		t.Fatalf("normalized allowlist %v", info.AllowedIPs)
	}
	for _, ip := range []string{"192.0.2.10", "192.0.2.255", "2001:db8::1", "198.51.100.7", "::ffff:192.0.2.11"} {
		if _, err := w.auth(key, ip, permissions.ClassClient); err != nil {
			t.Errorf("%s: %v", ip, err)
		}
	}
	for _, ip := range []string{"192.0.3.1", "198.51.100.8", "2001:db9::1", "10.0.0.1"} {
		if _, err := w.auth(key, ip, permissions.ClassClient); !errors.Is(err, auth.ErrKeyIPDenied) {
			t.Errorf("%s: %v", ip, err)
		}
	}
	// The allowlist comes before the access matrix: a denied address is
	// refused as such even on a route the key would not reach.
	if _, err := w.auth(key, "10.0.0.1", permissions.ClassApplication); !errors.Is(err, auth.ErrKeyIPDenied) {
		t.Fatalf("allowlist before the matrix: %v", err)
	}
	evs := w.rec.Events(t, activity.AuthApiKeyIpDenied)
	if len(evs) != 5 || evs[0].Actor.Kind != "api_key" || evs[0].Actor.ID == nil || *evs[0].Actor.ID != info.ID ||
		evs[0].Subject("user") != u.ID || evs[0].Subject("api_key") != info.ID || evs[0].IP == nil || *evs[0].IP != "192.0.3.1" {
		t.Fatalf("ip-denied events %+v", evs)
	}
	// The events are bounded per key and minute (a leaked key cannot flood
	// the activity log); the refusal itself stays.
	for range auth.KeyIPDeniedEvents + 5 {
		if _, err := w.auth(key, "10.0.0.2", permissions.ClassClient); !errors.Is(err, auth.ErrKeyIPDenied) {
			t.Fatal(err)
		}
	}
	if n := len(w.rec.Events(t, activity.AuthApiKeyIpDenied)); n != auth.KeyIPDeniedEvents {
		t.Fatalf("%d ip-denied events in one minute", n)
	}

	// Last use: written on the first use, not again within a minute.
	lastUse := func() (time.Time, string) {
		var at *time.Time
		var ip *string
		if err := w.p.Pool.QueryRow(context.Background(), "SELECT last_used_at, last_used_ip FROM auth.api_keys WHERE id = $1", info.ID).Scan(&at, &ip); err != nil || at == nil || ip == nil {
			t.Fatalf("last use %v %v %v", at, ip, err)
		}
		return *at, *ip
	}
	first, firstIP := lastUse()
	if !first.Equal(w.p.Clock.Now()) || firstIP != "192.0.2.10" {
		t.Fatalf("first use %s %s", first, firstIP)
	}
	w.p.Clock.Advance(30 * time.Second)
	if _, err := w.auth(key, "198.51.100.7", permissions.ClassClient); err != nil {
		t.Fatal(err)
	}
	if at, ip := lastUse(); !at.Equal(first) || ip != firstIP {
		t.Fatalf("last use moved within a minute: %s %s", at, ip)
	}
	w.p.Clock.Advance(31 * time.Second)
	if _, err := w.auth(key, "198.51.100.7", permissions.ClassClient); err != nil {
		t.Fatal(err)
	}
	if at, ip := lastUse(); !at.Equal(w.p.Clock.Now()) || ip != "198.51.100.7" {
		t.Fatalf("last use after a minute: %s %s", at, ip)
	}

	// Expiry: valid until expires_at, then token_invalid.
	w.p.Clock.Advance(time.Hour)
	if _, err := w.auth(key, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) || problemCode(err) != apierrors.TokenInvalid {
		t.Fatalf("expired key: %v", err)
	}
	for _, bad := range []string{"", "halvo_k_", "Bearer x", key.Reveal()[:47], key.Reveal() + " "} {
		if _, err := w.auth(secret.New(bad), "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// AC-10: the D56 limits (25 account keys per user, 25 application keys
// per creator, 500 per instance), scopes omitted vs [] and the field
// checks.
// AC: SPEC-0009 AC-10
func TestApiKeyLimitsAndScopes(t *testing.T) {
	w := newKeyWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("keylimits", false)
	sess := w.sudo(u)
	for range auth.AccountKeysPerUser {
		w.create(sess, auth.CreateKeyInput{Description: "k"})
	}
	if _, _, err := w.p.App.Auth.CreateKey(ctx, sess, auth.CreateKeyInput{Kind: auth.KeyAccount}); !errors.Is(err, auth.ErrKeyLimit) {
		t.Fatalf("26th account key: %v", err)
	}
	root := w.p.CreateUser("keylimitroot", true)
	rs := w.sudo(root)
	app := auth.CreateKeyInput{Kind: auth.KeyApplication, Description: "a", Scopes: []string{string(permissions.AdminNodesRead)}}
	for range auth.ApplicationKeysPerCreator {
		w.create(rs, app)
	}
	if _, _, err := w.p.App.Auth.CreateKey(ctx, rs, app); !errors.Is(err, auth.ErrKeyLimit) {
		t.Fatalf("26th application key: %v", err)
	}
	// The instance limit: 475 more application keys of another creator.
	other := w.p.CreateUser("keylimitother", true)
	w.exec(`INSERT INTO auth.api_keys (id, kind, user_id, prefix, key_sha256, description, scopes, created_at)
		SELECT 'key_' || lpad(to_char(g, 'FM9999999999'), 26, '0'), 'application', $1,
		       translate(lpad(to_char(g, 'FM99999999'), 8, 'a'), '0189', 'wxyz'), sha256(int8send(g)), 'bulk', ARRAY['admin.nodes.read'], now()
		FROM generate_series(1, $2::int) g`, other.ID, auth.ApplicationKeysPerInstance-auth.ApplicationKeysPerCreator)
	third := w.p.CreateUser("keylimitthird", true)
	if _, _, err := w.p.App.Auth.CreateKey(ctx, w.sudo(third), app); !errors.Is(err, auth.ErrKeyLimit) {
		t.Fatalf("501st application key: %v", err)
	}
	// Account keys are not part of the instance limit.
	w.create(w.sudo(third), auth.CreateKeyInput{Description: "account key beside 500 application keys"})

	now := w.p.Clock.Now()
	past := now.Add(-time.Second)
	for name, in := range map[string]auth.CreateKeyInput{
		"scopes []":                 {Kind: auth.KeyAccount, Scopes: []string{}},
		"admin scope on account":    {Kind: auth.KeyAccount, Scopes: []string{string(permissions.AdminNodesRead)}},
		"role-only admin scope":     {Kind: auth.KeyApplication, Scopes: []string{string(permissions.AdminUsersExport)}},
		"server scope on app":       {Kind: auth.KeyApplication, Scopes: []string{string(permissions.ServerFilesRead)}},
		"app without scopes":        {Kind: auth.KeyApplication},
		"unknown scope":             {Kind: auth.KeyAccount, Scopes: []string{"server.nothing"}},
		"duplicate scope":           {Kind: auth.KeyAccount, Scopes: []string{string(permissions.ServerFilesRead), string(permissions.ServerFilesRead)}},
		"65 scopes":                 {Kind: auth.KeyAccount, Scopes: make([]string, 65)},
		"description 192":           {Kind: auth.KeyAccount, Description: strings.Repeat("ä", 192)},
		"description NUL":           {Kind: auth.KeyAccount, Description: "a\x00b"},
		"51 addresses":              {Kind: auth.KeyAccount, AllowedIPs: make([]string, 51)},
		"bad address":               {Kind: auth.KeyAccount, AllowedIPs: []string{"192.0.2.300"}},
		"zone":                      {Kind: auth.KeyAccount, AllowedIPs: []string{"fe80::1%eth0"}},
		"mapped":                    {Kind: auth.KeyAccount, AllowedIPs: []string{"::ffff:192.0.2.1"}},
		"prefix length":             {Kind: auth.KeyAccount, AllowedIPs: []string{"192.0.2.0/33"}},
		"expiry in the past":        {Kind: auth.KeyAccount, ExpiresAt: &past},
		"expiry now":                {Kind: auth.KeyAccount, ExpiresAt: &now},
		"hostname in the allowlist": {Kind: auth.KeyAccount, AllowedIPs: []string{"example.com"}},
	} {
		if _, _, err := auth.ValidateKeyInput(in, now); problemCode(err) != apierrors.ValidationFailed {
			t.Errorf("%s: %v", name, err)
		}
	}
	scopes, _, err := auth.ValidateKeyInput(auth.CreateKeyInput{Kind: auth.KeyAccount}, now)
	if err != nil || scopes != nil {
		t.Fatalf("omitted scopes: %v %v", scopes, err)
	}
	if _, _, err := auth.ValidateKeyInput(auth.CreateKeyInput{Kind: auth.KeyAccount, Description: strings.Repeat("ä", 191)}, now); err != nil {
		t.Fatal(err)
	}
	// Omitted scopes are stored as NULL (every server permission), a set
	// as given.
	var nulls, sets int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FILTER (WHERE scopes IS NULL), count(*) FILTER (WHERE scopes IS NOT NULL) FROM auth.api_keys WHERE user_id = $1", u.ID).Scan(&nulls, &sets); err != nil || nulls != 25 || sets != 0 {
		t.Fatalf("%d null, %d set (%v)", nulls, sets, err)
	}
	evs := w.rec.Events(t, activity.AdminApiKeyCreate)
	if len(evs) != auth.ApplicationKeysPerCreator || !evs[0].Actor.IsAdmin || evs[0].Subject("user") != root.ID {
		t.Fatalf("%d admin:api-key.create events", len(evs))
	}
}

// AC-10 (D56): a prefix collision at creation draws a new key; a source
// that always collides fails after a bounded number of draws.
// AC: SPEC-0009 AC-10
func TestApiKeyPrefixCollision(t *testing.T) {
	w := newKeyWorld(t)
	u := w.p.CreateUser("keycollide", false)
	sess := w.sudo(u)
	first, _ := w.create(sess, auth.CreateKeyInput{Description: "first"})
	var draws atomic.Int32
	auth.SetKeySource(w.p.App.Auth, func(kind auth.KeyKind) (secret.Secret, auth.ParsedKey) {
		k, parsed := auth.NewKey(kind)
		if draws.Add(1) == 1 {
			parsed.Prefix = first.Prefix // the same public prefix as the first key
		}
		return k, parsed
	})
	second, key := w.create(sess, auth.CreateKeyInput{Description: "second"})
	if draws.Load() != 2 || second.Prefix == first.Prefix {
		t.Fatalf("%d draws, prefixes %s %s", draws.Load(), first.Prefix, second.Prefix)
	}
	if got, err := w.auth(key, "192.0.2.10", permissions.ClassClient); err != nil || got.ID != second.ID {
		t.Fatalf("the redrawn key: %+v %v", got, err)
	}
	auth.SetKeySource(w.p.App.Auth, func(kind auth.KeyKind) (secret.Secret, auth.ParsedKey) {
		k, parsed := auth.NewKey(kind)
		parsed.Prefix = first.Prefix
		return k, parsed
	})
	if _, _, err := w.p.App.Auth.CreateKey(context.Background(), sess, auth.CreateKeyInput{Kind: auth.KeyAccount}); err == nil || problemCode(err) != "" {
		t.Fatalf("an always-colliding source: %v", err)
	}
	auth.SetKeySource(w.p.App.Auth, nil)
}

// AC-10 (D19, S-09): per-key buckets with the configured limits (injected
// clock), never one bucket for every key.
// AC: SPEC-0009 AC-10
func TestAttackApiKeyRateLimits(t *testing.T) {
	w := newKeyWorld(t)
	w.p.App.Auth.SetKeyRates(func(context.Context) (auth.KeyRates, error) { return auth.KeyRates{Client: 3, Application: 2}, nil })
	u := w.p.CreateUser("keyrate", false)
	sess := w.sudo(u)
	_, a := w.create(sess, auth.CreateKeyInput{Description: "a"})
	_, b := w.create(sess, auth.CreateKeyInput{Description: "b"})
	for i := range 3 {
		if _, err := w.auth(a, "192.0.2.10", permissions.ClassClient); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	_, err := w.auth(a, "192.0.2.10", permissions.ClassClient)
	var pe *problem.Error
	if !errors.As(err, &pe) || pe.Code != apierrors.RateLimited || pe.RetryAfter <= 0 || pe.RetryAfter > time.Minute {
		t.Fatalf("4th request: %v", err)
	}
	// Another key of the same user (and the same address) has its own
	// bucket.
	if _, err := w.auth(b, "192.0.2.10", permissions.ClassClient); err != nil {
		t.Fatalf("the other key: %v", err)
	}
	w.p.Clock.Advance(time.Minute)
	if _, err := w.auth(a, "192.0.2.10", permissions.ClassClient); err != nil {
		t.Fatalf("after the window: %v", err)
	}
	root := w.p.CreateUser("keyraterooot", true)
	_, app := w.create(w.sudo(root), auth.CreateKeyInput{Kind: auth.KeyApplication, Scopes: []string{string(permissions.AdminNodesRead)}})
	for range 2 {
		if _, err := w.auth(app, "192.0.2.10", permissions.ClassApplication); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.auth(app, "192.0.2.10", permissions.ClassApplication); problemCode(err) != apierrors.RateLimited {
		t.Fatalf("application limit: %v", err)
	}
	// Refused requests count too (a key cannot probe without limit), and
	// the default limits apply without a source.
	w.p.App.Auth.SetKeyRates(nil)
	w.p.Clock.Advance(time.Minute)
	for i := range auth.DefaultClientKeyRate {
		if _, err := w.auth(b, "192.0.2.10", permissions.ClassAccountRead); !errors.Is(err, auth.ErrKeyNotAllowed) {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if _, err := w.auth(b, "192.0.2.10", permissions.ClassClient); problemCode(err) != apierrors.RateLimited {
		t.Fatalf("default limit: %v", err)
	}
}

// AC-10 (D38): the access matrix per key kind; D8, D40: compliance.
// AC: SPEC-0009 AC-10
func TestApiKeyMatrixAndCompliance(t *testing.T) {
	w := newKeyWorld(t)
	u := w.p.CreateUser("keymatrix", false)
	root := w.p.CreateUser("keymatrixroot", true)
	_, account := w.create(w.sudo(u), auth.CreateKeyInput{Description: "account"})
	_, app := w.create(w.sudo(root), auth.CreateKeyInput{Kind: auth.KeyApplication, Scopes: []string{string(permissions.AdminNodesRead)}})
	for _, class := range permissions.RouteClasses() {
		for kind, key := range map[auth.KeyKind]secret.Secret{auth.KeyAccount: account, auth.KeyApplication: app} {
			access, _ := permissions.ClassAccess(class, auth.KeyCredential(kind))
			_, err := w.auth(key, "192.0.2.10", class)
			if allowed := access == permissions.AccessAllow; allowed != (err == nil) || (!allowed && !errors.Is(err, auth.ErrKeyNotAllowed)) {
				t.Errorf("%s key on %s (%s): %v", kind, class, access, err)
			}
		}
	}
	// D82: account keys reach exactly the client and public classes,
	// application keys exactly the application and public classes.
	if auth.AdmitKey(permissions.ClassClient, auth.KeyAccount) != nil || auth.AdmitKey(permissions.ClassApplication, auth.KeyAccount) == nil ||
		auth.AdmitKey(permissions.ClassApplication, auth.KeyApplication) != nil || auth.AdmitKey(permissions.ClassClient, auth.KeyApplication) == nil ||
		auth.AdmitKey(permissions.ClassClient, "other") == nil {
		t.Fatal("AdmitKey")
	}
	// TASK-0090 F6: a session-only operation refuses a key of its class.
	if _, err := w.p.App.Auth.AuthenticateKey(context.Background(), auth.KeyRequest{Presented: app, Client: testClient, Class: permissions.ClassApplication, SessionOnly: true}); !errors.Is(err, auth.ErrKeyNotAllowed) {
		t.Fatalf("session-only: %v", err)
	}

	// Compliance: auth.mfa_required = all refuses every key of a user
	// without a factor (D8), and their creation.
	w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredAll, PasswordLogin: true}, nil
	})
	if _, err := w.auth(account, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrMfaRequired) {
		t.Fatalf("non-compliant key: %v", err)
	}
	w.p.App.Auth.SetSecondFactor(func(context.Context, db.DBTX, string) (bool, error) { return true, nil })
	if _, err := w.auth(account, "192.0.2.10", permissions.ClassClient); err != nil {
		t.Fatalf("compliant key: %v", err)
	}
	w.p.App.Auth.SetSecondFactor(nil)
	w.p.App.Auth.SetPolicy(nil)
	sess := w.sudo(u) // a sudo session taken while the user complied
	w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredAll, PasswordLogin: true}, nil
	})
	if _, _, err := w.p.App.Auth.CreateKey(context.Background(), sess, auth.CreateKeyInput{Kind: auth.KeyAccount}); !errors.Is(err, auth.ErrMfaRequired) {
		t.Fatalf("creation by a non-compliant user: %v", err)
	}
	var issued int64
	err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
		k := auth.APIKey{ID: w.keyID(u.ID), Kind: auth.KeyAccount, User: auth.User{ID: u.ID}, AuthVersion: stateOf(t, w.p, u.ID).authVersion}
		var err error
		issued, err = w.p.App.Auth.LockForIssueKey(context.Background(), tx, k)
		return err
	})
	if !errors.Is(err, auth.ErrMfaRequired) || issued != 0 {
		t.Fatalf("issuance for a non-compliant user: %d %v", issued, err)
	}
}

// keyID is the ID of the (first) key of userID.
func (w *keyWorld) keyID(userID string) string {
	w.t.Helper()
	var id string
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT id FROM auth.api_keys WHERE user_id = $1 ORDER BY id LIMIT 1", userID).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// AC-10 (D20): deleting a key, the user's password change (also a reset or
// the first password), account deletion and the creator losing the
// permission end the key at its next request; no cache across requests.
// AC: SPEC-0009 AC-10
func TestAttackApiKeyRevocationCases(t *testing.T) {
	w := newKeyWorld(t)
	ctx := context.Background()

	t.Run("deletion", func(t *testing.T) {
		u := w.p.CreateUser("keyrevdel", false)
		sess := w.sudo(u)
		info, key := w.create(sess, auth.CreateKeyInput{Description: "d"})
		if _, err := w.auth(key, "192.0.2.10", permissions.ClassClient); err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.App.Auth.DeleteKey(ctx, sess, auth.KeyAccount, info.ID, testClient); err != nil {
			t.Fatal(err)
		}
		if _, err := w.auth(key, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
			t.Fatalf("deleted key: %v", err)
		}
	})
	t.Run("password change", func(t *testing.T) {
		u := w.p.CreateUser("keyrevpw", false)
		sess := w.sudo(u)
		_, key := w.create(sess, auth.CreateKeyInput{Description: "p"})
		_, other := w.create(sess, auth.CreateKeyInput{Description: "p2"})
		if _, err := w.p.App.Auth.ChangePassword(ctx, auth.ChangePasswordInput{
			Session: sess, Current: secret.New(u.Password), HasCurrent: true, New: secret.New("a changed password of the key user"), ClientIP: testClient.IP,
		}); err != nil {
			t.Fatal(err)
		}
		for _, k := range []secret.Secret{key, other} {
			if _, err := w.auth(k, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
				t.Fatalf("key after a password change: %v", err)
			}
		}
		// A key created after the change is bound to the new password.
		u.Password = "a changed password of the key user"
		_, fresh := w.create(w.sudo(u), auth.CreateKeyInput{Description: "p3"})
		if _, err := w.auth(fresh, "192.0.2.10", permissions.ClassClient); err != nil {
			t.Fatal(err)
		}
		// Every password set ends it, a reset or the admin set alike: the
		// stored hash changes.
		w.exec("UPDATE auth.users SET password_hash = $2 WHERE id = $1", u.ID, "$argon2id$v=19$m=8,t=1,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA")
		if _, err := w.auth(fresh, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
			t.Fatalf("key after a password set: %v", err)
		}
	})
	t.Run("account deletion", func(t *testing.T) {
		u := w.p.CreateUser("keyrevacct", false)
		_, key := w.create(w.sudo(u), auth.CreateKeyInput{Description: "a"})
		w.exec("DELETE FROM auth.sessions WHERE user_id = $1", u.ID)
		w.exec("DELETE FROM auth.users WHERE id = $1", u.ID)
		if _, err := w.auth(key, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
			t.Fatalf("key of a deleted account: %v", err)
		}
	})
	t.Run("creator loses the permission", func(t *testing.T) {
		root := w.p.CreateUser("keyrevroot", true)
		_, key := w.create(w.sudo(root), auth.CreateKeyInput{Kind: auth.KeyApplication, Scopes: []string{string(permissions.AdminNodesRead)}})
		holds := atomic.Bool{}
		holds.Store(true)
		req := func() error {
			_, err := w.p.App.Auth.AuthenticateKey(ctx, auth.KeyRequest{Presented: key, Client: testClient, Class: permissions.ClassApplication,
				CreatorAllowed: func(_ context.Context, creator auth.User) (bool, error) {
					if creator.ID != root.ID {
						t.Errorf("creator %s", creator.ID)
					}
					return holds.Load(), nil
				}})
			return err
		}
		if err := req(); err != nil {
			t.Fatal(err)
		}
		holds.Store(false)
		if err := req(); !errors.Is(err, auth.ErrKeyInvalid) {
			t.Fatalf("creator without admin.api_keys.manage: %v", err)
		}
		// The creator's current root flag is read on every request (the
		// base of the grant computation, D17).
		holds.Store(true)
		w.exec("UPDATE auth.users SET root_admin = false WHERE id = $1", root.ID)
		k, err := w.p.App.Auth.AuthenticateKey(ctx, auth.KeyRequest{Presented: key, Client: testClient, Class: permissions.ClassApplication})
		if err != nil || k.User.RootAdmin {
			t.Fatalf("demoted creator: %+v %v", k, err)
		}
	})
}

// AC-22 (D41, D72): deleting a key bumps its user's auth_version, writes
// RevokeUser, re-stamps the acting session on a rotated ID with its sudo
// ticket and ends every other session; an application key deleted by
// another admin bumps the creator, not the actor.
// AC: SPEC-0009 AC-22
func TestAttackApiKeyDeletionRevokes(t *testing.T) {
	w := newKeyWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("keydelrev", false)
	acting := w.sudo(u)
	other := loginAs(t, w.p, u, false)
	info, _ := w.create(acting, auth.CreateKeyInput{Description: "x"})
	before := stateOf(t, w.p, u.ID)
	res, err := w.p.App.Auth.DeleteKey(ctx, acting, auth.KeyAccount, info.ID, testClient)
	if err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, w.p, u.ID)
	if after.authVersion != before.authVersion+1 || after.revocations != before.revocations+1 || after.sessions != 1 {
		t.Fatalf("before %+v, after %+v", before, after)
	}
	var logAV int64
	if err := w.p.Pool.QueryRow(ctx, "SELECT max(auth_version) FROM authz.revocation_log WHERE user_id = $1 AND kind = 'user'", u.ID).Scan(&logAV); err != nil || logAV != after.authVersion {
		t.Fatalf("revocation log av %d (%v), user av %d", logAV, err, after.authVersion)
	}
	if res == nil || res.Session.ID == acting.ID || res.Session.PublicID != acting.PublicID || res.Session.AuthVersion != after.authVersion || !res.Session.Sudo(w.p.Clock.Now()) {
		t.Fatalf("rotated session %+v", res)
	}
	if _, err := authenticate(t, w.p, res.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := authenticate(t, w.p, other.Token); err == nil {
		t.Fatal("another session of the user survived the deletion")
	}
	evs := w.rec.Events(t, activity.AccountApiKeyDelete)
	if len(evs) != 1 || evs[0].Subject("api_key") != info.ID || evs[0].Subject("user") != u.ID {
		t.Fatalf("events %+v", evs)
	}
	// Another user's account key is not found (no enumeration), the
	// session's own deleted key neither.
	v := w.p.CreateUser("keydelvictim", false)
	vinfo, vkey := w.create(w.sudo(v), auth.CreateKeyInput{Description: "victim"})
	if _, err := w.p.App.Auth.DeleteKey(ctx, res.Session, auth.KeyAccount, vinfo.ID, testClient); !errors.Is(err, auth.ErrKeyNotFound) {
		t.Fatalf("another user's key: %v", err)
	}
	if _, err := w.p.App.Auth.DeleteKey(ctx, res.Session, auth.KeyAccount, info.ID, testClient); !errors.Is(err, auth.ErrKeyNotFound) {
		t.Fatalf("a deleted key: %v", err)
	}
	if _, err := w.auth(vkey, "192.0.2.10", permissions.ClassClient); err != nil {
		t.Fatalf("the victim's key was touched: %v", err)
	}
	// Without sudo the deletion is refused.
	plain := mustAuthenticate(t, w.p, loginAs(t, w.p, v, false).Token)
	if _, err := w.p.App.Auth.DeleteKey(ctx, plain, auth.KeyAccount, vinfo.ID, testClient); !errors.Is(err, auth.ErrSudoRequired) {
		t.Fatalf("without sudo: %v", err)
	}

	// An application key deleted by another root admin: the creator's
	// auth_version moves, the actor's session is untouched.
	creator := w.p.CreateUser("keydelcreator", true)
	appInfo, appKey := w.create(w.sudo(creator), auth.CreateKeyInput{Kind: auth.KeyApplication, Scopes: []string{string(permissions.AdminNodesRead)}})
	admin := w.p.CreateUser("keydeladmin", true)
	adminSess := w.sudo(admin)
	cBefore, aBefore := stateOf(t, w.p, creator.ID), stateOf(t, w.p, admin.ID)
	res, err = w.p.App.Auth.DeleteKey(ctx, adminSess, auth.KeyApplication, appInfo.ID, testClient)
	if err != nil || res != nil {
		t.Fatalf("delete another creator's key: %+v %v", res, err)
	}
	if c, a := stateOf(t, w.p, creator.ID), stateOf(t, w.p, admin.ID); c.authVersion != cBefore.authVersion+1 || c.revocations != cBefore.revocations+1 || a.authVersion != aBefore.authVersion {
		t.Fatalf("creator %+v → %+v, actor %+v → %+v", cBefore, c, aBefore, a)
	}
	if _, err := w.auth(appKey, "192.0.2.10", permissions.ClassApplication); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Fatalf("deleted application key: %v", err)
	}
	if evs := w.rec.Events(t, activity.AdminApiKeyDelete); len(evs) != 1 || !evs[0].Actor.IsAdmin || *evs[0].Actor.ID != admin.ID || evs[0].Subject("user") != creator.ID {
		t.Fatalf("admin events %+v", evs)
	}
	// The kinds do not mix: an application key is not found as an account
	// key and vice versa.
	_, _ = w.create(w.sudo(creator), auth.CreateKeyInput{Kind: auth.KeyApplication, Scopes: []string{string(permissions.AdminNodesRead)}})
	if _, err := w.p.App.Auth.DeleteKey(ctx, w.sudo(creator), auth.KeyAccount, w.keyID(creator.ID), testClient); !errors.Is(err, auth.ErrKeyNotFound) {
		t.Fatalf("kind mix: %v", err)
	}
}

// issue runs LockForIssueKey for key in its own transaction.
func (w *keyWorld) issue(key auth.APIKey) (int64, error) {
	var av int64
	err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
		var err error
		av, err = w.p.App.Auth.LockForIssueKey(context.Background(), tx, key)
		return err
	})
	return av, err
}

// AC-22 (D41): LockForIssueKey serializes a token issuance against a
// concurrent deletion of the key: either the issuance commits first and
// its token carries an auth_version the deletion then moves past (it dies
// at its next check), or the deletion commits first and nothing is issued.
// AC: SPEC-0009 AC-22
func TestAttackLockForIssueKeyRace(t *testing.T) {
	w := newKeyWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("keyrace", false)

	t.Run("issuance first", func(t *testing.T) {
		sess := w.sudo(u)
		_, key := w.create(sess, auth.CreateKeyInput{Description: "race"})
		k, err := w.auth(key, "192.0.2.10", permissions.ClassClient)
		if err != nil {
			t.Fatal(err)
		}
		delErr := make(chan error, 1)
		var paused atomic.Bool
		w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
			if point == auth.HookKeyIssueLocked && paused.CompareAndSwap(false, true) {
				go func() { _, err := w.p.App.Auth.DeleteKey(ctx, sess, auth.KeyAccount, k.ID, testClient); delErr <- err }()
				w.p.WaitReadyOrBlocked(t, never) // the deletion waits for the issuance's user row
			}
		})
		av, err := w.issue(k)
		w.p.App.Auth.Hooks.Set(nil)
		if err != nil || !paused.Load() {
			t.Fatalf("issuance: %v", err)
		}
		if err := paneltest.Outcome(t, delErr); err != nil {
			t.Fatal(err)
		}
		if now := stateOf(t, w.p, u.ID).authVersion; now <= av {
			t.Fatalf("the token's av %d survives the deletion (user av %d)", av, now)
		}
		if _, err := w.issue(k); !errors.Is(err, auth.ErrKeyInvalid) {
			t.Fatalf("issuance after the deletion: %v", err)
		}
	})
	t.Run("deletion first", func(t *testing.T) {
		sess := w.sudo(u)
		_, key := w.create(sess, auth.CreateKeyInput{Description: "race2"})
		k, err := w.auth(key, "192.0.2.10", permissions.ClassClient)
		if err != nil {
			t.Fatal(err)
		}
		issued := make(chan error, 1)
		var paused atomic.Bool
		w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
			if point == auth.HookKeyDeleted && paused.CompareAndSwap(false, true) {
				go func() { _, err := w.issue(k); issued <- err }()
				w.p.WaitReadyOrBlocked(t, never) // the issuance waits for the deletion's user row
			}
		})
		if _, err := w.p.App.Auth.DeleteKey(ctx, sess, auth.KeyAccount, k.ID, testClient); err != nil || !paused.Load() {
			t.Fatalf("deletion: %v", err)
		}
		w.p.App.Auth.Hooks.Set(nil)
		if err := paneltest.Outcome(t, issued); !errors.Is(err, auth.ErrKeyInvalid) {
			t.Fatalf("issuance after a concurrent deletion: %v", err)
		}
	})
}

// The lock order of rootguard.go (TASK-0083) with the API-key paths: a key
// creation, a token issuance on a key and a key deletion racing an account
// change of the same user (revoke-others, a password change) in both
// orders never deadlock; the second waits for the first's user row and
// both decide on the committed state.
func TestAttackApiKeyLockOrderNoDeadlock(t *testing.T) {
	w := newKeyWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("keylockorder", false)
	password := u.Password
	next := 0
	changePassword := func(sess auth.Session) func() error {
		return func() error {
			next++
			np := fmt.Sprintf("the lock order password number %d", next)
			_, err := w.p.App.Auth.ChangePassword(ctx, auth.ChangePasswordInput{
				Session: sess, Current: secret.New(password), HasCurrent: true, New: secret.New(np), ClientIP: testClient.IP,
			})
			if err == nil {
				password = np
			}
			return err
		}
	}
	revokeOthers := func(sess auth.Session) func() error {
		return func() error { _, _, err := w.p.App.Auth.RevokeOtherSessions(ctx, sess, testClient); return err }
	}
	sudo := func() auth.Session {
		u.Password = password
		return w.sudo(u)
	}
	// race pauses first at point (holding its locks), starts second, waits
	// until second waits for a lock, then lets first commit.
	race := func(point string, first, second func() error) (error, error) {
		t.Helper()
		var paused atomic.Bool
		secondErr := make(chan error, 1)
		w.p.App.Auth.Hooks.Set(func(_ context.Context, p string) {
			if p == point && paused.CompareAndSwap(false, true) {
				go func() { secondErr <- second() }()
				w.p.WaitReadyOrBlocked(t, never)
			}
		})
		defer w.p.App.Auth.Hooks.Set(nil)
		errFirst := first()
		if !paused.Load() {
			t.Fatalf("first never reached %s: %v", point, errFirst)
		}
		return errFirst, paneltest.Outcome(t, secondErr)
	}
	create := func(sess auth.Session, out *secret.Secret) func() error {
		return func() error {
			_, k, err := w.p.App.Auth.CreateKey(ctx, sess, auth.CreateKeyInput{Kind: auth.KeyAccount, Description: "lock order"})
			*out = k
			return err
		}
	}

	t.Run("create then revoke-others", func(t *testing.T) {
		s := sudo()
		var key secret.Secret
		e1, e2 := race(auth.HookKeyCreateLocked, create(s, &key), revokeOthers(s))
		// The revocation re-checks the session after the creation
		// committed; both succeed and the key stays valid (keys are not
		// sessions).
		if e1 != nil || e2 != nil {
			t.Fatalf("create %v, revoke %v", e1, e2)
		}
		if _, err := w.auth(key, "192.0.2.10", permissions.ClassClient); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("revoke-others then create", func(t *testing.T) {
		s := sudo()
		var key secret.Secret
		e1, e2 := race(auth.HookSessionsRevoked, revokeOthers(s), create(s, &key))
		// The creation waited for the revocation, which rotated the session
		// it carries: it is refused as a stale session, never deadlocked.
		if e1 != nil || !errors.Is(e2, auth.ErrUnauthorized) {
			t.Fatalf("revoke %v, create %v", e1, e2)
		}
	})
	t.Run("create then password change", func(t *testing.T) {
		s := sudo()
		var key secret.Secret
		e1, e2 := race(auth.HookKeyCreateLocked, create(s, &key), changePassword(s))
		if e1 != nil || e2 != nil {
			t.Fatalf("create %v, change %v", e1, e2)
		}
		// The key was bound to the old password: the change ends it.
		if _, err := w.auth(key, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
			t.Fatalf("key after the racing change: %v", err)
		}
	})
	t.Run("password change then create", func(t *testing.T) {
		s := sudo()
		var key secret.Secret
		e1, e2 := race(hook.PasswordBumped, changePassword(s), create(s, &key))
		if e1 != nil || !errors.Is(e2, auth.ErrUnauthorized) {
			t.Fatalf("change %v, create %v", e1, e2)
		}
	})
	t.Run("issuance then password change", func(t *testing.T) {
		s := sudo()
		_, key := w.create(s, auth.CreateKeyInput{Description: "issue"})
		k, err := w.auth(key, "192.0.2.10", permissions.ClassClient)
		if err != nil {
			t.Fatal(err)
		}
		var av int64
		e1, e2 := race(auth.HookKeyIssueLocked, func() error { var err error; av, err = w.issue(k); return err }, changePassword(s))
		if e1 != nil || e2 != nil {
			t.Fatalf("issue %v, change %v", e1, e2)
		}
		if stateOf(t, w.p, u.ID).authVersion <= av {
			t.Fatal("the issued token outlives the password change")
		}
	})
	t.Run("deletion then revoke-others", func(t *testing.T) {
		s := sudo()
		info, _ := w.create(s, auth.CreateKeyInput{Description: "del"})
		var rotated *auth.LoginResult
		e1, e2 := race(auth.HookKeyDeleted, func() error {
			var err error
			rotated, err = w.p.App.Auth.DeleteKey(ctx, s, auth.KeyAccount, info.ID, testClient)
			return err
		}, revokeOthers(s))
		// The deletion rotated the acting session; the revocation carrying
		// the old one is refused after waiting.
		if e1 != nil || rotated == nil || !errors.Is(e2, auth.ErrUnauthorized) {
			t.Fatalf("delete %v, revoke %v", e1, e2)
		}
	})
}

// demote takes the root flag of userID away and bumps auth_version in one
// transaction (the shape of every grant change, SPEC-0010 D6); hold, when
// set, runs inside it after the update, before the commit.
func (w *keyWorld) demote(userID string, hold func()) error {
	return db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), "UPDATE auth.users SET root_admin = false, auth_version = auth_version + 1 WHERE id = $1", userID); err != nil {
			return err
		}
		if hold != nil {
			hold()
		}
		return nil
	})
}

// rv0084 finding 1 (D41; SPEC-0010 D6): LockForIssueKey refuses an
// issuance whose request was authenticated before the user's auth_version
// or root flag moved (a demotion), and re-checks the application creator's
// admin.api_keys.manage under the user row lock; a fresh request then
// authenticates under the new grants.
func TestAttackLockForIssueKeyStaleSnapshot(t *testing.T) {
	w := newKeyWorld(t)
	ctx := context.Background()
	for _, kind := range []auth.KeyKind{auth.KeyApplication, auth.KeyAccount} {
		t.Run(string(kind), func(t *testing.T) {
			u := w.p.CreateUser("stale"+string(kind), true)
			in := auth.CreateKeyInput{Kind: kind, Description: "stale"}
			class := permissions.ClassClient
			if kind == auth.KeyApplication {
				in.Scopes, class = []string{string(permissions.AdminNodesRead)}, permissions.ClassApplication
			}
			_, raw := w.create(w.sudo(u), in)
			k, err := w.auth(raw, "192.0.2.10", class)
			if err != nil || !k.User.RootAdmin {
				t.Fatalf("%+v %v", k, err)
			}
			if err := w.demote(u.ID, nil); err != nil {
				t.Fatal(err)
			}
			if av, err := w.issue(k); !errors.Is(err, auth.ErrKeyInvalid) || av != 0 {
				t.Fatalf("issuance on the pre-demotion snapshot: av %d (authenticated %d), %v", av, k.AuthVersion, err)
			}
			// A root flag that moved without a version bump is stale too.
			w.exec("UPDATE auth.users SET root_admin = true WHERE id = $1", u.ID)
			fresh, err := w.auth(raw, "192.0.2.10", class)
			if err != nil {
				t.Fatal(err)
			}
			w.exec("UPDATE auth.users SET root_admin = false WHERE id = $1", u.ID)
			if _, err := w.issue(fresh); !errors.Is(err, auth.ErrKeyInvalid) {
				t.Fatalf("issuance after a root flag change: %v", err)
			}
			// A fresh request issues at the current version.
			now, err := w.auth(raw, "192.0.2.10", class)
			if err != nil {
				t.Fatal(err)
			}
			if av, err := w.issue(now); err != nil || av != stateOf(t, w.p, u.ID).authVersion {
				t.Fatalf("fresh issuance: %d %v", av, err)
			}
		})
	}
	// The creator check runs again under the lock.
	root := w.p.CreateUser("stalecreator", true)
	_, raw := w.create(w.sudo(root), auth.CreateKeyInput{Kind: auth.KeyApplication, Scopes: []string{string(permissions.AdminNodesRead)}})
	var allowed atomic.Bool
	allowed.Store(true)
	k, err := w.p.App.Auth.AuthenticateKey(ctx, auth.KeyRequest{Presented: raw, Client: testClient, Class: permissions.ClassApplication,
		CreatorAllowed: func(context.Context, auth.User) (bool, error) { return allowed.Load(), nil }})
	if err != nil {
		t.Fatal(err)
	}
	allowed.Store(false)
	if _, err := w.issue(k); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Fatalf("issuance after the creator lost admin.api_keys.manage: %v", err)
	}
	allowed.Store(true)
	if _, err := w.issue(k); err != nil {
		t.Fatal(err)
	}
}

// rv0084 finding 1, races in both orders for an account owner's and an
// application creator's demotion: either the issuance commits first and
// its token carries the old auth_version, which the demotion then moves
// past (the token dies at its next check), or the demotion commits first
// and nothing is issued.
func TestAttackLockForIssueKeyDemotionRace(t *testing.T) {
	w := newKeyWorld(t)
	for _, kind := range []auth.KeyKind{auth.KeyAccount, auth.KeyApplication} {
		in := auth.CreateKeyInput{Kind: kind, Description: "race"}
		class := permissions.ClassClient
		if kind == auth.KeyApplication {
			in.Scopes, class = []string{string(permissions.AdminNodesRead)}, permissions.ClassApplication
		}
		t.Run(string(kind)+"/issuance first", func(t *testing.T) {
			u := w.p.CreateUser("raceissue"+string(kind), true)
			_, raw := w.create(w.sudo(u), in)
			k, err := w.auth(raw, "192.0.2.10", class)
			if err != nil {
				t.Fatal(err)
			}
			demoted := make(chan error, 1)
			var paused atomic.Bool
			w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
				if point == auth.HookKeyIssueLocked && paused.CompareAndSwap(false, true) {
					go func() { demoted <- w.demote(u.ID, nil) }()
					w.p.WaitReadyOrBlocked(t, never) // the demotion waits for the issuance's user row
				}
			})
			av, err := w.issue(k)
			w.p.App.Auth.Hooks.Set(nil)
			if err != nil || !paused.Load() || av != k.AuthVersion {
				t.Fatalf("issuance: av %d, %v", av, err)
			}
			if err := paneltest.Outcome(t, demoted); err != nil {
				t.Fatal(err)
			}
			if now := stateOf(t, w.p, u.ID).authVersion; now <= av {
				t.Fatalf("the token's av %d survives the demotion (user av %d)", av, now)
			}
		})
		t.Run(string(kind)+"/demotion first", func(t *testing.T) {
			u := w.p.CreateUser("racedemote"+string(kind), true)
			_, raw := w.create(w.sudo(u), in)
			k, err := w.auth(raw, "192.0.2.10", class)
			if err != nil {
				t.Fatal(err)
			}
			issued := make(chan error, 1)
			if err := w.demote(u.ID, func() {
				go func() { _, err := w.issue(k); issued <- err }()
				w.p.WaitReadyOrBlocked(t, never) // the issuance waits for the demotion's user row
			}); err != nil {
				t.Fatal(err)
			}
			if err := paneltest.Outcome(t, issued); !errors.Is(err, auth.ErrKeyInvalid) {
				t.Fatalf("issuance after a concurrent demotion: %v", err)
			}
		})
	}
}

// concurrently runs n calls of run at once and returns their errors.
func concurrently(n int, run func(int) error) []error {
	start := make(chan struct{})
	out := make(chan error, n)
	for i := range n {
		go func() { <-start; out <- run(i) }()
	}
	close(start)
	results := make([]error, n)
	for i := range n {
		results[i] = <-out
	}
	return results
}

// count returns the nil results; any error other than want fails.
func count(t *testing.T, results []error, want func(error) bool) int {
	t.Helper()
	ok := 0
	for _, err := range results {
		switch {
		case err == nil:
			ok++
		case !want(err):
			t.Fatal(err)
		}
	}
	return ok
}

// The D56 limits and the D19 per-key limit under concurrency (S-11, S-09;
// the rv0084 review probes): 32 parallel creations of one user admit
// exactly 25, two creators racing for the last application key of the
// instance admit one, 32 parallel requests of a key limited to 3 admit 3.
func TestAttackApiKeyConcurrentLimits(t *testing.T) {
	w := newKeyWorld(t)
	ctx := context.Background()
	isLimit := func(err error) bool { return errors.Is(err, auth.ErrKeyLimit) }

	u := w.p.CreateUser("concurrentcount", false)
	s := w.sudo(u)
	if n := count(t, concurrently(32, func(int) error {
		_, _, err := w.p.App.Auth.CreateKey(ctx, s, auth.CreateKeyInput{Kind: auth.KeyAccount})
		return err
	}), isLimit); n != auth.AccountKeysPerUser {
		t.Fatalf("created %d account keys, want %d", n, auth.AccountKeysPerUser)
	}

	seed := w.p.CreateUser("concurrentseed", true)
	w.exec(`INSERT INTO auth.api_keys (id, kind, user_id, prefix, key_sha256, description, scopes, created_at)
		SELECT 'key_' || lpad(to_char(g, 'FM9999999999'), 26, '0'), 'application', $1,
		       translate(lpad(to_char(g, 'FM99999999'), 8, 'a'), '0189', 'wxyz'), sha256(int8send(g)), 'bulk', ARRAY['admin.nodes.read'], now()
		FROM generate_series(1, $2::int) g`, seed.ID, auth.ApplicationKeysPerInstance-1)
	a, b := w.p.CreateUser("concurrenta", true), w.p.CreateUser("concurrentb", true)
	sessions := []auth.Session{w.sudo(a), w.sudo(b)}
	if n := count(t, concurrently(2, func(i int) error {
		_, _, err := w.p.App.Auth.CreateKey(ctx, sessions[i], auth.CreateKeyInput{Kind: auth.KeyApplication, Scopes: []string{string(permissions.AdminNodesRead)}})
		return err
	}), isLimit); n != 1 {
		t.Fatalf("created %d application keys beyond %d, want 1", n, auth.ApplicationKeysPerInstance-1)
	}

	w.p.App.Auth.SetKeyRates(func(context.Context) (auth.KeyRates, error) { return auth.KeyRates{Client: 3, Application: 3}, nil })
	r := w.p.CreateUser("concurrentrate", false)
	_, raw := w.create(w.sudo(r), auth.CreateKeyInput{})
	if n := count(t, concurrently(32, func(int) error {
		_, err := w.p.App.Auth.AuthenticateKey(ctx, auth.KeyRequest{Presented: raw, Client: testClient, Class: permissions.ClassClient})
		return err
	}), func(err error) bool { return problemCode(err) == apierrors.RateLimited }); n != 3 {
		t.Fatalf("admitted %d requests, want 3", n)
	}
}
