package logredact_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/logredact"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The secrets of SPEC-0010 AC-11 (D34), embedded in untyped foreign errors.
const (
	leakDSN     = "Pg-s3cret-" + "Passw0rd"
	leakSMTP    = "smtp-hunter2-pass"
	leakOAuth   = "4/0AX4XfWh-oauth-code-value"
	leakQuery   = "tok_9f8e7d6c5b4a39281706"
	leakSetting = "turnstile-secret-0xDEADBEEF"
)

// foreignErrors are untyped errors as libraries produce them.
func foreignErrors() []error {
	plain := base64.StdEncoding.EncodeToString([]byte("\x00alice\x00" + leakSMTP))
	return []error{
		fmt.Errorf("failed to connect to `postgres://halvo:%s@db.internal:5432/halvo?sslmode=require`: dial error", leakDSN),
		fmt.Errorf("cannot parse `host=db user=halvo password=%s dbname=halvo`: invalid", leakDSN),
		fmt.Errorf("535 5.7.8 Authentication failed: AUTH PLAIN %s", plain),
		fmt.Errorf("smtp: server replied 535 for %s", plain),
		fmt.Errorf("oauth2: cannot fetch token: 400 Bad Request\nResponse: {\"error\":\"invalid_grant\"} for https://idp.example/callback?code=%s&state=xyz", leakOAuth),
		fmt.Errorf(`Get "https://hooks.example/notify?access_token=%s&x=1": context deadline exceeded`, leakQuery),
		fmt.Errorf(`provider said {"client_secret": "%s", "ok": false}`, leakSetting),
		fmt.Errorf("turnstile verify refused key %s", leakSetting),
		errors.New("Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlLXZhbHVl"),
		errors.New("unexpected token halvo_AbCdEfGhIjKlMnOpQrStUvWxYz012345"),
	}
}

var secrets = []string{leakDSN, leakSMTP, leakOAuth, leakQuery, leakSetting, "c2lnbmF0dXJlLXZhbHVl", "halvo_AbCdEfGhIjKlMnOpQrStUvWxYz012345"}

func TestRedactorScrubsForeignErrors(t *testing.T) {
	r := logredact.New()
	r.Add(secret.New(leakSetting)) // a secret setting value the store read
	var buf bytes.Buffer
	logger := slog.New(logredact.NewJSONHandler(&buf, nil, r))
	for _, err := range foreignErrors() {
		logger.Error("Request failed", "error", err.Error())
		logger.Error("Request failed: "+err.Error(), "cause", err)
		logger.With("ctx", err.Error()).WithGroup("g").Warn("grouped", "inner", err.Error())
	}
	logger.Info("struct", "payload", map[string]string{"url": "https://x.example/?token=" + leakQuery})
	logger.Info("named", "password", leakDSN, "token", leakQuery)
	out := buf.String()
	for _, s := range secrets {
		if strings.Contains(out, s) {
			t.Errorf("log contains %q", s)
		}
	}
	if !strings.Contains(out, logredact.Redacted) || !strings.Contains(out, "db.internal") || !strings.Contains(out, "invalid_grant") {
		t.Fatalf("redaction removed the context too:\n%s", out)
	}
}

// Ordinary text survives: hashes, IDs, short values and plain URLs.
func TestRedactorKeepsOrdinaryText(t *testing.T) {
	r := logredact.New()
	r.Add(secret.New("short")) // below MinKnownSecret: ignored
	for _, s := range []string{
		"node node_01hx3y4z5a6b7c8d9e0f1g2h3j settings delivered",
		"sha256 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"GET https://panel.example/api/application/servers?limit=100&cursor=abc",
		"the short value",
		"key app.debug changed",
	} {
		if got := r.String(s); got != s {
			t.Errorf("%q → %q", s, got)
		}
	}
}

