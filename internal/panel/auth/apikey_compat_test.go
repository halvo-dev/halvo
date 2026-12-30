package auth_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0016 D5 to D7 (TASK-0614): keys in the format of another panel, their
// format, storage, lookup, limits and scopes, and that no key works on both
// APIs (T-A06).

type compatCase struct {
	prefix string
	kind   auth.KeyKind
	format auth.KeyFormat
}

var compatCases = []compatCase{
	{"ptlc_", auth.KeyAccount, auth.FormatPterodactyl},
	{"ptla_", auth.KeyApplication, auth.FormatPterodactyl},
	{"pacc_", auth.KeyAccount, auth.FormatPelican},
	{"papp_", auth.KeyApplication, auth.FormatPelican},
}

func (c compatCase) class() permissions.RouteClass {
	if c.kind == auth.KeyApplication {
		return permissions.ClassApplication
	}
	return permissions.ClassClient
}

func (c compatCase) input(description string) auth.CreateKeyInput {
	in := auth.CreateKeyInput{Kind: c.kind, Format: c.format, Description: description, Client: testClient}
	if c.kind == auth.KeyApplication {
		in.Scopes = []string{string(permissions.AdminNodesRead)}
	}
	return in
}

// compatPattern is the pattern of the contract (ApiKeyCreated.key).
var compatPattern = regexp.MustCompile(`^(ptlc|ptla|pacc|papp)_[A-Za-z0-9]{43}$`)

func (w *keyWorld) compatAuth(key secret.Secret, ip string, class permissions.RouteClass) (auth.APIKey, error) {
	w.t.Helper()
	return w.p.App.Auth.AuthenticateCompatKey(context.Background(), auth.KeyRequest{Presented: key, Client: clientAt(ip), Class: class})
}

// Task: TASK-0614 AC-02
func TestCompatKeyFormat(t *testing.T) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	used := map[rune]bool{}
	seen := map[string]bool{}
	for _, c := range compatCases {
		for range 100 {
			key, parsed := auth.NewCompatKey(c.kind, c.format)
			raw := key.Reveal()
			if !compatPattern.MatchString(raw) || len(raw) != 48 || !strings.HasPrefix(raw, c.prefix) {
				t.Fatalf("%s %s key %q", c.format, c.kind, raw)
			}
			want := auth.ParsedKey{Kind: c.kind, Format: c.format, Identifier: raw[:16], Prefix: raw[5:13], Hash: sha256.Sum256([]byte(raw))}
			if back, ok := auth.ParseCompatKey(key); !ok || back != want || parsed != want {
				t.Fatalf("parse %q: %+v %v, drawn as %+v", raw, back, ok, parsed)
			}
			if _, ok := auth.ParseKey(key); ok {
				t.Fatalf("%q parsed as a native key", raw)
			}
			if seen[raw[:16]] {
				t.Fatal("an identifier repeated")
			}
			seen[raw[:16]] = true
			for _, r := range raw[5:] {
				used[r] = true
			}
		}
	}
	// 17200 characters: each of the 62 is missing with a chance below 1e-119.
	for _, r := range alphabet {
		if !used[r] {
			t.Errorf("no key has the character %q", r)
		}
	}

	native, _ := auth.NewKey(auth.KeyAccount)
	key, _ := auth.NewCompatKey(auth.KeyAccount, auth.FormatPterodactyl)
	raw := key.Reveal()
	for name, bad := range map[string]string{
		"empty": "", "prefix only": "ptlc_", "short": raw[:47], "long": raw + "a", "unknown prefix": "ptlx_" + raw[5:],
		"upper-case prefix": "PTLC_" + raw[5:], "underscore": raw[:20] + "_" + raw[21:], "hyphen": raw[:20] + "-" + raw[21:],
		"space at the end": raw[:47] + " ", "NUL": raw[:47] + "\x00", "unicode": raw[:46] + "é", "native": native.Reveal(),
	} {
		if got, ok := auth.ParseCompatKey(secret.New(bad)); ok || got != (auth.ParsedKey{}) {
			t.Errorf("%s: %q parsed", name, bad)
		}
	}
}

