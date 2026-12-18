package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testPEMKey generates a throwaway private key at test time, so no key
// material is committed.
func testPEMKey(t *testing.T) []byte {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

// testMinisignKey has the shape of a minisign secret key file (comment line
// and the base64 prefix of an encrypted key); it is not a usable key.
func testMinisignKey() []byte {
	// Assembled at run time, like the markers of
	// TestNoPrivateKeyMaterialInRepository, so this file does not match.
	return []byte("untrusted comment: minisign encrypted " + "secret key\n" + "RWRTY0" + "Iy" + strings.Repeat("A", 150) + "\n")
}

func tarBytes(t *testing.T, members map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for name, data := range members {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	gw := gzip.NewWriter(&b)
	if _, err := gw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func tarGz(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	return gzipBytes(t, tarBytes(t, map[string][]byte{name: data, "halvo/bin/halvo": []byte("\x7fELF binary")}))
}

// ociArchive is a docker/OCI image archive whose one layer is a gzip tar.
func ociArchive(t *testing.T, member string, data []byte) []byte {
	t.Helper()
	layer := gzipBytes(t, tarBytes(t, map[string][]byte{member: data}))
	return tarBytes(t, map[string][]byte{
		"oci-layout":         []byte(`{"imageLayoutVersion":"1.0.0"}`),
		"index.json":         []byte(`{"schemaVersion":2}`),
		"blobs/sha256/layer": layer,
	})
}

// debPackage writes a .deb (ar archive with gzip control and data tars), as
// dpkg-deb reads it.
func debPackage(t *testing.T, member string, data []byte) []byte {
	t.Helper()
	control := gzipBytes(t, tarBytes(t, map[string][]byte{"./control": []byte("Package: halvo\nVersion: 1.0.0~beta.1\nArchitecture: amd64\nMaintainer: Halvo <dev@halvo.dev>\nDescription: fixture\n")}))
	payload := gzipBytes(t, tarBytes(t, map[string][]byte{member: data}))
	var b bytes.Buffer
	b.WriteString("!<arch>\n")
	for _, m := range []struct {
		name string
		data []byte
	}{{"debian-binary", []byte("2.0\n")}, {"control.tar.gz", control}, {"data.tar.gz", payload}} {
		fmt.Fprintf(&b, "%-16s%-12d%-6d%-6d%-8s%-10d`\n", m.name, 0, 0, 0, "100644", len(m.data))
		b.Write(m.data)
		if len(m.data)%2 == 1 {
			b.WriteByte('\n')
		}
	}
	return b.Bytes()
}

func writeArtifact(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Negative case 1 (secret in the artifacts): a private key in a tarball
// member, an OCI image layer, a .deb payload or a plain file fails; a clean
// release passes.
//
// Task: TASK-0613 AC-01
func TestArtifactSecretScan(t *testing.T) {
	clean := []byte("PRIVATE KEY mentioned in a message\n-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEA\n-----END PUBLIC KEY-----\n")
	cases := []struct {
		name, file string
		data       func(*testing.T) []byte
		want       string
	}{
		{"clean control", "halvo_1.0.0-beta.1_linux_amd64.tar.gz", func(t *testing.T) []byte { return tarGz(t, "halvo/README", clean) }, ""},
		{"tarball member", "halvo_1.0.0-beta.1_linux_amd64.tar.gz", func(t *testing.T) []byte { return tarGz(t, "halvo/etc/key.pem", testPEMKey(t)) }, "halvo_1.0.0-beta.1_linux_amd64.tar.gz:halvo/etc/key.pem contains a PEM PRIVATE KEY"},
		{"OCI layer", "halvo-panel_1.0.0-beta.1_linux_amd64.tar", func(t *testing.T) []byte { return ociArchive(t, "srv/halvo/id_ed25519", testPEMKey(t)) }, "blobs/sha256/layer:srv/halvo/id_ed25519 contains a PEM PRIVATE KEY"},
		{"minisign key in a plain file", "manifest.json", func(*testing.T) []byte { return testMinisignKey() }, "manifest.json contains a minisign secret key"},
		{"zstd data fails closed", "blob.zst", func(*testing.T) []byte { return []byte{0x28, 0xb5, 0x2f, 0xfd, 0, 0} }, "zstd data cannot be scanned"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeArtifact(t, dir, "manifest.sigs", []byte("{}"))
			writeArtifact(t, dir, tc.file, tc.data(t))
			err := scanArtifacts(dir, time.Minute)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("clean release rejected: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "MC4CAQAw") {
				t.Fatal("the report must not print key material")
			}
		})
	}
}

// A key that straddles two read chunks is still found.
//
// Task: TASK-0613 AC-01
func TestArtifactSecretScanAcrossChunks(t *testing.T) {
	dir := t.TempDir()
	data := append(bytes.Repeat([]byte{0}, scanChunk+scanCarry-100), testPEMKey(t)...)
	writeArtifact(t, dir, "halvo", data)
	if err := scanArtifacts(dir, time.Minute); err == nil || !strings.Contains(err.Error(), "halvo contains a PEM PRIVATE KEY") {
		t.Fatalf("split key: %v", err)
	}
}

// An empty or missing release directory, and a link, fail closed.
//
// Task: TASK-0613 AC-01
func TestArtifactSecretScanFailsClosed(t *testing.T) {
	if err := scanArtifacts(filepath.Join(t.TempDir(), "missing"), time.Minute); err == nil {
		t.Fatal("missing release directory accepted")
	}
	if err := scanArtifacts(t.TempDir(), time.Minute); err == nil || !strings.Contains(err.Error(), "no release artifacts") {
		t.Fatalf("empty release directory: %v", err)
	}
	dir := t.TempDir()
	writeArtifact(t, dir, "manifest.json", []byte("{}"))
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := scanArtifacts(dir, time.Minute); err == nil || !strings.Contains(err.Error(), "link: not a regular file") {
		t.Fatalf("link: %v", err)
	}
}

// Without dpkg-deb a .deb fails closed and the message names the tool.
//
// Task: TASK-0613 AC-01
func TestArtifactSecretScanNeedsDpkgDeb(t *testing.T) {
	saved := lookPath
	t.Cleanup(func() { lookPath = saved })
	lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	dir := t.TempDir()
	writeArtifact(t, dir, "halvo_1.0.0-beta.1_debian13_amd64.deb", debPackage(t, "./usr/bin/halvo", []byte("binary")))
	if err := scanArtifacts(dir, time.Minute); err == nil || !strings.Contains(err.Error(), "dpkg-deb not found") {
		t.Fatalf("missing dpkg-deb: %v", err)
	}
}

// A private key in a .deb payload fails; a clean .deb passes. Needs the
// system dpkg-deb, as the scan itself does.
//
// Task: TASK-0613 AC-01
func TestArtifactSecretScanDeb(t *testing.T) {
	if _, err := exec.LookPath("dpkg-deb"); errors.Is(err, exec.ErrNotFound) || err != nil {
		t.Skip("dpkg-deb is not installed on this host: the .deb case of the artifact secret scan is not tested here (it runs where dpkg is installed, e.g. the Linux CI runners)")
	}
	dir := t.TempDir()
	writeArtifact(t, dir, "halvo_1.0.0-beta.1_debian13_amd64.deb", debPackage(t, "./usr/bin/halvo", []byte("binary")))
	if err := scanArtifacts(dir, time.Minute); err != nil {
		t.Fatalf("clean .deb: %v", err)
	}
	writeArtifact(t, dir, "halvo_1.0.0-beta.1_debian13_amd64.deb", debPackage(t, "./etc/halvo/key.pem", testPEMKey(t)))
	if err := scanArtifacts(dir, time.Minute); err == nil || !strings.Contains(err.Error(), "(--fsys-tarfile):./etc/halvo/key.pem contains a PEM PRIVATE KEY") {
		t.Fatalf("key in .deb: %v", err)
	}
}
