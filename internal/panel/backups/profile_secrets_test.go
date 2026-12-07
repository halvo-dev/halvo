package backups_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth/totp"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/secret"
)

// secretSeeds collects the plaintext of every seeded secret and every
// stored representation of it (hash, HMAC, envelope, ciphertext).
type secretSeeds struct {
	t      *testing.T
	w      *world
	plain  map[string][][]byte
	stored map[string][][]byte
}

func (s *secretSeeds) mark(category string, values ...[]byte) {
	s.t.Helper()
	for _, v := range values {
		if len(v) < 8 {
			s.t.Fatalf("%s: seeded value too short to scan (%d bytes)", category, len(v))
		}
		s.plain[category] = append(s.plain[category], v)
	}
}

// present reads the stored form of a category and fails when the seed did
// not reach the database.
func (s *secretSeeds) present(category, query string, args ...any) {
	s.t.Helper()
	rows, err := s.w.p.Pool.Query(s.t.Context(), query, args...)
	if err != nil {
		s.t.Fatalf("%s: %v", category, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		s.t.Fatalf("%s: %v", category, err)
	}
	if len(values) == 0 {
		s.t.Fatalf("%s: seed not stored", category)
	}
	for _, v := range values {
		if len(v) == 0 {
			s.t.Fatalf("%s: empty stored value", category)
		}
		s.stored[category] = append(s.stored[category], v)
	}
}

// forms are the encodings a leaked value could take in JSON text.
func forms(v []byte) [][]byte {
	sum := sha256.Sum256(v)
	out := [][]byte{v, []byte(hex.EncodeToString(v)), []byte(base64.StdEncoding.EncodeToString(v)), []byte(base64.RawStdEncoding.EncodeToString(v)),
		[]byte(base64.URLEncoding.EncodeToString(v)), []byte(base64.RawURLEncoding.EncodeToString(v)), []byte(hex.EncodeToString(sum[:])), []byte(base64.StdEncoding.EncodeToString(sum[:]))}
	if js, err := json.Marshal(string(v)); err == nil {
		out = append(out, bytes.Trim(js, `"`))
	}
	return out
}

func sessionCookie(res paneltest.Response) string {
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			return c.Value
		}
	}
	return ""
}

