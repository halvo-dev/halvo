package recovery

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/backup"
	"github.com/halvo/halvo/internal/shared/secret"
)

func fixtureKey(t testing.TB) hpke.PrivateKey {
	t.Helper()
	s, err := ParseWords(knownAnswer(t).Words)
	if err != nil {
		t.Fatal(err)
	}
	priv, _, err := s.KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

// AC: SPEC-0006 AC-03
func TestWrapRoundTrip(t *testing.T) {
	priv := fixtureKey(t)
	pub := PublicKey(priv.PublicKey().Bytes())
	v := knownAnswer(t)
	var lastEnc string
	for _, password := range []secret.Secret{secret.New(v.Password), secret.FromBytes([]byte{0, 255, '\n', 1}), {}, secret.New(strings.Repeat("p", 1520))} {
		f, err := Wrap(pub, v.File.RepositoryId, password)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Unwrap(priv, f)
		if err != nil || !got.Equal(password) {
			t.Fatal("HPKE round trip changed password")
		}
		if f.Enc == lastEnc {
			t.Fatal("HPKE reused encapsulation")
		}
		lastEnc = f.Enc
		if _, err := f.MarshalJSON(); err == nil {
			t.Fatal("serialized incomplete repository metadata")
		}
		f.OriginServerId = v.File.OriginServerId
		f.CreatedAt = v.File.CreatedAt
		b, err := json.Marshal(f)
		if err != nil || len(b) > maxFileBytes {
			t.Fatal("serialization failed")
		}
		assertSchema(t, b)
		var decoded File
		if err := json.Unmarshal(b, &decoded); err != nil || decoded != f {
			t.Fatal("file round trip failed")
		}
		got, err = Unwrap(priv, decoded)
		if err != nil || !got.Equal(password) {
			t.Fatal("serialized round trip changed password")
		}
		if bytes.Contains(b, []byte(v.Password)) {
			t.Fatal("file exposed password")
		}
	}
}

// AC: SPEC-0006 AC-03
func TestAttackRecoveryTampering(t *testing.T) {
	v := knownAnswer(t)
	priv := fixtureKey(t)
	mutations := map[string]func(*File){
		"repository AAD": func(f *File) { f.RepositoryId = "brp_00000000000000000000000000" },
		"ciphertext": func(f *File) {
			b, _ := base64url.DecodeString(f.Ciphertext)
			b[0] ^= 1
			f.Ciphertext = base64url.EncodeToString(b)
		},
		"tag": func(f *File) {
			b, _ := base64url.DecodeString(f.Ciphertext)
			b[len(b)-1] ^= 1
			f.Ciphertext = base64url.EncodeToString(b)
		},
		"encapsulation": func(f *File) { b, _ := base64url.DecodeString(f.Enc); b[0] ^= 1; f.Enc = base64url.EncodeToString(b) },
		"low order enc": func(f *File) { f.Enc = base64url.EncodeToString(make([]byte, 32)) },
		"fingerprint":   func(f *File) { f.RecipientFingerprint = strings.Repeat("0", 32) },
		"KEM":           func(f *File) { f.Suite.Kem = "DHKEM(P-256, HKDF-SHA256)" },
		"KDF":           func(f *File) { f.Suite.Kdf = "HKDF-SHA512" },
		"AEAD":          func(f *File) { f.Suite.Aead = "AES128GCM" },
		"version":       func(f *File) { f.Format = "halvo.recovery/v2" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			f := File(v.File)
			mutate(&f)
			password, err := Unwrap(priv, f)
			if err == nil || !password.IsZero() {
				t.Fatal("tampering returned plaintext")
			}
		})
	}
	s, err := NewSecret(bytes.NewReader(bytes.Repeat([]byte{1}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := s.KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	otherKEM, err := hpke.DHKEM(ecdh.P256()).GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []hpke.PrivateKey{nil, other, otherKEM} {
		if password, err := Unwrap(key, File(v.File)); err == nil || !password.IsZero() {
			t.Fatal("wrong private key returned plaintext")
		}
	}
	// v1 authenticates only the repository ID. These fields are informational;
	// do not claim that v1 provides an origin/time authenticity guarantee.
	f := File(v.File)
	f.OriginServerId = "srv_00000000000000000000000000"
	f.CreatedAt = "2000-01-01T00:00:00Z"
	if password, err := Unwrap(priv, f); err != nil || password.Reveal() != v.Password {
		t.Fatal("v1 AAD contract changed")
	}
}

func TestAttackWrapInputs(t *testing.T) {
	v := knownAnswer(t)
	pub := PublicKey(unhex(t, v.PublicKeyHex))
	for _, key := range []PublicKey{nil, make([]byte, 31), make([]byte, 33), make([]byte, 32)} {
		if f, err := Wrap(key, v.File.RepositoryId, secret.New(v.Password)); err == nil || f != (File{}) {
			t.Fatal("invalid or low-order public key accepted")
		}
	}
	for _, repository := range []string{"", "--help", "../repo", "brp_" + strings.Repeat("a", 27), "srv_01m834d12we2e8b2v8d8353hcz"} {
		if _, err := Wrap(pub, repository, secret.New(v.Password)); err == nil {
			t.Fatal("invalid repository accepted")
		}
	}
	if _, err := Wrap(pub, v.File.RepositoryId, secret.New(strings.Repeat("p", 1521))); err == nil {
		t.Fatal("oversize password accepted")
	}
}

func TestRecoverySchemaFixtures(t *testing.T) {
	b, err := os.ReadFile("../../../contracts/backup/schema-fixtures.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name   string          `json:"name"`
		Schema string          `json:"schema"`
		Valid  bool            `json:"valid"`
		Value  json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(b, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures {
		if fixture.Schema != "recovery-file" {
			continue
		}
		t.Run(fixture.Name, func(t *testing.T) {
			var f File
			if err := json.Unmarshal(fixture.Value, &f); (err == nil) != fixture.Valid {
				t.Fatalf("schema fixture valid=%v, error=%v", fixture.Valid, err)
			}
			if fixture.Valid {
				assertSchema(t, fixture.Value)
			}
		})
	}
}

func TestAttackRecoveryFileParser(t *testing.T) {
	v := knownAnswer(t)
	b, err := json.Marshal(v.File)
	if err != nil {
		t.Fatal(err)
	}
	valid := string(b)
	attacks := []string{
		"", "null", "[]", "{}", valid + "{}", valid + "garbage",
		strings.Repeat(" ", maxFileBytes+1) + valid,
		strings.Replace(valid, `"suite":{`, `"suite":null,"unused":{`, 1),
		strings.Replace(valid, `"format":`, `"Format":`, 1),
		strings.Replace(valid, `"format":`, `"format":"halvo.recovery/v1","format":`, 1),
		strings.Replace(valid, `"kem":`, `"kem":"DHKEM(X25519, HKDF-SHA256)","kem":`, 1),
		strings.Replace(valid, `"kem":`, `"password":"ATTACK-INPUT","kem":`, 1),
		strings.Replace(valid, `"format":"halvo.recovery/v1"`, `"format":null`, 1),
		strings.Replace(valid, `"format":"halvo.recovery/v1"`, `"format":1`, 1),
		strings.Replace(valid, `"format":"halvo.recovery/v1"`, `"format":`+strings.Repeat("[", 1000)+"0"+strings.Repeat("]", 1000), 1),
		strings.Replace(valid, `"suite":`, `"suite":{},"suite":`, 1),
		strings.Replace(valid, `"created_at":"2026-11-24T00:00:00Z"`, `"created_at":null`, 1),
		strings.Replace(valid, `"format":"halvo.recovery/v1"`, "\"format\":\"\xff\"", 1),
	}
	for i, attack := range attacks {
		f := File(v.File)
		err := f.UnmarshalJSON([]byte(attack))
		if err == nil || f != (File{}) || strings.Contains(err.Error(), "ATTACK-INPUT") {
			t.Fatalf("parser attack %d did not fail closed", i)
		}
	}
	// RawURLEncoding.Strict rejects non-zero trailing bits; explicit re-encoding
	// also rejects embedded CR/LF, which the base64 decoder otherwise ignores.
	for _, mutate := range []func(*File){
		func(f *File) { f.Enc += "=" },
		func(f *File) { f.Enc = f.Enc[:42] + "R" },
		func(f *File) { f.Ciphertext += "\n" },
		func(f *File) { f.Ciphertext = strings.Repeat("A", 2049) },
		func(f *File) { f.Ciphertext = "AA" },
		func(f *File) { f.OriginServerId = "../server" },
		func(f *File) { f.CreatedAt = strings.Repeat("x", 5000) },
		func(f *File) { f.CreatedAt = "2000-01-01T0:00:00Z" },
		func(f *File) { f.CreatedAt = "2000-01-01T00:00:00,1Z" },
		func(f *File) { f.CreatedAt = "2000-01-01T00:00:00+24:00" },
		func(f *File) { f.CreatedAt = "2000-01-01T00:00:00+00:60" },
		func(f *File) { f.CreatedAt = "2000-01-01T00:00:00." + strings.Repeat("1", maxFileBytes) + "Z" },
	} {
		f := File(v.File)
		mutate(&f)
		if _, err := f.MarshalJSON(); err == nil {
			t.Fatal("serialized malformed file")
		}
		raw, err := json.Marshal(backup.RecoveryFile(f))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.UnmarshalJSON(raw); err == nil {
			t.Fatal("parsed malformed wire encoding")
		}
	}
	// Exactly 4 KiB is allowed; the limit includes whitespace.
	var f File
	if err := f.UnmarshalJSON(append(b, bytes.Repeat([]byte{' '}, maxFileBytes-len(b))...)); err != nil {
		t.Fatal("rejected file at size bound")
	}
}

// schemaNode covers every assertion used by the frozen recovery schema. This
// test-only validator reads the actual generated contract, not copied bounds.
type schemaNode struct {
	Type                 string                `json:"type"`
	Const                string                `json:"const"`
	Pattern              string                `json:"pattern"`
	Format               string                `json:"format"`
	MinLength            int                   `json:"minLength"`
	MaxLength            int                   `json:"maxLength"`
	Required             []string              `json:"required"`
	Properties           map[string]schemaNode `json:"properties"`
	AdditionalProperties bool                  `json:"additionalProperties"`
}

func assertSchema(t *testing.T, data []byte) {
	t.Helper()
	var schema schemaNode
	var value any
	if err := json.Unmarshal([]byte(backup.RecoveryFileSchema), &schema); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	var check func(schemaNode, any)
	check = func(s schemaNode, value any) {
		t.Helper()
		switch s.Type {
		case "object":
			obj, ok := value.(map[string]any)
			if !ok {
				t.Fatal("schema expected object")
			}
			for _, key := range s.Required {
				if _, ok := obj[key]; !ok {
					t.Fatal("schema missing required field")
				}
			}
			for key, value := range obj {
				child, ok := s.Properties[key]
				if !ok && !s.AdditionalProperties {
					t.Fatal("schema additional property")
				}
				if ok {
					check(child, value)
				}
			}
		case "string":
			str, ok := value.(string)
			if !ok {
				t.Fatal("schema expected string")
			}
			if (s.Const != "" && s.Const != str) || len(str) < s.MinLength || (s.MaxLength != 0 && len(str) > s.MaxLength) {
				t.Fatal("schema string assertion failed")
			}
			if s.Pattern != "" && !regexp.MustCompile(s.Pattern).MatchString(str) {
				t.Fatal("schema pattern assertion failed")
			}
			if s.Format == "date-time" {
				if _, err := time.Parse(time.RFC3339Nano, str); err != nil {
					t.Fatal("schema date-time assertion failed")
				}
			}
		default:
			t.Fatal("unsupported recovery schema assertion")
		}
	}
	check(schema, value)
}

// AC: SPEC-0006 AC-07
func FuzzRecoveryFile(f *testing.F) {
	v := knownAnswer(f)
	valid, err := json.Marshal(v.File)
	if err != nil {
		f.Fatal(err)
	}
	for _, seed := range [][]byte{valid, []byte("null"), []byte("{}"), []byte(strings.Repeat("[", 1000)), bytes.Repeat([]byte{'x'}, maxFileBytes+1)} {
		f.Add(seed)
	}
	priv := fixtureKey(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		var parsed File
		if err := parsed.UnmarshalJSON(data); err != nil {
			if parsed != (File{}) {
				t.Fatal("failed parser retained state")
			}
			return
		}
		if len(data) > maxFileBytes {
			t.Fatal("accepted oversized file")
		}
		b, err := parsed.MarshalJSON()
		if err != nil || len(b) > maxFileBytes {
			t.Fatal("accepted file cannot be serialized")
		}
		var again File
		if err := json.Unmarshal(b, &again); err != nil || again != parsed {
			t.Fatal("file is not stable")
		}
		password, err := Unwrap(priv, parsed)
		if err != nil && !password.IsZero() {
			t.Fatal("decryption failure returned plaintext")
		}
		// An accepted JSON file must preserve the exact frozen wire fields.
		wire, err := json.Marshal(backup.RecoveryFile(parsed))
		if err != nil || !slices.Equal(wire, b) {
			t.Fatal("wire fields changed")
		}
	})
}