// Only the SHA-256 and the identifier are stored. The secret is in no row, no
// event and no log line, and the lookup goes by the identifier: a forged
// secret with the same identifier is refused like an unknown one.
//
// Task: TASK-0614 AC-02
func TestAttackCompatKeyStorage(t *testing.T) {
	w := newKeyWorld(t)
	root := w.p.CreateUser("compatstore", true)
	sess := w.sudo(root)
	for _, c := range compatCases {
		info, key := w.create(sess, c.input("storage "+c.prefix))
		raw := key.Reveal()
		if info.Format != c.format || info.Kind != c.kind || info.Identifier != raw[:16] || info.Prefix != raw[5:13] {
			t.Fatalf("created %+v for %s", info, raw[:16])
		}
		var stored []byte
		var format, identifier, prefix string
		if err := w.p.Pool.QueryRow(t.Context(), "SELECT key_sha256, format, identifier, prefix FROM auth.api_keys WHERE id = $1", info.ID).Scan(&stored, &format, &identifier, &prefix); err != nil {
			t.Fatal(err)
		}
		if h := sha256.Sum256([]byte(raw)); string(stored) != string(h[:]) || format != string(c.format) || identifier != raw[:16] || prefix != raw[5:13] {
			t.Fatalf("stored %s %s %s", format, identifier, prefix)
		}
		var leaks int
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM (
			SELECT row_to_json(e)::text AS j FROM authfake.events e
			UNION ALL SELECT row_to_json(k)::text FROM auth.api_keys k
			UNION ALL SELECT row_to_json(a)::text FROM activity.events a) x WHERE strpos(x.j, $1) > 0`, raw[16:]).Scan(&leaks); err != nil || leaks != 0 {
			t.Fatalf("%d rows hold the secret of %s (%v)", leaks, identifier, err)
		}

		got, err := w.compatAuth(key, "192.0.2.10", c.class())
		if err != nil || got.ID != info.ID || got.Kind != c.kind || got.Format != c.format || got.User.ID != root.ID {
			t.Fatalf("%s: %+v %v", identifier, got, err)
		}
		forged := secret.New(raw[:16] + strings.Repeat("a", 32))
		if _, err := w.compatAuth(forged, "192.0.2.10", c.class()); !errors.Is(err, auth.ErrKeyInvalid) {
			t.Fatalf("a forged secret with the identifier %s: %v", identifier, err)
		}
		if logs := w.p.Logs.String(); strings.Contains(logs, raw[16:]) || strings.Contains(logs, raw) {
			t.Fatal("a log line holds the secret")
		}
		list, err := w.p.App.Auth.ListKeys(t.Context(), sess, c.kind, "", 100)
		if err != nil || !slices.ContainsFunc(list, func(k auth.KeyInfo) bool {
			return k.ID == info.ID && k.Format == c.format && k.Identifier == identifier && k.Prefix == prefix && k.LastUsedAt != nil
		}) {
			t.Fatalf("the list lacks %s: %+v %v", identifier, list, err)
		}
	}
	if n := len(w.rec.Events(t, activity.AccountApiKeyCreate)) + len(w.rec.Events(t, activity.AdminApiKeyCreate)); n != len(compatCases) {
		t.Fatalf("%d creation events", n)
	}

	// A native key is listed with its first 16 characters, too.
	info, key := w.create(sess, auth.CreateKeyInput{Description: "native"})
	if info.Format != auth.FormatHalvo || info.Identifier != key.Reveal()[:16] {
		t.Fatalf("a native key %+v", info)
	}
	list, err := w.p.App.Auth.ListKeys(t.Context(), sess, auth.KeyAccount, "", 100)
	if err != nil || !slices.ContainsFunc(list, func(k auth.KeyInfo) bool {
		return k.ID == info.ID && k.Format == auth.FormatHalvo && k.Identifier == info.Identifier
	}) {
		t.Fatalf("the list lacks the native key: %+v %v", list, err)
	}
}

// No key works on both sides, not even when the public part of a native key
// is that of another key.
//
// Task: TASK-0614 negative case 1 (T-A06)
func TestAttackCompatKeySeparation(t *testing.T) {
	w := newKeyWorld(t)
	root := w.p.CreateUser("compatsplit", true)
	sess := w.sudo(root)
	native, nativeParsed := auth.NewKey(auth.KeyAccount)
	auth.SetCompatKeySource(w.p.App.Auth, func(kind auth.KeyKind, format auth.KeyFormat) (secret.Secret, auth.ParsedKey) {
		drawn, _ := auth.NewCompatKey(kind, format)
		k := secret.New(drawn.Reveal()[:5] + nativeParsed.Prefix + drawn.Reveal()[13:])
		parsed, _ := auth.ParseCompatKey(k)
		return k, parsed
	})
	info, key := w.create(sess, auth.CreateKeyInput{Format: auth.FormatPterodactyl, Description: "same prefix"})
	auth.SetCompatKeySource(w.p.App.Auth, nil)
	if info.Prefix != nativeParsed.Prefix {
		t.Fatalf("prefix %s, want %s", info.Prefix, nativeParsed.Prefix)
	}
	if _, err := w.auth(native, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Fatalf("a native key with the prefix of another key: %v", err)
	}
	// Even with its own hash in the row of the other format it opens nothing.
	hash := sha256.Sum256([]byte(native.Reveal()))
	w.exec("UPDATE auth.api_keys SET key_sha256 = $2 WHERE id = $1", info.ID, hash[:])
	if _, err := w.auth(native, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Fatalf("a native key matched the row of another format: %v", err)
	}
	if _, err := w.auth(key, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Fatalf("a key of another format on the native API: %v", err)
	}

	for _, c := range compatCases {
		_, key := w.create(sess, c.input("separate"))
		if _, err := w.auth(key, "192.0.2.10", c.class()); !errors.Is(err, auth.ErrKeyInvalid) || problemCode(err) != apierrors.TokenInvalid {
			t.Errorf("a %s key on the native API: %v", c.prefix, err)
		}
		// The kinds stay apart as well (D6).
		other := permissions.ClassApplication
		if c.kind == auth.KeyApplication {
			other = permissions.ClassClient
		}
		if _, err := w.compatAuth(key, "192.0.2.10", other); !errors.Is(err, auth.ErrKeyNotAllowed) {
			t.Errorf("a %s key on the other API: %v", c.prefix, err)
		}
		if _, err := w.compatAuth(key, "192.0.2.10", ""); !errors.Is(err, auth.ErrKeyNotAllowed) {
			t.Errorf("a %s key on a route without a class: %v", c.prefix, err)
		}
		// The prefix is part of the secret: the same characters under another
		// prefix are another key.
		for _, o := range compatCases {
			if o != c {
				if _, err := w.compatAuth(secret.New(o.prefix+key.Reveal()[5:]), "192.0.2.10", o.class()); !errors.Is(err, auth.ErrKeyInvalid) {
					t.Errorf("%s turned into %s: %v", c.prefix, o.prefix, err)
				}
			}
		}
	}
	_, native = w.create(sess, auth.CreateKeyInput{Description: "native"})
	if _, err := w.compatAuth(native, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Fatalf("a native key on the compatibility API: %v", err)
	}
}

// Every refused secret takes the same path: one lookup, whether its length, its
// alphabet, its identifier or only its secret part is wrong.
//
// Task: TASK-0614 negative case 2
func TestAttackCompatKeyRefusalPath(t *testing.T) {
	w := newKeyWorld(t)
	u := w.p.CreateUser("compatpath", false)
	_, key := w.create(w.sudo(u), auth.CreateKeyInput{Format: auth.FormatPelican, Description: "path"})
	raw := key.Reveal()
	var queries []string
	pool := w.p.TracedPool(func(sql string) { queries = append(queries, sql) })
	svc, err := auth.NewService(pool, w.p.Clock, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	unknown, _ := auth.NewCompatKey(auth.KeyAccount, auth.FormatPelican)
	for name, presented := range map[string]string{
		"wrong length":           raw[:47],
		"wrong alphabet":         raw[:30] + "-" + raw[31:],
		"unknown identifier":     unknown.Reveal(),
		"wrong secret":           raw[:16] + strings.Repeat("a", 32),
		"wrong last character":   raw[:47] + string("ab"[strings.Count(raw[47:], "a")]),
		"another panel's prefix": "ptlc_" + raw[5:],
	} {
		queries = nil
		_, err := svc.AuthenticateCompatKey(t.Context(), auth.KeyRequest{Presented: secret.New(presented), Client: clientAt("192.0.2.10"), Class: permissions.ClassClient})
		if err != auth.ErrKeyInvalid { //nolint:errorlint // the same value for every refusal, not only the same kind
			t.Errorf("%s: %v", name, err)
		}
		if len(queries) != 1 || !strings.Contains(queries[0], "CompatApiKeyByIdentifier") {
			t.Errorf("%s: queries %q, want the one lookup", name, queries)
		}
	}
	if _, err := svc.AuthenticateCompatKey(t.Context(), auth.KeyRequest{Presented: key, Client: clientAt("192.0.2.10"), Class: permissions.ClassClient}); err != nil {
		t.Fatal(err)
	}
}

// The rules of every key hold for the other formats: allowlist, expiry,
// suspension, the password binding, the creator's permission and the limit per
// key.
//
// Task: TASK-0614 AC-02
func TestAttackCompatKeyRules(t *testing.T) {
	w := newKeyWorld(t)
	u := w.p.CreateUser("compatrules", false)
	sess := w.sudo(u)
	exp := w.p.Clock.Now().Add(time.Hour)
	_, limited := w.create(sess, auth.CreateKeyInput{Format: auth.FormatPelican, Description: "limited", AllowedIPs: []string{"192.0.2.0/24"}, ExpiresAt: &exp})
	if _, err := w.compatAuth(limited, "198.51.100.1", permissions.ClassClient); !errors.Is(err, auth.ErrKeyIPDenied) {
		t.Fatalf("an address outside the list: %v", err)
	}
	if _, err := w.compatAuth(limited, "192.0.2.10", permissions.ClassClient); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(time.Hour)
	if _, err := w.compatAuth(limited, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Fatalf("an expired key: %v", err)
	}

	sess = w.sudo(u)
	_, key := w.create(sess, auth.CreateKeyInput{Format: auth.FormatPterodactyl, Description: "rules"})
	w.p.App.Auth.SetKeyRates(func(context.Context) (auth.KeyRates, error) { return auth.KeyRates{Client: 2, Application: 2}, nil })
	for range 2 {
		if _, err := w.compatAuth(key, "192.0.2.10", permissions.ClassClient); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.compatAuth(key, "192.0.2.10", permissions.ClassClient); problemCode(err) != apierrors.RateLimited {
		t.Fatalf("over the limit per key: %v", err)
	}
	w.p.App.Auth.SetKeyRates(nil)
	w.exec("UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1", u.ID)
	if _, err := w.compatAuth(key, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrAccountSuspended) {
		t.Fatalf("a suspended user: %v", err)
	}
	w.exec("UPDATE auth.users SET suspended_at = NULL, suspended_by = NULL, password_hash = password_hash || 'x' WHERE id = $1", u.ID)
	if _, err := w.compatAuth(key, "192.0.2.10", permissions.ClassClient); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Fatalf("a changed password: %v", err)
	}

	root := w.p.CreateUser("compatrulesroot", true)
	_, app := w.create(w.sudo(root), compatCases[1].input("creator"))
	_, err := w.p.App.Auth.AuthenticateCompatKey(t.Context(), auth.KeyRequest{
		Presented: app, Client: clientAt("192.0.2.10"), Class: permissions.ClassApplication,
		CreatorAllowed: func(context.Context, auth.User) (bool, error) { return false, nil },
	})
	if !errors.Is(err, auth.ErrKeyInvalid) {
		t.Fatalf("a creator without admin.api_keys.manage: %v", err)
	}
}

// The 25 keys count over all formats, and a key needs a session in sudo mode.
//
// Task: TASK-0614 AC-03
func TestCompatKeyLimitAndSudo(t *testing.T) {
	w := newKeyWorld(t)
	root := w.p.CreateUser("compatlimit", true)
	sess := w.sudo(root)
	formats := []auth.KeyFormat{auth.FormatHalvo, auth.FormatPterodactyl, auth.FormatPelican}
	for kind, limit := range map[auth.KeyKind]int{auth.KeyAccount: auth.AccountKeysPerUser, auth.KeyApplication: auth.ApplicationKeysPerCreator} {
		if limit != 25 {
			t.Fatalf("%d %s keys", limit, kind)
		}
		for i := range limit {
			w.create(sess, compatCase{kind: kind, format: formats[i%len(formats)]}.input("k"))
		}
		for _, format := range formats {
			if _, _, err := w.p.App.Auth.CreateKey(t.Context(), sess, compatCase{kind: kind, format: format}.input("26th")); !errors.Is(err, auth.ErrKeyLimit) {
				t.Errorf("26th %s key in the format %s: %v", kind, format, err)
			}
		}
	}

	other := w.p.CreateUser("compatsudo", true)
	plain := mustAuthenticate(t, w.p, loginAs(t, w.p, other, false).Token)
	for _, c := range compatCases {
		if _, _, err := w.p.App.Auth.CreateKey(t.Context(), plain, c.input("no sudo")); !errors.Is(err, auth.ErrSudoRequired) {
			t.Errorf("a %s key without sudo mode: %v", c.prefix, err)
		}
		if _, _, err := w.p.App.Auth.CreateKey(t.Context(), auth.Session{}, c.input("no session")); !errors.Is(err, auth.ErrUnauthorized) {
			t.Errorf("a %s key without a session: %v", c.prefix, err)
		}
	}
}

// The last free key is created once, however many are asked for at the same
// time and in whatever formats (S-11).
//
// Task: TASK-0614 AC-03
func TestAttackCompatKeyLimitConcurrently(t *testing.T) {
	w := newKeyWorld(t)
	sess := w.sudo(w.p.CreateUser("compatrace", true))
	formats := []auth.KeyFormat{auth.FormatHalvo, auth.FormatPterodactyl, auth.FormatPelican}
	for kind, limit := range map[auth.KeyKind]int{auth.KeyAccount: auth.AccountKeysPerUser, auth.KeyApplication: auth.ApplicationKeysPerCreator} {
		for i := range limit - 1 {
			w.create(sess, compatCase{kind: kind, format: formats[i%len(formats)]}.input("k"))
		}
		errs := make([]error, 6)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				_, _, errs[i] = w.p.App.Auth.CreateKey(t.Context(), sess, compatCase{kind: kind, format: formats[i%len(formats)]}.input("race"))
			})
		}
		wg.Wait()
		created := 0
		for _, err := range errs {
			if err == nil {
				created++
			} else if !errors.Is(err, auth.ErrKeyLimit) {
				t.Errorf("%s: %v", kind, err)
			}
		}
		if created != 1 {
			t.Errorf("%s: %d keys created for one free place", kind, created)
		}
	}
}

// The identifier is unique: a drawn one that is taken is drawn again.
//
// Task: TASK-0614 AC-02
func TestCompatKeyIdentifierCollision(t *testing.T) {
	w := newKeyWorld(t)
	sess := w.sudo(w.p.CreateUser("compatcollide", false))
	in := auth.CreateKeyInput{Format: auth.FormatPterodactyl, Description: "collide"}
	first, firstKey := w.create(sess, in)
	var draws atomic.Int32
	auth.SetCompatKeySource(w.p.App.Auth, func(kind auth.KeyKind, format auth.KeyFormat) (secret.Secret, auth.ParsedKey) {
		k, parsed := auth.NewCompatKey(kind, format)
		if draws.Add(1) == 1 {
			k = secret.New(first.Identifier + k.Reveal()[16:])
			parsed, _ = auth.ParseCompatKey(k)
		}
		return k, parsed
	})
	second, key := w.create(sess, in)
	auth.SetCompatKeySource(w.p.App.Auth, nil)
	if draws.Load() != 2 || second.Identifier == first.Identifier {
		t.Fatalf("%d draws, identifiers %s %s", draws.Load(), first.Identifier, second.Identifier)
	}
	for id, k := range map[string]secret.Secret{first.ID: firstKey, second.ID: key} {
		if got, err := w.compatAuth(k, "192.0.2.10", permissions.ClassClient); err != nil || got.ID != id {
			t.Fatalf("%s: %+v %v", id, got, err)
		}
	}
}

// Every level of the resource matrix gives exactly its native scopes; a scope
// that no resource of the panel gives is refused, and so is one without what
// it needs.
//
// Task: TASK-0614 AC-04
func TestCompatKeyScopes(t *testing.T) {
	now := time.Now()
	validate := func(format auth.KeyFormat, kind auth.KeyKind, scopes []string) ([]string, error) {
		got, _, err := auth.ValidateKeyInput(auth.CreateKeyInput{Kind: kind, Format: format, Scopes: scopes}, now)
		return got, err
	}
	refusedAt := func(err error) []string {
		var pe *problem.Error
		if !errors.As(err, &pe) || pe.Code != apierrors.ValidationFailed {
			return nil
		}
		var out []string
		for _, f := range pe.Fields {
			out = append(out, f.Pointer)
		}
		return out
	}
	keys := func(list ...[]permissions.Permission) []string {
		var out []string
		for _, p := range slices.Concat(list...) {
			out = append(out, string(p))
		}
		return out
	}
	rows := map[auth.KeyFormat]int{}
	for _, r := range compat.Resources() {
		for format, has := range map[auth.KeyFormat]bool{auth.FormatPterodactyl: len(r.Pterodactyl) > 0, auth.FormatPelican: r.Pelican != ""} {
			levels := [][]string{keys(r.Needs, r.Read, r.Write)}
			if len(r.Read) > 0 {
				levels = append(levels, keys(r.Read))
			}
			for _, scopes := range levels {
				got, err := validate(format, auth.KeyApplication, scopes)
				if has && (err != nil || !slices.Equal(got, scopes)) {
					t.Errorf("%s, %v%s: %v %v, want %v", format, r.Pterodactyl, r.Pelican, got, err, scopes)
				}
			}
			if has {
				rows[format]++
			}
		}
	}
	if rows[auth.FormatPterodactyl] != 6 || rows[auth.FormatPelican] != 10 {
		t.Fatalf("resources per panel: %v", rows)
	}

	read, databases := string(permissions.AdminServersRead), string(permissions.AdminServersDatabases)
	for name, c := range map[string]struct {
		format auth.KeyFormat
		scopes []string
		want   []string
	}{
		"databases without the servers":    {auth.FormatPterodactyl, []string{databases}, []string{"/scopes/0"}},
		"databases with another resource":  {auth.FormatPelican, []string{string(permissions.AdminUsersRead), databases}, []string{"/scopes/1"}},
		"databases with the servers":       {auth.FormatPelican, []string{databases, read}, nil},
		"write without read":               {auth.FormatPterodactyl, []string{string(permissions.AdminUsersManage)}, nil},
		"a part of the write level":        {auth.FormatPelican, []string{string(permissions.AdminServersCreate), string(permissions.AdminServersDelete)}, nil},
		"mounts in the older panel":        {auth.FormatPterodactyl, []string{read, string(permissions.AdminMountsRead)}, []string{"/scopes/1"}},
		"mounts in the newer panel":        {auth.FormatPelican, []string{string(permissions.AdminMountsRead)}, nil},
		"a permission of no resource":      {auth.FormatPelican, []string{string(permissions.AdminSettingsManage)}, []string{"/scopes/0"}},
		"limits of zero":                   {auth.FormatPterodactyl, []string{read, string(permissions.AdminServersUnlimited)}, []string{"/scopes/1"}},
		"the same permission, native":      {auth.FormatHalvo, []string{string(permissions.AdminSettingsManage)}, nil},
		"databases alone, native":          {auth.FormatHalvo, []string{databases}, nil},
		"an unknown permission is not two": {auth.FormatPelican, []string{"admin.nothing"}, []string{"/scopes/0"}},
	} {
		got, err := validate(c.format, auth.KeyApplication, c.scopes)
		if refused := refusedAt(err); (err == nil) != (c.want == nil) || !slices.Equal(refused, c.want) || (err == nil && !slices.Equal(got, c.scopes)) {
			t.Errorf("%s: %v %v, refused at %v, want %v", name, got, err, refused, c.want)
		}
	}
	// An account key has server permissions in every format, or all of them.
	for _, format := range []auth.KeyFormat{"", auth.FormatHalvo, auth.FormatPterodactyl, auth.FormatPelican} {
		if got, err := validate(format, auth.KeyAccount, []string{string(permissions.ServerFilesRead)}); err != nil || len(got) != 1 {
			t.Errorf("%q account key: %v %v", format, got, err)
		}
		if got, err := validate(format, auth.KeyAccount, nil); err != nil || got != nil {
			t.Errorf("%q account key without scopes: %v %v", format, got, err)
		}
	}
	for _, format := range []auth.KeyFormat{"wings", "Halvo", "pterodactyl ", "\x00"} {
		if _, err := validate(format, auth.KeyAccount, nil); !slices.Equal(refusedAt(err), []string{"/format"}) {
			t.Errorf("format %q: %v", format, err)
		}
	}
}

// A ticket stands for a key of another panel (SPEC-0016 D29): the key behind
// it goes through the same checks as one that is presented, at the time and
// from the address of the ticket.
//
// Task: TASK-0530 AC-02
func TestAttackCompatKeyBehindATicket(t *testing.T) {
	w := newKeyWorld(t)
	u, other := w.p.CreateUser("compatticket", false), w.p.CreateUser("compatticketother", false)
	admit := func(keyID, userID, ip string) (auth.APIKey, error) {
		t.Helper()
		return w.p.App.Auth.AdmitCompatKey(t.Context(), keyID, userID, auth.KeyRequest{Client: clientAt(ip), Class: permissions.ClassClient})
	}
	sess := w.sudo(u)
	exp := w.p.Clock.Now().Add(time.Hour)
	info, key := w.create(sess, auth.CreateKeyInput{
		Format: auth.FormatPelican, Description: "ticket", AllowedIPs: []string{"192.0.2.0/24"}, ExpiresAt: &exp, Scopes: []string{string(permissions.ServerConsoleRead)},
	})
	presented, err := w.compatAuth(key, "192.0.2.10", permissions.ClassClient)
	if err != nil {
		t.Fatal(err)
	}
	got, err := admit(info.ID, u.ID, "192.0.2.10")
	if err != nil || got.ID != presented.ID || got.User != presented.User || got.Format != auth.FormatPelican || got.Kind != auth.KeyAccount ||
		got.AuthVersion != presented.AuthVersion || !slices.Equal(got.Scopes, presented.Scopes) {
		t.Fatalf("the key behind a ticket is %+v (%v), the presented one %+v", got, err, presented)
	}

	if _, err := admit(info.ID, u.ID, "198.51.100.1"); !errors.Is(err, auth.ErrKeyIPDenied) {
		t.Errorf("from an address outside the list: %v", err)
	}
	if n := len(w.rec.Events(t, activity.AuthApiKeyIpDenied)); n != 1 {
		t.Errorf("%d events of a refused address, want 1", n)
	}
	native, _ := w.create(sess, auth.CreateKeyInput{Description: "native"})
	application, _ := w.create(w.sudo(w.p.CreateUser("compatticketroot", true)), compatCases[1].input("application"))
	for name, c := range map[string]struct {
		keyID, userID string
		want          error
	}{
		"an unknown key":           {"key_00000000000000000000000000", u.ID, auth.ErrKeyInvalid},
		"the key of somebody else": {info.ID, other.ID, auth.ErrKeyInvalid},
		"a native key":             {native.ID, u.ID, auth.ErrKeyInvalid},
		"no key":                   {"", "", auth.ErrKeyInvalid},
		"an application key":       {application.ID, application.UserID, auth.ErrKeyNotAllowed},
	} {
		if _, err := admit(c.keyID, c.userID, "192.0.2.10"); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}

	w.p.App.Auth.SetKeyRates(func(context.Context) (auth.KeyRates, error) { return auth.KeyRates{Client: 1, Application: 1}, nil })
	if _, err := admit(info.ID, u.ID, "192.0.2.10"); problemCode(err) != apierrors.RateLimited {
		t.Errorf("over the limit per key: %v", err)
	}
	w.p.App.Auth.SetKeyRates(nil)
	w.exec("UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1", u.ID)
	if _, err := admit(info.ID, u.ID, "192.0.2.10"); !errors.Is(err, auth.ErrAccountSuspended) {
		t.Errorf("a suspended user: %v", err)
	}
	w.exec("UPDATE auth.users SET suspended_at = NULL, suspended_by = NULL WHERE id = $1", u.ID)
	w.p.Clock.Advance(time.Hour)
	if _, err := admit(info.ID, u.ID, "192.0.2.10"); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Errorf("an expired key: %v", err)
	}
	fresh, _ := w.create(w.sudo(u), auth.CreateKeyInput{Format: auth.FormatPterodactyl, Description: "password"})
	w.exec("UPDATE auth.users SET password_hash = password_hash || 'x' WHERE id = $1", u.ID)
	if _, err := admit(fresh.ID, u.ID, "192.0.2.10"); !errors.Is(err, auth.ErrKeyInvalid) {
		t.Errorf("a changed password: %v", err)
	}
}
