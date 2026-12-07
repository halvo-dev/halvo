package recovery

import (
	"bytes"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/backup"
	"github.com/halvo/halvo/internal/shared/secret"
)

// These assignments enforce the normative D90 signatures at compile time.
var (
	_ func(Secret) (hpke.PrivateKey, PublicKey, error)     = Secret.KeyPair
	_ func(hpke.PrivateKey, File) (secret.Secret, error)   = Unwrap
	_ func(PublicKey, string, secret.Secret) (File, error) = Wrap
)

func knownAnswer(t testing.TB) backup.RecoveryKnownAnswerVector {
	t.Helper()
	var v backup.RecoveryKnownAnswerVector
	if err := json.Unmarshal([]byte(backup.RecoveryKnownAnswer), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// AC: SPEC-0006 AC-03
// AC: SPEC-0006 AC-40
func TestRecoveryKnownAnswer(t *testing.T) {
	v := knownAnswer(t)
	s, err := NewSecret(bytes.NewReader(unhex(t, v.SecretHex)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Words(), v.Words) {
		t.Fatal("BIP-39 known-answer words differ")
	}
	parsed, err := ParseWords(v.Words)
	if err != nil || !parsed.entropy.Equal(s.entropy) {
		t.Fatal("BIP-39 known-answer parse differs")
	}
	ikm, err := s.ikm()
	if err != nil || len(ikm) != 32 || hex.EncodeToString(ikm) != v.IKMHex {
		t.Fatal("HKDF known-answer mismatch")
	}
	priv, pub, err := parsed.KeyPair()
	if err != nil || hex.EncodeToString(pub) != v.PublicKeyHex || pub.Fingerprint() != v.Fingerprint {
		t.Fatal("key/fingerprint known-answer mismatch")
	}
	// Verify the fixture's fixed ephemeral DeriveKeyPair independently using
	// the same public Go API; production Wrap always uses fresh HPKE entropy.
	ephemeral, err := recoveryKEM().DeriveKeyPair(unhex(t, v.EphemeralIKMHex))
	if err != nil || base64url.EncodeToString(ephemeral.PublicKey().Bytes()) != v.File.Enc {
		t.Fatal("ephemeral known-answer mismatch")
	}
	f := File(v.File)
	password, err := Unwrap(priv, f)
	if err != nil || password.Reveal() != v.Password {
		t.Fatal("HPKE known-answer decryption mismatch")
	}
	// Compare every serialized field byte for byte against the frozen wire
	// type, including enc and ciphertext. task gen additionally reproduces
	// the fixed-ephemeral ciphertext with its independent reference schedule.
	got, err := f.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(v.File)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("known-answer file differs")
	}
	var decoded File
	if err := json.Unmarshal(got, &decoded); err != nil || decoded != f {
		t.Fatal("known-answer file round trip differs")
	}
}

// AC: SPEC-0006 AC-03
func TestWordsRoundTrip1000(t *testing.T) {
	for range 1000 {
		s, err := NewSecret(nil)
		if err != nil {
			t.Fatal(err)
		}
		words := s.Words()
		if len(words) != 24 {
			t.Fatal("word count")
		}
		parsed, err := ParseWords(words)
		if err != nil || !parsed.entropy.Equal(s.entropy) {
			t.Fatal("entropy changed during round trip")
		}
		words[0] = "changed"
		if s.Words()[0] == "changed" {
			t.Fatal("Words exposes mutable state")
		}
	}
	// A second public BIP-39 vector exercises the opposite end of the list.
	s, err := NewSecret(bytes.NewReader(bytes.Repeat([]byte{255}, 32)))
	if err != nil || strings.Join(s.Words(), " ") != strings.Repeat("zoo ", 23)+"vote" {
		t.Fatal("all-one BIP-39 vector differs")
	}
}

// AC: SPEC-0006 AC-03
func TestAttackRecoveryWords(t *testing.T) {
	words := knownAnswer(t).Words
	for _, count := range []int{0, 12, 23, 25, 1000} {
		if _, err := ParseWords(make([]string, count)); err == nil {
			t.Fatalf("accepted %d words", count)
		}
	}
	for _, word := range []string{"abandon", "ART", " art", "art ", "ar", "unknown", strings.Repeat("x", 1<<20), "аrt", "art\x00"} {
		bad := slices.Clone(words)
		bad[23] = word
		if _, err := ParseWords(bad); err == nil {
			t.Fatal("accepted invalid words/checksum")
		}
	}
	for position := range words {
		for _, word := range []string{"", "zzzz", "ART"} {
			bad := slices.Clone(words)
			bad[position] = word
			if s, err := ParseWords(bad); err == nil || err.Error() != "recovery: invalid word" || s.Words() != nil {
				t.Fatal("invalid word position changed failure behavior")
			}
		}
	}
	var zero Secret
	if zero.Words() != nil {
		t.Fatal("zero secret has words")
	}
	if priv, pub, err := zero.KeyPair(); err == nil || priv != nil || pub != nil {
		t.Fatal("zero secret has a key pair")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("INPUT-MUST-NOT-APPEAR-IN-ERROR")
}

func TestEntropySource(t *testing.T) {
	for _, reader := range []io.Reader{bytes.NewReader(make([]byte, 31)), failingReader{}} {
		s, err := NewSecret(reader)
		if err == nil || s.Words() != nil || strings.Contains(err.Error(), "INPUT-MUST") {
			t.Fatal("entropy error did not fail closed")
		}
	}
	r := bytes.NewReader(make([]byte, 40))
	if _, err := NewSecret(r); err != nil || r.Len() != 8 {
		t.Fatal("NewSecret must read exactly 32 bytes")
	}
}

type observingEntropyReader struct {
	buffer []byte
	fail   bool
}

func (r *observingEntropyReader) Read(b []byte) (int, error) {
	r.buffer = b
	n := len(b)
	if r.fail {
		n /= 2
	}
	for i := range b[:n] {
		b[i] = 0x42
	}
	if r.fail {
		return n, io.ErrUnexpectedEOF
	}
	return n, nil
}

func TestEntropySourceClearsTemporaryBuffer(t *testing.T) {
	for _, fail := range []bool{false, true} {
		r := &observingEntropyReader{fail: fail}
		s, err := NewSecret(r)
		if (err != nil) != fail || !bytes.Equal(r.buffer, make([]byte, 32)) {
			t.Fatal("temporary entropy was not cleared on return")
		}
		if !fail && !bytes.Equal(s.entropy.RevealBytes(), bytes.Repeat([]byte{0x42}, 32)) {
			t.Fatal("clearing temporary entropy changed the returned secret")
		}
	}
}

func TestAttackRecoverySecretRedaction(t *testing.T) {
	s, err := NewSecret(bytes.NewReader(bytes.Repeat([]byte{0x7e}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{s, &s, struct{ hidden Secret }{s}, struct{ Value Secret }{s}} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			out := fmt.Sprintf(format, value)
			if strings.Contains(out, strings.Repeat("7e", 16)) || strings.Contains(out, strings.Repeat("~", 16)) || strings.Contains(out, s.Words()[0]) {
				t.Fatal("fmt exposed secret entropy/words")
			}
		}
	}
	for _, marshal := range []func() ([]byte, error){s.MarshalJSON, s.MarshalText} {
		b, err := marshal()
		if err != nil || !bytes.Contains(b, []byte(secret.Redacted)) {
			t.Fatal("serialization does not redact")
		}
	}
	if s.String() != secret.Redacted || s.GoString() != secret.Redacted {
		t.Fatal("string methods do not redact")
	}
	var out bytes.Buffer
	slog.New(slog.NewJSONHandler(&out, nil)).Info("test", "recovery", s)
	if !strings.Contains(out.String(), secret.Redacted) || strings.Contains(out.String(), s.Words()[0]) {
		t.Fatal("slog does not redact")
	}
}

// AC: SPEC-0006 AC-41
func TestWordListProvenance(t *testing.T) {
	const commit = "0d1b892ddb21c22def4af4541bfed7a2a3480e4a"
	const hash = "2f5eed53a4727b4bf8880d8f3f199efc90e58503646d9ff8eff3a2ed3b24dbda"
	h := sha256.Sum256([]byte(english))
	if hex.EncodeToString(h[:]) != hash || len(wordList) != 2048 || !slices.IsSorted(wordList) || wordList[0] != "abandon" || wordList[2047] != "zoo" {
		t.Fatal("word list does not match pinned upstream bytes")
	}
	for i, word := range wordList {
		if (i > 0 && wordList[i-1] == word) || len(word) < 3 || len(word) > 8 || strings.Trim(word, "abcdefghijklmnopqrstuvwxyz") != "" {
			t.Fatal("invalid word-list entry")
		}
	}
	b, err := os.ReadFile("wordlist.source.json")
	if err != nil {
		t.Fatal(err)
	}
	var source map[string]string
	if err := json.Unmarshal(b, &source); err != nil || source["commit"] != commit || source["sha256"] != hash || source["license"] != "MIT" || source["path"] != "bip-0039/english.txt" || source["url"] != "https://raw.githubusercontent.com/bitcoin/bips/"+commit+"/bip-0039/english.txt" {
		t.Fatal("source metadata differs")
	}
	license, err := os.ReadFile("LICENSE.bip39")
	if err != nil || !bytes.Contains(license, []byte("Permission is hereby granted, free of charge")) || !bytes.Contains(license, []byte("THE SOFTWARE IS PROVIDED \"AS IS\"")) || !bytes.Contains(license, []byte(commit)) {
		t.Fatal("word-list license text missing")
	}
	doc, err := os.ReadFile("../../../docs/licenses.md")
	if err != nil || !bytes.Contains(doc, []byte("BIP-39 English word list")) || !bytes.Contains(doc, []byte(commit)) || !bytes.Contains(doc, []byte(hash)) || !bytes.Contains(doc, []byte("LICENSE.bip39")) {
		t.Fatal("license inventory missing provenance")
	}
}

// AC: SPEC-0006 AC-40
func TestFingerprint(t *testing.T) {
	for _, p := range []PublicKey{nil, make([]byte, 31), make([]byte, 33)} {
		if p.Fingerprint() != "" {
			t.Fatal("invalid key has fingerprint")
		}
	}
	p := PublicKey(bytes.Repeat([]byte{1}, 32))
	h := sha256.Sum256(p)
	if got := p.Fingerprint(); len(got) != 32 || got != hex.EncodeToString(h[:16]) {
		t.Fatal("fingerprint encoding differs")
	}
}

// AC: SPEC-0006 AC-03
func TestRecoveryRejectsEveryChecksumBitChange(t *testing.T) {
	words := knownAnswer(t).Words
	last := slices.Index(wordList, words[23])
	if last < 0 {
		t.Fatal("known-answer word missing from dictionary")
	}
	// The final word contains three entropy bits and all eight checksum
	// bits. Flip each checksum bit without changing the entropy.
	for bit := range 8 {
		changed := slices.Clone(words)
		changed[23] = wordList[last^(1<<bit)]
		got, err := ParseWords(changed)
		if err == nil || err.Error() != "recovery: invalid checksum" || got.Words() != nil {
			t.Fatalf("checksum bit %d accepted or returned entropy", bit)
		}
	}
	if _, err := ParseWords(words); err != nil {
		t.Fatal("rejected unchanged known-answer words")
	}
}