// The API keys in the format of another panel are redacted wherever they stand,
// and nothing that is shorter, longer or has another sign in it.
//
// Task: TASK-0543 AC-02, TASK-0614
func TestRedactorCompatKeys(t *testing.T) {
	r := logredact.New()
	const random = "Ab1Cd2Ef3Gh4Ij5Kl6Mn7Op8Qr9St0Uv1Wx2Yz3aBcD" // 43
	for _, prefix := range []string{"ptlc_", "ptla_", "pacc_", "papp_"} {
		key := prefix + random
		for text, want := range map[string]string{
			key:                                "[redacted]",
			"unknown key " + key + ", refused": "unknown key [redacted], refused",
			`{"msg":"keys:\n` + key + `\n"}`:   `{"msg":"keys:\n[redacted]\n"}`,
			"/a?x=1%20" + key + "&y=2":         "/a?x=1%20[redacted]&y=2",
		} {
			if got := r.String(text); got != want {
				t.Errorf("%q → %q, want %q", text, got, want)
			}
		}
		for _, text := range []string{prefix, prefix + "compat", key[:len(key)-1], key + "E", key[:20] + "-" + key[21:], strings.ToUpper(prefix) + random, "pt_" + random} {
			if got := r.String(text); got != text {
				t.Errorf("%q → %q", text, got)
			}
		}
	}
}

// rv0093 F7: credential keys with a prefix or suffix are redacted too.
func TestRedactorPrefixedKeys(t *testing.T) {
	r := logredact.New()
	for _, s := range []string{
		"smtp_password=opaque-value-1 host=x",
		"db_password: opaque-value-1",
		"PGPASSWORD=opaque-value-1 psql",
		"client_token=opaque-value-1&x=1",
		"webhook_secret='opaque-value-1'",
		"X_API_KEY=opaque-value-1",
	} {
		if got := r.String(s); strings.Contains(got, "opaque-value-1") {
			t.Errorf("%q → %q", s, got)
		}
	}
}

// rv0093 F6: a pinned secret (the database password, the environment's
// secret settings) survives any number of later known secrets; added ones
// are evicted oldest first.
func TestRedactorPinnedSecretsAreNeverEvicted(t *testing.T) {
	r := logredact.New()
	pinned, first := "pinned-db-value-0001", "added-first-value-01"
	r.Pin(secret.New(pinned))
	r.Add(secret.New(first))
	for i := range logredact.MaxKnownSecrets + 10 {
		r.Add(secret.New(fmt.Sprintf("rotated-value-%06d", i)))
	}
	msg := `FATAL: authentication failed for "` + pinned + `" and "` + first + `"`
	got := r.String(msg)
	if strings.Contains(got, pinned) {
		t.Fatalf("the pinned secret was evicted: %s", got)
	}
	if !strings.Contains(got, first) {
		t.Fatal("added values are not bounded")
	}
	if got := r.String("x rotated-value-000260 y"); strings.Contains(got, "rotated-value-000260") {
		t.Fatal("a recent value was dropped")
	}
}

// A finished log line holds a known secret JSON-escaped, and JSON inside JSON
// escapes it twice.
//
// Task: TASK-0543 AC-02
func TestRedactorFindsKnownSecretsInJSON(t *testing.T) {
	for _, value := range []string{`planted-value`, `planted"quote-value`, `planted\backslash-value`, `planted<&>-value`, "planted\nline-value", "planted-ü\tvalue", `planted-value\`, `\planted-value`} {
		r := logredact.New()
		r.Add(secret.New(value))
		var line, nested bytes.Buffer
		slog.New(slog.NewJSONHandler(&line, nil)).Error("Mail failed", "error", "the server said "+value+" here")
		body, err := json.Marshal(map[string]string{"answer": value})
		if err != nil {
			t.Fatal(err)
		}
		slog.New(slog.NewJSONHandler(&nested, nil)).Error("Mail failed", "body", string(body))
		once, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{value, line.String(), nested.String(), string(once)} {
			got := r.String(text)
			if strings.Contains(got, "planted") || strings.Contains(got, "-value") || !strings.Contains(got, logredact.Redacted) {
				t.Errorf("%q → %q", text, got)
			}
			if strings.HasPrefix(text, "{") && !json.Valid([]byte(got)) {
				t.Errorf("no JSON any more: %s", got)
			}
		}
	}
}
