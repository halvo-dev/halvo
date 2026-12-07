package auth_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// SPEC-0009 AC-28 (parsing part), D21, S-07 (TASK-0151): every accepted
// key type parses to its type, wire blob and SHA-256 fingerprint with the
// comment dropped; options, other types (DSA, certificates), RSA outside
// 2048–16384 bits, malformed lines and lines over 16 KiB are refused with
// ssh_key_invalid and one fixed reason that never echoes the line.

var fingerprintPattern = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// sshReasons is the closed set of refusal details.
var sshReasons = []string{
	string(auth.SSHKeyTooLong), string(auth.SSHKeyMalformed), string(auth.SSHKeyOptions),
	string(auth.SSHKeyUnsupportedType), string(auth.SSHKeyWeakRSA),
}

// keyLine is the authorized_keys line of the wire blob of type typ.
func keyLine(typ string, blob []byte, comment string) string {
	l := typ + " " + base64.StdEncoding.EncodeToString(blob)
	if comment != "" {
		l += " " + comment
	}
	return l
}

func mustSSHPub(t testing.TB, k any) ssh.PublicKey {
	t.Helper()
	pub, err := ssh.NewPublicKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// rsaBlob is an ssh-rsa wire blob with a modulus of exactly bits bits
// (2^(bits-1)+1, odd; a public key needs no valid factors to parse).
func rsaBlob(bits uint) []byte {
	return ssh.Marshal(struct {
		Name string
		E    *big.Int
		N    *big.Int
	}{ssh.KeyAlgoRSA, big.NewInt(65537), oddOfBits(bits)})
}

// oddOfBits is 2^(bits-1)+1, an odd number of exactly bits bits.
func oddOfBits(bits uint) *big.Int {
	n := new(big.Int).Lsh(big.NewInt(1), bits-1)
	return n.Add(n, big.NewInt(1))
}

// dsaBlob is a legacy ssh-dss wire blob with the sizes x/crypto v0.58
// accepted (P 1024 bits, Q 160 bits, G and Y inside the group). v0.59 no
// longer parses DSA; Halvo keeps the same refusal code and detail.
func dsaBlob() []byte {
	return ssh.Marshal(struct {
		Name       string
		P, Q, G, Y *big.Int
	}{"ssh-dss", oddOfBits(1024), oddOfBits(160), big.NewInt(2), big.NewInt(3)})
}

// sshTestKeys returns one key line of every accepted type (D21) with the
// expected type and wire blob.
func sshTestKeys(t testing.TB) map[string]auth.ParsedSSHKey {
	t.Helper()
	out := map[string]auth.ParsedSSHKey{}
	add := func(pub ssh.PublicKey) {
		out[pub.Type()] = auth.ParsedSSHKey{Type: pub.Type(), Blob: pub.Marshal(), Fingerprint: ssh.FingerprintSHA256(pub)}
	}
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	add(mustSSHPub(t, edPub))
	for _, c := range []elliptic.Curve{elliptic.P256(), elliptic.P384(), elliptic.P521()} {
		k, err := ecdsa.GenerateKey(c, rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		add(mustSSHPub(t, &k.PublicKey))
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	add(mustSSHPub(t, &rk.PublicKey))
	skEd := ssh.Marshal(struct {
		Name        string
		KeyBytes    []byte
		Application string
	}{ssh.KeyAlgoSKED25519, edPub, "ssh:"})
	pub, err := ssh.ParsePublicKey(skEd)
	if err != nil {
		t.Fatal(err)
	}
	add(pub)
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecdhKey, err := ek.PublicKey.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	skEc := ssh.Marshal(struct {
		Name        string
		ID          string
		KeyBytes    []byte
		Application string
	}{ssh.KeyAlgoSKECDSA256, "nistp256", ecdhKey.Bytes(), "ssh:"})
	if pub, err = ssh.ParsePublicKey(skEc); err != nil {
		t.Fatal(err)
	}
	add(pub)
	if len(out) != len(auth.SSHKeyTypes()) {
		t.Fatalf("%d test keys for %d types", len(out), len(auth.SSHKeyTypes()))
	}
	return out
}

func wantSSHReason(t *testing.T, name string, err error, reason auth.SSHKeyReason, line string) {
	t.Helper()
	var pe *problem.Error
	if !errors.As(err, &pe) || pe.Code != apierrors.SshKeyInvalid || pe.Detail != string(reason) {
		t.Errorf("%s: %v, want ssh_key_invalid %s", name, err, reason)
		return
	}
	if fields := strings.Fields(line); len(fields) > 1 && len(fields[1]) > 8 && strings.Contains(pe.Detail, fields[1][:8]) {
		t.Errorf("%s: the detail echoes the key", name)
	}
}

// AC: SPEC-0009 AC-28
func TestSshKeyParseAcceptedTypes(t *testing.T) {
	keys := sshTestKeys(t)
	for typ, want := range keys {
		for _, comment := range []string{"", "user@host", "a comment with  spaces\tand tabs", strings.Repeat("c", 1000)} {
			line := keyLine(typ, want.Blob, comment)
			got, err := auth.ParseSSHKey(line)
			if err != nil {
				t.Fatalf("%s %q: %v", typ, comment, err)
			}
			if got.Type != typ || string(got.Blob) != string(want.Blob) || got.Fingerprint != want.Fingerprint || !fingerprintPattern.MatchString(got.Fingerprint) {
				t.Fatalf("%s: %+v, want %+v", typ, got, want)
			}
			sum := sha256.Sum256(want.Blob)
			if got.Fingerprint != "SHA256:"+base64.RawStdEncoding.EncodeToString(sum[:]) {
				t.Fatalf("%s: fingerprint %s", typ, got.Fingerprint)
			}
			// The same key with leading or trailing blanks is the same key.
			if again, err := auth.ParseSSHKey("  " + line + " \t"); err != nil || again.Fingerprint != got.Fingerprint {
				t.Fatalf("%s with blanks: %+v %v", typ, again, err)
			}
			// The wire form the daemon reports parses to the same key.
			if wire, err := auth.ParseSSHKeyWire(typ, want.Blob); err != nil || wire.Fingerprint != got.Fingerprint {
				t.Fatalf("%s wire: %+v %v", typ, wire, err)
			}
		}
	}
	if !slices.Equal(auth.SSHKeyTypes(), []string{"ssh-ed25519", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
		"ssh-rsa", "sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com"}) {
		t.Fatalf("types %v differ from the contract's SshKeyType", auth.SSHKeyTypes())
	}
}

// AC: SPEC-0009 AC-28
func TestSshKeyParseRSABounds(t *testing.T) {
	for bits, want := range map[uint]auth.SSHKeyReason{1024: auth.SSHKeyWeakRSA, 2047: auth.SSHKeyWeakRSA, 2048: "", 4096: "", 16384: "", 16385: auth.SSHKeyMalformed} {
		line := keyLine(ssh.KeyAlgoRSA, rsaBlob(bits), "rsa")
		got, err := auth.ParseSSHKey(line)
		if want == "" {
			if err != nil || got.Type != ssh.KeyAlgoRSA {
				t.Errorf("%d bits: %v", bits, err)
			}
			continue
		}
		wantSSHReason(t, "rsa", err, want, line)
		_, err = auth.ParseSSHKeyWire(ssh.KeyAlgoRSA, rsaBlob(bits))
		wantSSHReason(t, "rsa wire", err, want, line)
	}
}

// AC: SPEC-0009 AC-28
func TestSshKeyParseRefusals(t *testing.T) {
	keys := sshTestKeys(t)
	ed := keys[ssh.KeyAlgoED25519]
	good := keyLine(ed.Type, ed.Blob, "me@example.test")

	// A certificate of an accepted key type is not an accepted type.
	signer, err := ssh.NewSignerFromKey(func() ed25519.PrivateKey { _, k, _ := ed25519.GenerateKey(rand.Reader); return k }())
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.ParsePublicKey(ed.Blob)
	if err != nil {
		t.Fatal(err)
	}
	cert := &ssh.Certificate{Key: pub, CertType: ssh.UserCert, ValidPrincipals: []string{"me"}, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, signer); err != nil {
		t.Fatal(err)
	}
	certLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert)))

	dsaLine := keyLine("ssh-dss", dsaBlob(), "legacy")

	b64 := base64.StdEncoding.EncodeToString(ed.Blob)
	for name, c := range map[string]struct {
		line   string
		reason auth.SSHKeyReason
	}{
		"empty":           {"", auth.SSHKeyMalformed},
		"blank":           {"   ", auth.SSHKeyMalformed},
		"type only":       {"ssh-ed25519", auth.SSHKeyMalformed},
		"base64 only":     {b64, auth.SSHKeyMalformed},
		"bad base64":      {"ssh-ed25519 " + b64[:len(b64)-3] + "!!!", auth.SSHKeyMalformed},
		"truncated blob":  {keyLine(ed.Type, ed.Blob[:len(ed.Blob)-1], ""), auth.SSHKeyMalformed},
		"trailing junk":   {keyLine(ed.Type, append(slices.Clone(ed.Blob), 0), ""), auth.SSHKeyMalformed},
		"type mismatch":   {"ssh-rsa " + b64, auth.SSHKeyMalformed},
		"unknown type":    {"ssh-foo " + b64, auth.SSHKeyMalformed},
		"comment line":    {"# " + good, auth.SSHKeyMalformed},
		"two lines":       {good + "\n" + good, auth.SSHKeyMalformed},
		"carriage return": {good + "\r", auth.SSHKeyMalformed},
		"NUL":             {good + "\x00", auth.SSHKeyMalformed},
		"option":          {`command="/bin/sh" ` + good, auth.SSHKeyOptions},
		"restrict option": {"restrict " + good, auth.SSHKeyOptions},
		"from option":     {`from="10.0.0.0/8",no-pty ` + good, auth.SSHKeyOptions},
		// rv0151 F3: an options field that parses to no options.
		"empty option":         {", " + good, auth.SSHKeyOptions},
		"empty options":        {",,, " + good, auth.SSHKeyOptions},
		"empty option tab":     {",\t" + good, auth.SSHKeyOptions},
		"blank empty option":   {"  , " + good, auth.SSHKeyOptions},
		"certificate":          {certLine, auth.SSHKeyUnsupportedType},
		"dsa":                  {dsaLine, auth.SSHKeyUnsupportedType},
		"dsa option":           {`command="echo with spaces" ` + dsaLine, auth.SSHKeyOptions},
		"dsa empty options":    {",,, " + dsaLine, auth.SSHKeyOptions},
		"dsa-looking option":   {"ssh-dss " + dsaLine, auth.SSHKeyOptions},
		"dsa wrong blob":       {keyLine("ssh-dss", ed.Blob, "legacy"), auth.SSHKeyMalformed},
		"dsa truncated":        {keyLine("ssh-dss", dsaBlob()[:20], "legacy"), auth.SSHKeyMalformed},
		"dsa trailing bytes":   {keyLine("ssh-dss", append(dsaBlob(), 0), "legacy"), auth.SSHKeyMalformed},
		"dsa wrong type":       {keyLine(ssh.KeyAlgoRSA, dsaBlob(), "legacy"), auth.SSHKeyMalformed},
		"dsa unmatched quote":  {`command="unfinished ` + dsaLine, auth.SSHKeyMalformed},
		"over 16 KiB":          {good + " " + strings.Repeat("c", auth.MaxSSHKeyLineBytes), auth.SSHKeyTooLong},
		"multibyte over bound": {good + " " + strings.Repeat("é", auth.MaxSSHKeyLineBytes/2), auth.SSHKeyTooLong},
	} {
		_, err := auth.ParseSSHKey(c.line)
		wantSSHReason(t, name, err, c.reason, c.line)
	}
	// Exactly 16 KiB is accepted (the comment fills the line).
	exact := good + " " + strings.Repeat("c", auth.MaxSSHKeyLineBytes-len(good)-1)
	if len(exact) != auth.MaxSSHKeyLineBytes {
		t.Fatal(len(exact))
	}
	if _, err := auth.ParseSSHKey(exact); err != nil {
		t.Fatalf("a line of exactly 16 KiB: %v", err)
	}
	// The wire form: the type must be the blob's, the blob bounded.
	for name, c := range map[string]struct {
		typ  string
		blob []byte
		want auth.SSHKeyReason
	}{
		"wrong type":        {ssh.KeyAlgoRSA, ed.Blob, auth.SSHKeyMalformed},
		"empty":             {ed.Type, nil, auth.SSHKeyMalformed},
		"garbage":           {ed.Type, []byte("not a key"), auth.SSHKeyMalformed},
		"huge":              {ed.Type, make([]byte, auth.MaxSSHKeyLineBytes+1), auth.SSHKeyMalformed},
		"certificate":       {cert.Type(), cert.Marshal(), auth.SSHKeyUnsupportedType},
		"dsa":               {"ssh-dss", dsaBlob(), auth.SSHKeyUnsupportedType},
		"dsa type mismatch": {ssh.KeyAlgoRSA, dsaBlob(), auth.SSHKeyMalformed},
	} {
		_, err := auth.ParseSSHKeyWire(c.typ, c.blob)
		wantSSHReason(t, "wire "+name, err, c.want, "")
	}
}

