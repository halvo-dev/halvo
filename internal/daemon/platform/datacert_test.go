package platform

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeCert(t *testing.T, dir string, mod time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "node"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err = os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{certFile, keyFile} {
		if err = os.Chtimes(f, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	leaf, _ := x509.ParseCertificate(der)
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	return sum[:]
}

// SPEC-0011 D40: the served certificate and the reported SPKI follow the
// certificate files; a key change triggers a reconnect (a new Hello), an
// unchanged or unreadable pair keeps the current certificate.
func TestDataCertReload(t *testing.T) {
	dir := t.TempDir()
	first := writeCert(t, dir, time.Now().Add(-time.Hour))
	d, err := loadDataCert(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	changes := 0
	d.onChange = func() { changes++ }
	if !bytes.Equal(d.SPKI(), first) || len(d.SPKI()) != 32 {
		t.Fatal("SPKI of the loaded certificate")
	}
	d.check()
	if changes != 0 {
		t.Fatal("an unchanged certificate reconnected")
	}
	second := writeCert(t, dir, time.Now())
	d.check()
	if changes != 1 || !bytes.Equal(d.SPKI(), second) {
		t.Fatal("rotation not picked up", changes)
	}
	served, err := d.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := spkiSHA256(served); !bytes.Equal(got, second) {
		t.Fatal("old certificate served")
	}
	if err = os.WriteFile(filepath.Join(dir, "tls.crt"), []byte("garbage"), 0600); err != nil {
		t.Fatal(err)
	}
	d.check()
	if changes != 1 || !bytes.Equal(d.SPKI(), second) {
		t.Fatal("a broken file replaced the certificate")
	}
}
