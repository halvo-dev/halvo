package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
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
			err := scanArtifacts(dir, time.Minute, nil)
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
	if err := scanArtifacts(dir, time.Minute, nil); err == nil || !strings.Contains(err.Error(), "halvo contains a PEM PRIVATE KEY") {
		t.Fatalf("split key: %v", err)
	}
}

// An empty or missing release directory, and a link, fail closed.
//
// Task: TASK-0613 AC-01
func TestArtifactSecretScanFailsClosed(t *testing.T) {
	if err := scanArtifacts(filepath.Join(t.TempDir(), "missing"), time.Minute, nil); err == nil {
		t.Fatal("missing release directory accepted")
	}
	if err := scanArtifacts(t.TempDir(), time.Minute, nil); err == nil || !strings.Contains(err.Error(), "no release artifacts") {
		t.Fatalf("empty release directory: %v", err)
	}
	dir := t.TempDir()
	writeArtifact(t, dir, "manifest.json", []byte("{}"))
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := scanArtifacts(dir, time.Minute, nil); err == nil || !strings.Contains(err.Error(), "link: not a regular file") {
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
	if err := scanArtifacts(dir, time.Minute, nil); err == nil || !strings.Contains(err.Error(), "dpkg-deb not found") {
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
	if err := scanArtifacts(dir, time.Minute, nil); err != nil {
		t.Fatalf("clean .deb: %v", err)
	}
	writeArtifact(t, dir, "halvo_1.0.0-beta.1_debian13_amd64.deb", debPackage(t, "./etc/halvo/key.pem", testPEMKey(t)))
	if err := scanArtifacts(dir, time.Minute, nil); err == nil || !strings.Contains(err.Error(), "(--fsys-tarfile):./etc/halvo/key.pem contains a PEM PRIVATE KEY") {
		t.Fatalf("key in .deb: %v", err)
	}
}

func zipBytes(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, err := w.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// legacyTar rewrites a one-member ustar archive as a valid V7 tar: no
// "ustar" magic, recomputed header checksum.
func legacyTar(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	b := tarBytes(t, map[string][]byte{name: payload})
	clear(b[257:512])
	for i := 148; i < 156; i++ {
		b[i] = ' '
	}
	sum := 0
	for _, x := range b[:512] {
		sum += int(x)
	}
	copy(b[148:156], fmt.Sprintf("%06o\x00 ", sum))
	if h, err := tar.NewReader(bytes.NewReader(b)).Next(); err != nil || h.Name != name {
		t.Fatalf("legacy tar fixture: %v %v", h, err)
	}
	return b
}

// bzip2("clean bzip2 payload\n"), made with Python's bz2 module; the
// standard library has no bzip2 writer.
const cleanBzip2 = "425a6839314159265359b0edf40300000459800010400010003e25c0302000229a3d47a993d4f50a600037412ac13c4d3019cbf8bb9229c28485876fa018"

// Review findings 2 and 3 (TASK-0613 fix round 1): archive and compression
// formats are detected by content; ZIP members, legacy V7 tar members and
// bzip2 are scanned; formats the scan cannot open fail closed; every gzip,
// bzip2 and ZIP stream is read to its end, so a missing trailer or a wrong
// checksum fails.
//
// Task: TASK-0613 AC-01
func TestArtifactSecretScanFormats(t *testing.T) {
	key := testMinisignKey()
	clean := []byte("clean payload\n")
	gz := tarGz(t, "clean", clean)
	wrongSum := bytes.Clone(gz)
	wrongSum[len(wrongSum)-8] ^= 1
	bz, err := hex.DecodeString(cleanBzip2)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		data func(*testing.T) []byte
		want string // "" = clean
	}{
		{"clean ZIP", func(t *testing.T) []byte { return zipBytes(t, "README", clean) }, ""},
		{"key in a ZIP at the root", func(t *testing.T) []byte { return zipBytes(t, "fixture.txt", key) }, "artifact:fixture.txt contains a minisign secret key"},
		{"key in a ZIP inside a tarball", func(t *testing.T) []byte { return tarGz(t, "nested.zip", zipBytes(t, "fixture.txt", key)) }, "nested.zip:fixture.txt contains a minisign secret key"},
		{"key in a ZIP inside a ZIP", func(t *testing.T) []byte { return zipBytes(t, "inner.zip", zipBytes(t, "fixture.txt", key)) }, "inner.zip:fixture.txt contains a minisign secret key"},
		{"clean legacy V7 tar", func(t *testing.T) []byte { return legacyTar(t, "README", clean) }, ""},
		{"key in a gzip member of a legacy V7 tar", func(t *testing.T) []byte { return legacyTar(t, "nested", tarGz(t, "fixture", key)) }, "artifact:nested:fixture contains a minisign secret key"},
		{"clean bzip2", func(*testing.T) []byte { return bz }, ""},
		{"truncated bzip2", func(*testing.T) []byte { return bz[:len(bz)-6] }, "artifact"},
		{"missing gzip trailer", func(*testing.T) []byte { return gz[:len(gz)-8] }, "unexpected EOF"},
		{"wrong gzip checksum", func(*testing.T) []byte { return wrongSum }, "gzip: invalid checksum"},
		{"truncated plain gzip", func(t *testing.T) []byte { return gzipBytes(t, []byte("plain"))[:16] }, "unexpected EOF"},
		{"gzip followed by garbage", func(t *testing.T) []byte { return append(gzipBytes(t, clean), "garbage"...) }, "artifact: unexpected EOF"},
		{"xz", func(*testing.T) []byte { return []byte{0xfd, '7', 'z', 'X', 'Z', 0, 0} }, "xz data cannot be scanned"},
		{"zstd", func(*testing.T) []byte { return []byte{0x28, 0xb5, 0x2f, 0xfd, 0} }, "zstd data cannot be scanned"},
		{"7z", func(*testing.T) []byte { return []byte{'7', 'z', 0xbc, 0xaf, 0x27, 0x1c, 0} }, "7z data cannot be scanned"},
		{"rar", func(*testing.T) []byte { return []byte("Rar!\x1a\x07\x00") }, "rar data cannot be scanned"},
		{"zstd in a tar member", func(t *testing.T) []byte { return tarGz(t, "layer", []byte{0x28, 0xb5, 0x2f, 0xfd, 0}) }, "artifact:layer: zstd data cannot be scanned"},
		{"nested ar archive", func(t *testing.T) []byte { return tarGz(t, "pkg.deb", []byte("!<arch>\ndebian-binary")) }, "ar (a nested .deb) data cannot be scanned"},
		{"tar named like a package", func(t *testing.T) []byte { return tarGz(t, "fixture", key) }, "artifact:fixture contains a minisign secret key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeArtifact(t, dir, "artifact", tc.data(t))
			err := scanArtifacts(dir, time.Minute, nil)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("clean artifact rejected: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
}

// The format is decided by content, not by the name: a tarball named
// .deb is scanned as a tarball without dpkg-deb, and an ar archive at the
// root goes to dpkg-deb whatever its name.
//
// Task: TASK-0613 AC-01
func TestArtifactSecretScanIgnoresNames(t *testing.T) {
	saved := lookPath
	t.Cleanup(func() { lookPath = saved })
	lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	dir := t.TempDir()
	writeArtifact(t, dir, "halvo_1.0.0-beta.1_noble_amd64.deb", tarGz(t, "etc/key.pem", testPEMKey(t)))
	if err := scanArtifacts(dir, time.Minute, nil); err == nil || !strings.Contains(err.Error(), "etc/key.pem contains a PEM PRIVATE KEY") {
		t.Fatalf("tarball named .deb: %v", err)
	}
	dir = t.TempDir()
	writeArtifact(t, dir, "notes.txt", debPackage(t, "./usr/bin/halvo", []byte("binary")))
	if err := scanArtifacts(dir, time.Minute, nil); err == nil || !strings.Contains(err.Error(), "dpkg-deb not found") {
		t.Fatalf("ar archive named .txt: %v", err)
	}
}

// .deb packages as dpkg-deb builds them (zstd payload): a key in the
// control or data archive, or in a ZIP inside the data, fails; a clean
// package passes. Ported from the review's TestReviewDebDataAndControl.
//
// Task: TASK-0613 AC-01
func TestArtifactSecretScanDpkgBuiltDeb(t *testing.T) {
	dpkg, err := exec.LookPath("dpkg-deb")
	if err != nil {
		t.Skip("dpkg-deb is not installed on this host: the dpkg-built .deb cases of the artifact secret scan are not tested here (run them in a Linux container with dpkg)")
	}
	for _, tc := range []struct{ name, location, want string }{
		{"clean", "", ""},
		{"control", "DEBIAN/postinst", "(--ctrl-tarfile)"},
		{"data", "usr/share/fixture", "(--fsys-tarfile)"},
		{"zip in data", "usr/share/fixture.zip", "fixture.zip:fixture.txt contains a minisign secret key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, dist := t.TempDir(), t.TempDir()
			writeArtifact(t, filepath.Join(source, "DEBIAN"), "control", []byte("Package: halvo-fixture\nVersion: 1.0.0\nMaintainer: Fixture <fixture@example.invalid>\nArchitecture: all\nDescription: fixture\n"))
			if err := os.Chmod(filepath.Join(source, "DEBIAN"), 0o755); err != nil { //nolint:gosec // dpkg-deb --build requires 0755 on DEBIAN
				t.Fatal(err)
			}
			if tc.location != "" {
				data := testMinisignKey()
				if strings.HasSuffix(tc.location, ".zip") {
					data = zipBytes(t, "fixture.txt", data)
				}
				writeArtifact(t, filepath.Join(source, filepath.Dir(tc.location)), filepath.Base(tc.location), data)
				if err := os.Chmod(filepath.Join(source, tc.location), 0o755); err != nil { //nolint:gosec // dpkg-deb --build requires executable maintainer scripts
					t.Fatal(err)
				}
			}
			out, err := exec.CommandContext(t.Context(), dpkg, "-Zzstd", "--build", "--root-owner-group", source, filepath.Join(dist, "fixture.deb")).CombinedOutput() //nolint:gosec // fixed dpkg-deb verbs on test directories
			if err != nil {
				t.Fatalf("dpkg-deb --build: %v %s", err, out)
			}
			found := scanArtifacts(dist, time.Minute, nil)
			if tc.want == "" && found != nil || tc.want != "" && (found == nil || !strings.Contains(found.Error(), tc.want)) {
				t.Fatalf("scan = %v, want %q", found, tc.want)
			}
		})
	}
}

// A file reached through a hard link and a tar member behind symlink and
// hard-link entries are still scanned; the byte budget fails closed.
//
// Task: TASK-0613 AC-01
func TestArtifactSecretScanLinksAndBudget(t *testing.T) {
	dir := t.TempDir()
	writeArtifact(t, dir, "original", testMinisignKey())
	if err := os.Link(filepath.Join(dir, "original"), filepath.Join(dir, "hardlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "original")); err != nil {
		t.Fatal(err)
	}
	if err := scanArtifacts(dir, time.Minute, nil); err == nil {
		t.Fatal("hard-linked payload missed")
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	key := testMinisignKey()
	for _, h := range []*tar.Header{
		{Name: "public", Mode: 0o644, Typeflag: tar.TypeSymlink, Linkname: "target"},
		{Name: "alias", Mode: 0o644, Typeflag: tar.TypeLink, Linkname: "target"},
		{Name: "target", Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(key))},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tw.Write(key); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	writeArtifact(t, dir, "artifact.tar", b.Bytes())
	if err := scanArtifacts(dir, time.Minute, nil); err == nil || !strings.Contains(err.Error(), "artifact.tar:target contains") {
		t.Fatalf("tar link target: %v", err)
	}
	s := artifactScanner{total: scanMaxBytes - 4}
	if err := s.scanBytes(strings.NewReader("clean"), "fixture"); err == nil || !strings.Contains(err.Error(), "decompressed bytes") {
		t.Fatalf("exhausted byte budget: %v", err)
	}
}