func TestSshKeyName(t *testing.T) {
	for name, ok := range map[string]bool{
		"": false, "a": true, strings.Repeat("ä", 64): true, strings.Repeat("a", 65): false, "a\x00b": false, "\xff": false, "Laptop (Büro)": true,
	} {
		if auth.ValidSSHKeyName(name) != ok {
			t.Errorf("%q: %v", name, !ok)
		}
	}
}

func TestSshKeyDSARefusalResponse(t *testing.T) {
	line := keyLine("ssh-dss", dsaBlob(), "private-comment")
	for _, input := range []struct {
		name  string
		parse func() (auth.ParsedSSHKey, error)
	}{
		{"line", func() (auth.ParsedSSHKey, error) { return auth.ParseSSHKey(line) }},
		{"wire", func() (auth.ParsedSSHKey, error) { return auth.ParseSSHKeyWire("ssh-dss", dsaBlob()) }},
	} {
		t.Run(input.name, func(t *testing.T) {
			_, err := input.parse()
			wantSSHReason(t, input.name, err, auth.SSHKeyUnsupportedType, line)
			w := httptest.NewRecorder()
			problem.Write(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/client/account/ssh-keys", nil), nil, err)
			var response struct {
				Code   string `json:"code"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusUnprocessableEntity || response.Code != "ssh_key_invalid" || response.Detail != "unsupported_type" {
				t.Fatalf("DSA refusal changed: %d %s", w.Code, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "private-comment") || strings.Contains(w.Body.String(), base64.StdEncoding.EncodeToString(dsaBlob())) {
				t.Fatal("DSA refusal echoes user input")
			}
		})
	}
}

func TestSshKeyMalformedDSA(t *testing.T) {
	type wireKey struct {
		Name       string
		P, Q, G, Y *big.Int
	}
	for name, mutate := range map[string]func(*wireKey){
		"small P":    func(k *wireKey) { k.P = oddOfBits(1023) },
		"large P":    func(k *wireKey) { k.P = oddOfBits(1025) },
		"small Q":    func(k *wireKey) { k.Q = oddOfBits(159) },
		"large Q":    func(k *wireKey) { k.Q = oddOfBits(161) },
		"zero G":     func(k *wireKey) { k.G = big.NewInt(0) },
		"negative G": func(k *wireKey) { k.G = big.NewInt(-1) },
		"G at P":     func(k *wireKey) { k.G = k.P },
		"zero Y":     func(k *wireKey) { k.Y = big.NewInt(0) },
		"negative Y": func(k *wireKey) { k.Y = big.NewInt(-1) },
		"Y at P":     func(k *wireKey) { k.Y = k.P },
	} {
		t.Run(name, func(t *testing.T) {
			key := wireKey{"ssh-dss", oddOfBits(1024), oddOfBits(160), big.NewInt(2), big.NewInt(3)}
			mutate(&key)
			blob := ssh.Marshal(key)
			line := keyLine("ssh-dss", blob, "legacy")
			_, err := auth.ParseSSHKey(line)
			wantSSHReason(t, name, err, auth.SSHKeyMalformed, line)
			_, err = auth.ParseSSHKeyWire("ssh-dss", blob)
			wantSSHReason(t, "wire "+name, err, auth.SSHKeyMalformed, "")
		})
	}
}