// SPEC-0006 D117, AC-64 (TASK-0415 review): a panel seeded through its
// real services with every secret category — password hash, TOTP seed,
// recovery codes, API key, session, S3 and gateway credentials, node token,
// secret settings, hidden variable value and recovery data — writes a
// profile that contains none of the plaintexts nor any stored hash, HMAC,
// envelope or ciphertext of them, while the ordinary settings, roles, eggs,
// schedules and users survive.
// AC: SPEC-0006 AC-64
// Task: TASK-0415 AC-02
func TestProfileNeverContainsSecrets(t *testing.T) {
	w := setup(t)
	priv := profileKey(t, w)
	ctx := t.Context()
	s := &secretSeeds{t: t, w: w, plain: map[string][][]byte{}, stored: map[string][][]byte{}}

	// Password hash and session.
	user := w.p.CreateUser("secretive", true)
	s.mark("password", []byte(user.Password))
	s.present("password", `SELECT password_hash::bytea FROM auth.users WHERE id=$1`, user.ID)
	cookie := w.p.SudoLogin(user)
	s.mark("session", []byte(cookie))
	s.present("session", `SELECT token_sha256 FROM auth.sessions WHERE user_id=$1`, user.ID)

	// TOTP seed and the recovery codes its enrollment issues.
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/setup", Cookie: cookie})
	if res.Status != http.StatusOK {
		t.Fatalf("totp setup: %d %s", res.Status, res.Body)
	}
	var setupBody struct {
		Secret string `json:"secret"`
	}
	res.JSON(t, &setupBody)
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(setupBody.Secret, "="))
	if err != nil {
		t.Fatal(err)
	}
	s.mark("totp", []byte(setupBody.Secret), seed)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/confirm", Cookie: cookie,
		Body: map[string]string{"code": totp.Code(seed, totp.Step(w.p.Clock.Now()))}})
	if res.Status != http.StatusOK {
		t.Fatalf("totp confirm: %d %s", res.Status, res.Body)
	}
	var confirmed struct {
		RecoveryCodes *openapi.RecoveryCodes `json:"recovery_codes"`
	}
	res.JSON(t, &confirmed)
	if c := sessionCookie(res); c != "" {
		cookie = c
		s.mark("session", []byte(c))
	}
	s.present("totp", `SELECT secret_envelope FROM auth.totp_factors WHERE user_id=$1`, user.ID)
	var codes []string
	if confirmed.RecoveryCodes != nil && confirmed.RecoveryCodes.Codes != nil {
		codes = *confirmed.RecoveryCodes.Codes
	}
	if len(codes) == 0 {
		err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
			issued, err := w.p.App.Auth.IssueRecoveryCodesIfNone(ctx, tx, user.ID)
			for _, c := range issued {
				codes = append(codes, c.Reveal())
			}
			return err
		})
		if err != nil || len(codes) == 0 {
			t.Fatalf("recovery codes %d: %v", len(codes), err)
		}
	}
	for _, c := range codes {
		s.mark("recovery codes", []byte(c))
	}
	s.present("recovery codes", `SELECT code_hmac FROM auth.recovery_codes WHERE user_id=$1`, user.ID)

	// API key.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: cookie,
		Body: map[string]any{"description": "profile scan"}})
	if res.Status != http.StatusCreated {
		t.Fatalf("api key: %d %s", res.Status, res.Body)
	}
	var key struct {
		Key string `json:"key"`
	}
	res.JSON(t, &key)
	s.mark("api key", []byte(key.Key))
	s.present("api key", `SELECT key_sha256 FROM auth.api_keys WHERE user_id=$1`, user.ID)

	// Node token.
	node, token := w.p.CreateNode("token-node")
	s.mark("node token", []byte(token.Reveal()))
	s.present("node token", `SELECT token_sha256 FROM infra.enrollment_tokens WHERE node_id=$1`, node)

	// S3 credentials.
	endpoint := "https://s3.example.test"
	s3Secret := "s3-secret-" + hex.EncodeToString([]byte("profile-scan-s3"))
	target, err := w.s.SaveTarget(ctx, w.subj, "", backups.TargetInput{Name: "s3", Kind: openapi.GatewayS3, GatewayURL: &endpoint,
		S3: &openapi.BackupTargetS3{Endpoint: endpoint, Bucket: "b", AccessKeyId: "AKIAPROFILESCAN", Region: "eu-1"}, Secret: secret.New(s3Secret)})
	if err != nil {
		t.Fatal(err)
	}
	s.mark("s3 credentials", []byte(s3Secret))
	s.present("s3 credentials", `SELECT s3_credentials FROM backups.targets WHERE id=$1`, target.Id)

	// Gateway credentials and recovery data of a repository; the
	// plaintexts are opened with the master key as the service sealed them.
	repo := w.repository(t)
	for _, part := range []struct {
		identity string
		sealed   []byte
	}{{"repository/" + repo.ID + "/server", repo.ServerKey}, {"repository/" + repo.ID + "/credential", repo.Credential}, {"repository/" + repo.ID + "/recovery", repo.RecoveryPending}} {
		plain, err := keys.Open(w.s.Master, part.identity, part.sealed)
		if err != nil {
			t.Fatalf("%s: %v", part.identity, err)
		}
		s.mark("gateway credentials", []byte(plain.Reveal()))
	}
	s.present("gateway credentials", `SELECT unnest(ARRAY[server_key,credential_password]) FROM backups.repositories WHERE id=$1`, repo.ID)
	s.present("recovery data", `SELECT unnest(ARRAY[recovery_key_wrapped,recovery_password_pending]) FROM backups.repositories WHERE id=$1 AND recovery_key_wrapped IS NOT NULL AND recovery_password_pending IS NOT NULL`, repo.ID)
	privBytes, err := priv.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	s.mark("recovery data", privBytes)

	// Secret settings through the settings API, and a plain value under a
	// secret key (a hypothetical bug) that must stay out as well.
	mailPassword := "mail-secret-" + hex.EncodeToString([]byte("profile-scan-mail"))
	res = w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: cookie,
		Body: map[string]any{"values": map[string]any{"mail.password": mailPassword, "activity.retention_days": 123}}})
	if res.Status != http.StatusOK {
		t.Fatalf("settings: %d %s", res.Status, res.Body)
	}
	s.mark("secret settings", []byte(mailPassword))
	s.present("secret settings", `SELECT ciphertext FROM platform.settings WHERE key='mail.password'`)
	turnstile := "turnstile-secret-" + hex.EncodeToString([]byte("profile-scan"))
	v, _ := json.Marshal(turnstile)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO platform.settings(key,value,updated_at) VALUES('auth.turnstile.secret_key',$1,now()) ON CONFLICT (key) DO UPDATE SET value=$1,ciphertext=NULL`, v); err != nil {
		t.Fatal(err)
	}
	s.mark("secret settings", []byte(turnstile))

	// An egg with a hidden variable and a server that sets it.
	egg, err := w.p.App.Eggs.Create(ctx, w.subj, paneltest.EggDefinition())
	if err != nil {
		t.Fatal(err)
	}
	hidden := "hidden-variable-" + hex.EncodeToString([]byte("profile-scan"))
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.cookie, Body: map[string]any{
		"name": "hidden srv", "node_id": w.node, "egg": "egg_id", "egg_id": egg.ID, "owner_id": user.ID,
		"limits":    map[string]int{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 2048},
		"variables": []any{map[string]any{"env_name": "SECRET_TOKEN", "value": hidden}},
	}})
	if res.Status != http.StatusCreated {
		t.Fatalf("server with hidden variable: %d %s", res.Status, res.Body)
	}
	s.mark("hidden variable", []byte(hidden))
	s.present("hidden variable", `SELECT v.value::bytea FROM servers.server_variables v JOIN eggs.eggs g ON g.id=v.egg_id
		WHERE v.env_name='SECRET_TOKEN' AND v.value=$1 AND EXISTS (SELECT 1 FROM jsonb_array_elements(g.definition->'variables') x
		WHERE x->>'env_name'='SECRET_TOKEN' AND x->>'user_access'='hidden')`, hidden)

	// Ordinary data that must survive: a role and a schedule.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/roles", Cookie: w.cookie,
		Body: map[string]any{"name": "Profile operators", "permissions": []string{"admin.servers.read"}, "nodes": map[string]any{"all": true, "node_ids": []string{}}}})
	if res.Status != http.StatusCreated {
		t.Fatalf("role: %d %s", res.Status, res.Body)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/schedules", Cookie: w.cookie,
		Body: map[string]any{"name": "Nightly profile scan", "cron": "0 3 * * *", "tasks": []any{map[string]any{"sequence": 1, "action": "command",
			"payload": map[string]string{"command": "say profile"}, "offset_seconds": 0, "continue_on_failure": false}}}})
	if res.Status != http.StatusCreated {
		t.Fatalf("schedule: %d %s", res.Status, res.Body)
	}

	for _, category := range []string{"password", "session", "totp", "recovery codes", "api key", "node token", "s3 credentials",
		"gateway credentials", "recovery data", "secret settings", "hidden variable"} {
		if len(s.plain[category]) == 0 || len(s.stored[category]) == 0 {
			t.Fatalf("%s: not seeded (%d plaintexts, %d stored forms)", category, len(s.plain[category]), len(s.stored[category]))
		}
	}
	// Beyond the seeded categories: every value of a secret-bearing column
	// anywhere in the database (signing keys, data keys, webhook secrets,
	// one-time tokens, …), matched by column name.
	rows, err := w.p.Pool.Query(ctx, `SELECT table_schema,table_name,column_name FROM information_schema.columns
		WHERE table_schema NOT IN ('pg_catalog','information_schema') AND data_type IN ('bytea','text')
		AND column_name ~ '(hash|hmac|sha256|digest|secret|token|password|ciphertext|envelope|credential|totp|private|seed|nonce|sealed|wrapped|server_key)'`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([3]string, error) {
		var c [3]string
		return c, r.Scan(&c[0], &c[1], &c[2])
	})
	if err != nil || len(columns) < 20 {
		t.Fatalf("columns %d: %v", len(columns), err)
	}
	for _, c := range columns {
		q := `SELECT ` + pgx.Identifier{c[2]}.Sanitize() + `::bytea FROM ` + pgx.Identifier{c[0], c[1]}.Sanitize() + ` WHERE ` + pgx.Identifier{c[2]}.Sanitize() + ` IS NOT NULL`
		rows, err := w.p.Pool.Query(ctx, q)
		if err != nil {
			t.Fatalf("%v: %v", c, err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			t.Fatal(err)
		}
		s.stored["column "+c[0]+"."+c[1]+"."+c[2]] = values
	}

	w.p.Clock.Advance(backups.ProfileMaxAge)
	writeProfiles(t, w)
	files := profileFiles(t, w.root)
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	data, err := os.ReadFile(filepath.Join(w.root, recovery.ProfileDir, files[0]))
	if err != nil {
		t.Fatal(err)
	}
	plain := openProfile(t, priv, data)
	for category, values := range s.plain {
		for _, v := range values {
			for _, f := range forms(v) {
				if bytes.Contains(plain, f) {
					t.Fatalf("profile contains a %s plaintext (%d bytes)", category, len(v))
				}
			}
		}
	}
	for category, values := range s.stored {
		for _, v := range values {
			for _, f := range forms(v) {
				if len(f) >= 12 && bytes.Contains(plain, f) {
					t.Fatalf("profile contains a stored %s value (%d bytes)", category, len(v))
				}
			}
		}
	}
	// The ordinary content survives (egg definitions and task payloads are
	// embedded JSON text, so their strings appear escaped).
	for _, want := range []string{`"username":"secretive"`, `"activity.retention_days"`, `"Profile operators"`, `\"Test egg\"`, `\"SECRET_TOKEN\"`, `"Nightly profile scan"`, `\"say profile\"`} {
		if !bytes.Contains(plain, []byte(want)) {
			t.Errorf("profile lacks ordinary content %s", want)
		}
	}
}
