package http_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"

	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/auth/webauthntest"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// passkeySeeds are passkey bodies (SPEC-0009 D6, D47; S-07): well-formed
// assertions and registrations of the software authenticator, and the
// shapes a hostile client sends — unknown members, wrong types, oversized
// fields, non-base64url characters, a missing challenge, duplicate
// members, deep nesting.
func passkeySeeds(t testing.TB) []string {
	t.Helper()
	a := webauthntest.New("panel.halvo.test", "https://panel.halvo.test")
	creation := map[string]any{
		"challenge": base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
		"rp":        map[string]any{"id": "panel.halvo.test"}, "user": map[string]any{"id": base64.RawURLEncoding.EncodeToString(make([]byte, 32))},
	}
	reg, cred, err := a.Create(creation, true, true, false, 0, 1, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	get, err := a.Get(map[string]any{"challenge": creation["challenge"]}, cred, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	id := ids.New(ids.WebAuthnChallenge)
	marshal := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	return []string{
		marshal(map[string]any{"challenge_id": id, "credential": get}),
		marshal(map[string]any{"challenge_id": id, "credential": reg, "name": "Laptop"}),
		marshal(map[string]any{"method": "passkey", "challenge_id": id, "credential": get}),
		marshal(map[string]any{"name": "Phone"}),
		`{"challenge_id":"` + id + `","credential":{"id":"AA","rawId":"AA","type":"public-key","response":{"clientDataJSON":"","authenticatorData":"","signature":""},"clientExtensionResults":{"credProps":{"rk":true}}}}`,
		`{"challenge_id":"` + id + `","credential":{"id":"AA","rawId":"AA","type":"public-key","response":{"clientDataJSON":"","attestationObject":"","transports":["usb","usb"]},"clientExtensionResults":{}},"name":"x"}`,
		`{"challenge_id":"` + id + `","credential":{"id":"A+A","rawId":"AA","type":"public-key","response":{},"clientExtensionResults":{"prf":{}}}}`,
		`{"challenge_id":"wac_","credential":{}}`,
		`{"challenge_id":1,"credential":[]}`,
		`{"challenge_id":"` + id + `","credential":{"id":"` + strings.Repeat("A", 1367) + `"}}`,
		`{"challenge_id":"` + id + `","challenge_id":"` + id + `"}`,
		`{"name":"` + strings.Repeat("ä", 65) + `"}`,
		`{"name":"a\u0000b"}`,
		`{"method":"passkey","password":"x","code":"123456"}`,
		`{"credential":` + strings.Repeat(`{"a":`, 12) + `1` + strings.Repeat(`}`, 12) + `}`,
		`null`, `[]`, `{`, ``, "\xff",
	}
}

// checkPasskeyBody decodes a body with every passkey parser and checks the
// invariants: no panic; errors are public problems; an accepted body has a
// valid challenge ID, a credential of bounded size that the library's
// parsers handle without panicking, and a name of 1–64 characters.
func checkPasskeyBody(t *testing.T, data []byte) {
	obj, err := jsonbody.Parse(data)
	if err != nil {
		if _, ok := errors.AsType[*problem.Error](err); !ok {
			t.Fatalf("non-problem error %v", err)
		}
		return
	}
	validation := func(err error) {
		if err != nil && problem.CodeOf(err) != "validation_failed" {
			t.Fatalf("decode: %s", problem.CodeOf(err))
		}
	}
	credential := func(id string, cred []byte) {
		if !ids.Valid(ids.WebAuthnChallenge, id) || len(cred) == 0 || len(cred) > 48<<10 {
			t.Fatalf("accepted challenge %q with %d credential bytes", id, len(cred))
		}
	}
	if id, cred, err := authhttp.ParseWebAuthnAssertion(obj); err == nil {
		credential(id, cred)
		_, _ = protocol.ParseCredentialRequestResponseBytes(cred)
	} else {
		validation(err)
	}
	if id, cred, name, err := authhttp.ParsePasskeyRegistration(obj); err == nil {
		credential(id, cred)
		if n := utf8.RuneCountInString(name); n < 1 || n > 64 {
			t.Fatalf("name of %d runes accepted", n)
		}
		_, _ = protocol.ParseCredentialCreationResponseBytes(cred)
	} else {
		validation(err)
	}
	if name, err := authhttp.ParsePasskeyRename(obj); err == nil {
		if n := utf8.RuneCountInString(name); n < 1 || n > 64 || strings.ContainsRune(name, 0) {
			t.Fatalf("name %q accepted", name)
		}
	} else {
		validation(err)
	}
	if method, _, err := authhttp.ParseSudo(obj); err == nil && method == "passkey" {
		id, cred, err := authhttp.ParseSudoPasskey(obj)
		if err != nil {
			t.Fatalf("ParseSudo accepted what ParseSudoPasskey refuses: %v", err)
		}
		credential(id, cred)
	} else if err != nil {
		validation(err)
	}
}

// FuzzPasskeyBodies is the passkey body target (SPEC-0009 D6, D47, S-07).
func FuzzPasskeyBodies(f *testing.F) {
	for _, s := range passkeySeeds(f) {
		f.Add([]byte(s))
	}
	f.Fuzz(checkPasskeyBody)
}

// TestAttackPasskeyBodies runs the passkey corpus in `task attack`; the
// well-formed seeds are accepted.
func TestAttackPasskeyBodies(t *testing.T) {
	seeds := passkeySeeds(t)
	for _, s := range seeds {
		checkPasskeyBody(t, []byte(s))
	}
	for i, s := range seeds[:3] {
		obj, err := jsonbody.Parse([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		var perr error
		switch i {
		case 0:
			_, _, perr = authhttp.ParseWebAuthnAssertion(obj)
		case 1:
			_, _, _, perr = authhttp.ParsePasskeyRegistration(obj)
		case 2:
			_, _, perr = authhttp.ParseSudoPasskey(obj)
		}
		if perr != nil {
			t.Fatalf("seed %d refused: %v", i, perr)
		}
	}
}
