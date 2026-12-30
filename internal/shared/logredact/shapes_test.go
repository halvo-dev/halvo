package logredact_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/logredact"
)

func privateKey(kind string, lines int) string {
	return "-----BEGIN " + kind + "PRIVATE KEY-----\n" + strings.Repeat("plantedKeyMaterial"+strings.Repeat("A", 46)+"\n", lines) + "plantedEnd==\n-----END " + kind + "PRIVATE KEY-----"
}

// The shapes a foreign error can hold a credential in. Each is looked for in
// the text itself, in the log line that slog writes, and in a line that was
// written without the redaction.
//
// Task: TASK-0543 AC-02
func TestRedactorShapes(t *testing.T) {
	encoded := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	inner := encoded(map[string]string{"client_secret": `planted"\nested`, "kept": "kept-inside"})
	for _, c := range []struct{ name, text, kept string }{
		{"a private key", "tls: bad key " + privateKey("", 3) + " in the file", " in the file"},
		{"an RSA key", privateKey("RSA ", 200) + "\nnext line", "next line"},
		{"an encrypted key with headers", "-----BEGIN EC PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-256-CBC,planted\n\nplantedKeyMaterial\n-----END EC PRIVATE KEY-----", ""},
		{"a PGP key", "-----BEGIN PGP PRIVATE KEY BLOCK-----\n\nplantedKeyMaterial\n-----END PGP PRIVATE KEY BLOCK-----", ""},
		{"two keys", privateKey("", 1) + " and " + privateKey("", 1) + " kept", " and "},
		{"a key that is cut", "key -----BEGIN PRIVATE KEY-----\nplantedKeyMaterialAAAA\nplantedKeyMaterialBBBB", "key "},
		{"a password with a slash", "dial postgres://halvo:planted/pass@db:5432/halvo failed", "postgres://halvo:[redacted]@db:5432/halvo failed"},
		{"a password with a quote", `dial postgres://halvo:pass"planted@db:5432/halvo failed`, "@db:5432/halvo failed"},
		{"a password with angle brackets", "dial postgres://halvo:pass<planted>x@db:5432/halvo failed", "@db:5432/halvo failed"},
		{"a password that looks like a port", "dial postgres://halvo:1234/planted@db:5432/halvo failed", "@db:5432/halvo failed"},
		{"a password", "GET https://user:planted@example.com/a", "https://user:[redacted]@example.com/a"},
		{"a token as the user", "clone https://planted@example.com/a/b failed", "https://[redacted]@example.com/a/b failed"},
		{"a token as the user and an empty password", "clone https://planted:@example.com/a/b failed", "https://[redacted]@example.com/a/b failed"},
		{"a long token as the user and a fixed password", "clone https://plantedtoken0123456789:x-oauth-basic@example.com/a", "https://[redacted]@example.com/a"},
		{"a long token as the user of another scheme", "dial redis://plantedtoken0123456789@db:6379", "redis://[redacted]@db:6379"},
		{"JSON", `provider said {"client_secret": "planted", "ok": false}`, `"ok": false}`},
		{"JSON in JSON", "provider said " + encoded(map[string]any{"body": inner, "last": 1}), "kept-inside"},
		{"JSON in JSON in JSON", "provider said " + encoded(map[string]any{"body": encoded(map[string]string{"b": inner}), "last": 1}), "kept-inside"},
		{"a JSON value that ends with a backslash", encoded(map[string]string{"api_token": `planted\`, "kept": "x"}), "kept"},
		// A password may start like a port. Only a slash after the digits, or the
		// end of a JSON string, makes them one.
		{"digits and a hash", "GET https://admin:2024#planted@example.com/x", "https://admin:[redacted]@example.com/x"},
		{"digits and a question mark", "GET https://admin:12?planted@example.com/x", "https://admin:[redacted]@example.com/x"},
		{"digits and a backslash", `GET https://admin:12\planted@example.com/x`, "https://admin:[redacted]@example.com/x"},
		{"a user with a question mark", "GET https://a?b:planted@example.com/x", "@example.com/x"},
		{"a key with a dot", `{"mail.password":"planted-value","from":"kept"}`, `"from":"kept"}`},
		{"a key with dots in JSON", encoded(map[string]any{"values": map[string]string{"integrations.paste.token": "planted-value", "url": "kept"}}), `"url":"kept"`},
		{"a key with dots in JSON in JSON", encoded(map[string]string{"body": encoded(map[string]string{"integrations.paste.token": "planted-value"}), "last": "kept"}), `"last":"kept"`},
		{"a passphrase", `{"passphrase":"planted","ok":true}`, `"ok":true}`},
		{"a passphrase in a text", "unlock with passphrase=planted failed", " failed"},
		{"a private key without its header", `{"private_key":"planted","ok":true}`, `"ok":true}`},
		{"a list of codes", `{"recovery_tokens":["planted-1", "planted-2","planted,\"3"],"ok":["kept"]}`, `"ok":["kept"]}`},
		{"a list of codes over lines", "{\n  \"recovery_tokens\": [\n    \"planted-1\",\n    \"planted-2\"\n  ],\n  \"ok\": true\n}", `"ok": true`},
		{"a list of codes in JSON in JSON", encoded(map[string]string{"body": encoded(map[string]any{"recovery_tokens": []string{"planted-1", "planted-2"}}), "last": "kept"}), `"last":"kept"`},
		{"a JSON value that is cut after a backslash", `said {"token":"planted\`, "said "},
		{"a JSON value that is cut before its quote", `said {"token":"planted\"}`, "said "},
		{"JSON in JSON that is cut after a backslash", encoded(map[string]string{"body": `{"token":"planted\`, "last": "kept"}), `"last":"kept"`},
		{"a JSON value that is cut", "said {\"token\": \"planted-and-cut\nnext line", "next line"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := logredact.New()
			var written, old bytes.Buffer
			slog.New(logredact.NewJSONHandler(&written, nil, r)).Error("Job failed", "error", c.text, "after", "kept-after")
			slog.New(slog.NewJSONHandler(&old, nil)).Error("Job failed", "error", c.text, "after", "kept-after")
			again := r.String(old.String())
			for _, got := range []string{r.String(c.text), written.String(), again} {
				if strings.Contains(got, "planted") || strings.Contains(got, `nested`) || !strings.Contains(got, logredact.Redacted) {
					t.Errorf("%s", got)
				}
			}
			if got := r.String(c.text); !strings.Contains(got, c.kept) {
				t.Errorf("%q is gone: %s", c.kept, got)
			}
			for _, line := range []string{written.String(), again} {
				if !json.Valid([]byte(line)) || !strings.Contains(line, `"after":"kept-after"`) {
					t.Errorf("the rest of the line is gone: %s", line)
				}
			}
		})
	}
}

// What only looks like one of the shapes stays.
//
// Task: TASK-0543 AC-02
func TestRedactorShapesKeepOrdinaryText(t *testing.T) {
	r := logredact.New()
	for _, s := range []string{
		"-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----",
		"no PRIVATE KEY in the file",
		"ssh://git@example.com/a/b",
		"postgres://halvo@db:5432/halvo",
		"https://example.com:8443/@name",
		"https://example.com:8443/x?mail=a@b.example",
		"https://example.com?mail=a@b.example",
		"https://example.com/a@b",
		`{"url":"https://example.com:8443","mail":"a@b.example"}`,
		`{"body":"{\"url\":\"https://example.com:8443\",\"mail\":\"a@b.example\"}"}`,
		"see https://example.com:8443, or write to a@b.example",
		`{"message":"no secret here","tokens":3}`,
		`{"tokens":[1,2],"token":null,"kept":["a","b"]}`,
		"https://example.com/a?b=c:d and https://example.com/a#b:c",
	} {
		if got := r.String(s); got != s {
			t.Errorf("%q → %q", s, got)
		}
	}
	// A header without a key, such as in an error of a parser.
	const mention = "-----BEGIN PRIVATE KEY----- was not found in the file"
	if got := r.String(mention); got != "[redacted] was not found in the file" {
		t.Errorf("%q", got)
	}
	if got := logredact.PrivateKeys("a\n" + privateKey("", 2) + "\nb"); got != "a\n[redacted]\nb" {
		t.Errorf("%q", got)
	}
}

// The search for the end of a key and of a string is bounded: what follows a
// key that never ends stays, apart from the key.
//
// Task: TASK-0543 AC-02
func TestRedactorShapesAreBounded(t *testing.T) {
	r := logredact.New()
	rest := strings.Repeat(" ordinary words of a log", 2000)
	got := r.String("-----BEGIN PRIVATE KEY-----\nplantedKeyMaterialAAAA\n" + rest + " -----END PRIVATE KEY-----")
	if strings.Contains(got, "planted") || !strings.Contains(got, rest) {
		t.Errorf("%d bytes left of %d", len(got), len(rest))
	}
}
