package recovery

import (
	"bytes"
	"crypto/hpke"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const testInstance = "ins_01m834d12we2e8b2v8d8353hcz"

var testCreated = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func testContent(t testing.TB, instance string, created time.Time) []byte {
	t.Helper()
	return []byte(`{"format":"halvo.panel-profile-content/v1","profile_version":1,"instance_id":"` + instance + `","created_at":"` + ProfileTime(created) +
		`","halvo_version":"v1.0.0","settings":[{"key":"app.name","value_json":"\"Halvo\""}],"roles":[],"eggs":[],"schedules":[],"users":[{"id":"usr_01m834d12we2e8b2v8d8353hcz","username":"admin","email":"admin@example.test","root_admin":true,"role_ids":[]}]}`)
}

func sealTest(t testing.TB) (hpke.PrivateKey, ProfileFile, []byte) {
	t.Helper()
	priv := fixtureKey(t)
	plain := testContent(t, testInstance, testCreated)
	f, err := SealProfile(PublicKey(priv.PublicKey().Bytes()), testInstance, testCreated.Add(400*time.Millisecond), "v1.0.0", plain)
	if err != nil {
		t.Fatal(err)
	}
	return priv, f, plain
}

// AC: SPEC-0006 AC-62
// Task: TASK-0415 AC-01
// Task: TASK-0415 AC-06
func TestProfileRoundTripWithKnownAnswerWords(t *testing.T) {
	priv, f, plain := sealTest(t)
	if f.CreatedAt != "2026-12-02T10:00:00Z" || f.ProfileVersion != ProfileVersion || f.Format != ProfileFormat || f.RecipientFingerprint != knownAnswer(t).Fingerprint {
		t.Fatalf("envelope metadata %+v", f)
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var back ProfileFile
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	got, err := OpenProfile(priv, back)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("round trip: %v", err)
	}
	if err := CheckProfileContent(got); err != nil {
		t.Fatal(err)
	}
	if name, err := back.Name(); err != nil || name != testInstance+".20261202T100000Z.json" {
		t.Fatalf("name %q %v", name, err)
	}
	// Fresh HPKE entropy per write.
	_, g, _ := sealTest(t)
	if g.Enc == f.Enc || g.Ciphertext == f.Ciphertext {
		t.Fatal("encapsulation reused")
	}
}

// AC: SPEC-0006 AC-62
// Task: TASK-0415 NEG-01
func TestProfileRejectsForeignTamperedAndConfusedFiles(t *testing.T) {
	priv, f, plain := sealTest(t)
	foreign, err := recoveryKEM().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	ct, _ := base64url.DecodeString(f.Ciphertext)
	flip := bytes.Clone(ct)
	flip[len(flip)/2] ^= 1
	recoveryInfo := func() ProfileFile {
		// A file sealed with the recovery file's info (D10) and the
		// profile AAD must not open as a profile.
		pk, _ := recoveryKEM().NewPublicKey(priv.PublicKey().Bytes())
		enc, sender, err := hpke.NewSender(pk, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), []byte(hpkeInfo))
		if err != nil {
			t.Fatal(err)
		}
		c, err := sender.Seal(profileAAD(f.InstanceId, f.CreatedAt), plain)
		if err != nil {
			t.Fatal(err)
		}
		g := f
		g.Enc, g.Ciphertext = base64url.EncodeToString(enc), base64url.EncodeToString(c)
		return g
	}
	for name, mutate := range map[string]func(ProfileFile) (hpke.PrivateKey, ProfileFile){
		"foreign recipient key": func(g ProfileFile) (hpke.PrivateKey, ProfileFile) { return foreign, g },
		"foreign fingerprint": func(g ProfileFile) (hpke.PrivateKey, ProfileFile) {
			g.RecipientFingerprint = strings.Repeat("0", 32)
			return priv, g
		},
		"aad other instance": func(g ProfileFile) (hpke.PrivateKey, ProfileFile) {
			g.InstanceId = "ins_01m834d12we2e8b2v8d8353hd0"
			return priv, g
		},
		"aad other created_at": func(g ProfileFile) (hpke.PrivateKey, ProfileFile) {
			g.CreatedAt = "2026-12-02T10:00:01Z"
			return priv, g
		},
		"truncated ciphertext": func(g ProfileFile) (hpke.PrivateKey, ProfileFile) {
			g.Ciphertext = base64url.EncodeToString(ct[:len(ct)-1])
			return priv, g
		},
		"tag only": func(g ProfileFile) (hpke.PrivateKey, ProfileFile) {
			g.Ciphertext = base64url.EncodeToString(ct[len(ct)-16:])
			return priv, g
		},
		"tampered ciphertext": func(g ProfileFile) (hpke.PrivateKey, ProfileFile) {
			g.Ciphertext = base64url.EncodeToString(flip)
			return priv, g
		},
		"recovery-file info": func(ProfileFile) (hpke.PrivateKey, ProfileFile) { return priv, recoveryInfo() },
		"other encapsulation": func(g ProfileFile) (hpke.PrivateKey, ProfileFile) {
			_, h, _ := sealTest(t)
			g.Enc = h.Enc
			return priv, g
		},
	} {
		k, g := mutate(f)
		if out, err := OpenProfile(k, g); err == nil || out != nil {
			t.Errorf("%s: opened", name)
		}
	}
	// A recovery file never parses as a profile and vice versa.
	rec, err := json.Marshal(knownAnswer(t).File)
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(rec, new(ProfileFile)) == nil {
		t.Fatal("recovery file parsed as a profile")
	}
	prof, _ := json.Marshal(f)
	if json.Unmarshal(prof, new(File)) == nil {
		t.Fatal("profile parsed as a recovery file")
	}
}

