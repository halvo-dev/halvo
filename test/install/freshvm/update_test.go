package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseHandoverReadsWhatHandoverTextWrites(t *testing.T) {
	f := &flow{ //nolint:gosec // fixed fake credentials of a unit test
		panelURL: "https://203.0.113.7", fingerprint: "AB:CD", user: "admin", mail: "admin@example.com",
		password: "fresh-vm-pass", totpSecret: "JBSWY3DPEHPK3PXP", recovery: []string{"r1", "r2"},
	}
	text, err := f.handoverText()
	if err != nil {
		t.Fatal(err)
	}
	h, err := parseHandover(text)
	if err != nil {
		t.Fatal(err)
	}
	want := handoverLogin{ //nolint:gosec // fixed fake credentials of a unit test
		panelURL: "https://203.0.113.7/", fingerprint: "AB:CD", user: "admin", password: "fresh-vm-pass", totpSecret: "JBSWY3DPEHPK3PXP"}
	if h != want {
		t.Fatalf("got %+v, want %+v", h, want)
	}
}

func TestParseHandoverErrorNeverQuotesTheFile(t *testing.T) {
	_, err := parseHandover("Password:    secret-value-123\n")
	if err == nil {
		t.Fatal("want an error for a file without fingerprint, username and TOTP secret")
	}
	if strings.Contains(err.Error(), "secret-value-123") {
		t.Fatalf("error leaks the password: %v", err)
	}
}

func TestTLSCertReusesThePersistentCA(t *testing.T) {
	caDir, a, b := t.TempDir()+"/ca", t.TempDir(), t.TempDir()
	for _, dir := range []string{a, b} {
		if err := runTLSCert([]string{"-dir", dir, "-ip", "127.0.0.1", "-ca-dir", caDir}); err != nil {
			t.Fatal(err)
		}
	}
	caA, _ := os.ReadFile(filepath.Join(a, "ca.pem")) //nolint:gosec // the test's temp dir
	caB, _ := os.ReadFile(filepath.Join(b, "ca.pem")) //nolint:gosec // the test's temp dir
	if len(caA) == 0 || !bytes.Equal(caA, caB) {
		t.Fatal("the second build did not reuse the persistent CA")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caA) {
		t.Fatal("ca.pem is not a certificate")
	}
	for _, dir := range []string{a, b} {
		pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "server.pem"), filepath.Join(dir, "server.key"))
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool}); err != nil {
			t.Fatalf("%s: server certificate does not verify against the persistent CA: %v", dir, err)
		}
	}
	if st, err := os.Stat(filepath.Join(caDir, "ca.key")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("ca.key mode: %v %v", st.Mode(), err)
	}
}