// AC: SPEC-0006 AC-62
// Task: TASK-0415 NEG-04
func TestProfileNewerMajorVersionRefusedBeforeDecryption(t *testing.T) {
	priv, f, _ := sealTest(t)
	f.ProfileVersion = 2
	f.Ciphertext = base64url.EncodeToString(make([]byte, 64)) // never decrypted
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var back ProfileFile
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal("an older reader must still parse a newer envelope to name its version")
	}
	_, err = OpenProfile(priv, back)
	var newer NewerProfileError
	if !errors.As(err, &newer) || newer.Version != 2 || !strings.Contains(err.Error(), "needs a newer Halvo") {
		t.Fatalf("got %v", err)
	}
	// The plaintext's own version is bounded by the v1 content schema.
	plain := bytes.Replace(testContent(t, testInstance, testCreated), []byte(`"profile_version":1`), []byte(`"profile_version":2`), 1)
	if CheckProfileContent(plain) == nil {
		t.Fatal("v1 content schema accepted version 2")
	}
}

// AC: SPEC-0006 AC-63
// Task: TASK-0415 NEG-03
func TestProfileOversizedPlaintextRefusedBeforeEncryption(t *testing.T) {
	priv := fixtureKey(t)
	big := make([]byte, MaxProfilePlaintext+1)
	if _, err := SealProfile(PublicKey(priv.PublicKey().Bytes()), testInstance, testCreated, "v1.0.0", big); !errors.Is(err, ErrProfileTooLarge) {
		t.Fatalf("got %v", err)
	}
	if !errors.Is(CheckProfileContent(big), ErrProfileTooLarge) {
		t.Fatal("content check accepted 8 MiB + 1")
	}
	// Exactly at the bound still encrypts, and the file stays within 12 MiB.
	f, err := SealProfile(PublicKey(priv.PublicKey().Bytes()), testInstance, testCreated, "v1.0.0", big[:MaxProfilePlaintext])
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(f)
	if err != nil || len(b) > MaxProfileFileBytes {
		t.Fatalf("bound file: %d %v", len(b), err)
	}
}

// AC: SPEC-0006 AC-63
// Task: TASK-0415 AC-01
func TestProfileEnvelopeStrictParsing(t *testing.T) {
	_, f, _ := sealTest(t)
	good, _ := json.Marshal(f)
	for name, b := range map[string]string{
		"unknown member":  strings.Replace(string(good), `{"format"`, `{"x":"y","format"`, 1),
		"duplicate":       strings.Replace(string(good), `{"format"`, `{"format":"halvo.panel-profile/v1","format"`, 1),
		"null member":     strings.Replace(string(good), `"halvo_version":"v1.0.0"`, `"halvo_version":null`, 1),
		"missing member":  strings.Replace(string(good), `"halvo_version":"v1.0.0",`, ``, 1),
		"case folded":     strings.Replace(string(good), `"format"`, `"Format"`, 1),
		"local time":      strings.Replace(string(good), `"2026-12-02T10:00:00Z"`, `"2026-12-02T11:00:00+01:00"`, 1),
		"fraction":        strings.Replace(string(good), `"profile_version":1`, `"profile_version":1.0`, 1),
		"padded":          strings.Replace(string(good), `"enc":"`+f.Enc, `"enc":"`+f.Enc+`=`, 1),
		"version 10000":   strings.Replace(string(good), `"profile_version":1`, `"profile_version":10000`, 1),
		"instance escape": strings.Replace(string(good), testInstance, `ins_../../../etc/passwd/xxxxx`, 1),
		"trailing data":   string(good) + "{}",
	} {
		if json.Unmarshal([]byte(b), new(ProfileFile)) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := (ProfileFile{}).MarshalJSON(); err == nil {
		t.Fatal("empty envelope serialized")
	}
}

// AC: SPEC-0006 AC-67
// Task: TASK-0415 AC-03
func TestProfileNameGrammar(t *testing.T) {
	name, err := ProfileName(testInstance, "2026-12-02T10:00:00Z")
	if err != nil || name != testInstance+".20261202T100000Z.json" {
		t.Fatal(name, err)
	}
	if i, c, ok := ParseProfileName(name); !ok || i != testInstance || c != "2026-12-02T10:00:00Z" {
		t.Fatal("parse")
	}
	for _, bad := range []string{
		"", "../" + name, "a/" + name, name + "/", ".." + name, testInstance + "..json", testInstance + ".20261302T100000Z.json",
		testInstance + ".20261202T100000Z.json.tmp", ".partial-" + name, testInstance + ".20261202T250000Z.json",
		strings.ToUpper(name), testInstance + `.20261202T100000Z\.json`, "ins_01m834d12we2e8b2v8d8353hc/.20261202T100000Z.json",
	} {
		if _, _, ok := ParseProfileName(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := ProfileName(testInstance, "2026-12-02T10:00:00.5Z"); err == nil {
		t.Fatal("fractional created_at")
	}
}

func FuzzProfileFile(f *testing.F) {
	_, file, _ := sealTest(f)
	good, _ := json.Marshal(file)
	f.Add(good)
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var p ProfileFile
		if json.Unmarshal(data, &p) != nil {
			return
		}
		again, err := json.Marshal(p)
		if err != nil {
			t.Fatal("accepted file does not serialize")
		}
		var q ProfileFile
		if json.Unmarshal(again, &q) != nil || q != p {
			t.Fatal("accepted file is not stable")
		}
		if _, _, ok := ParseProfileName(mustName(t, p)); !ok {
			t.Fatal("accepted file has no D118 name")
		}
	})
}

func mustName(t *testing.T, p ProfileFile) string {
	t.Helper()
	n, err := p.Name()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// AC: SPEC-0006 AC-62
// Task: TASK-0415 AC-06
func TestOpenProfileContentChecksBinding(t *testing.T) {
	priv := fixtureKey(t)
	pub := PublicKey(priv.PublicKey().Bytes())
	good := testContent(t, testInstance, testCreated)
	f, err := SealProfile(pub, testInstance, testCreated, "v1.0.0", good)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := OpenProfileContent(priv, f); err != nil || !bytes.Equal(got, good) {
		t.Fatalf("open: %v", err)
	}
	for name, plain := range map[string][]byte{
		"other instance inside": testContent(t, "ins_01m834d12we2e8b2v8d8353hd0", testCreated),
		"other time inside":     testContent(t, testInstance, testCreated.Add(time.Second)),
		"not the v1 schema":     []byte(`{"format":"halvo.panel-profile-content/v1"}`),
	} {
		g, err := SealProfile(pub, testInstance, testCreated, "v1.0.0", plain)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := OpenProfileContent(priv, g); err == nil || out != nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
