package binaries

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AC: SPEC-0006 AC-43
func TestPinSecurityFloors(t *testing.T) {
	pins, e := Pins()
	if e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"restic", "rest-server", "rclone"} {
		p := pins[name]
		if e := ValidatePin(name, p, time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)); e != nil {
			t.Fatal(name, e)
		}
		p.Version = "0.0.1"
		if ValidatePin(name, p, time.Now()) == nil {
			t.Fatal("old binary accepted")
		}
	}
	for _, v := range []string{"1.74.3", "1.74.4", "1.75.2", "1.76.0-rc1", "01.76.0"} {
		p := pins["rclone"]
		p.Version = v
		if ValidatePin("rclone", p, time.Now()) == nil {
			t.Fatal(v)
		}
	}
	p := pins["rclone"]
	p.Version = "1.74.4"
	p.SecurityFloor = "1.74.4"
	if ValidatePin("rclone", p, time.Now()) == nil {
		t.Fatal("floor lowered")
	}
	p = pins["rclone"]
	p.ReleaseDate = time.Now().Format(time.DateOnly)
	if ValidatePin("rclone", p, time.Now()) == nil {
		t.Fatal("cooldown bypass")
	}
}

// AC: SPEC-0006 AC-05
func TestVerifyDescriptorCacheInvalidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restic")
	original := []byte("original binary")
	digest := sha256.Sum256(original)
	want := hex.EncodeToString(digest[:])
	if e := os.WriteFile(path, original, 0o600); e != nil {
		t.Fatal(e)
	}
	verify := func() error {
		root, e := os.OpenRoot(filepath.Dir(path))
		if e != nil {
			return e
		}
		defer func() { _ = root.Close() }()
		f, e := root.Open(filepath.Base(path))
		if e != nil {
			return e
		}
		defer func() { _ = f.Close() }()
		return verifyFile(f, want)
	}
	if e := verify(); e != nil {
		t.Fatal(e)
	}
	if e := verify(); e != nil {
		t.Fatal(e)
	}
	stat, e := os.Stat(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, []byte("modified binary"), 0o600); e != nil {
		t.Fatal(e)
	}
	if e = os.Chtimes(path, stat.ModTime(), stat.ModTime()); e != nil {
		t.Fatal(e)
	}
	if verify() == nil {
		t.Fatal("same-size content with reset mtime accepted")
	}
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	if e = os.WriteFile(replacement, original, 0o600); e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(replacement, path); e != nil {
		t.Fatal(e)
	}
	if e = verify(); e != nil {
		t.Fatal(e)
	}
	if e := Verify("restic", filepath.Join(t.TempDir(), "missing")); !errors.Is(e, ErrRequirement) {
		t.Fatal(e)
	}
	if _, e := Open("untrusted", path); e == nil {
		t.Fatal("unknown binary accepted")
	}
}

func TestAttackArchiveDoesNotExtractPaths(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range []string{"../../escape", "release/rclone"} {
		w, e := z.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = w.Write([]byte("test")); e != nil {
			t.Fatal(e)
		}
	}
	if e := z.Close(); e != nil {
		t.Fatal(e)
	}
	binary, _, e := extract(Asset{URL: "https://example.test/a.zip", Member: "release/rclone"}, b.Bytes())
	if e != nil || string(binary) != "test" {
		t.Fatal(string(binary), e)
	}
	if _, _, e = extract(Asset{URL: "https://example.test/a.zip", Member: "missing"}, b.Bytes()); e == nil {
		t.Fatal("missing member accepted")
	}
}

func TestEmbeddedRcloneNotices(t *testing.T) {
	for _, s := range []string{"Rclone MIT license", "Go 1.27.3 runtime license", "golang.org/x/crypto", "github.com/Azure/azure-sdk-for-go/sdk/azcore", "h1:"} {
		if !strings.Contains(string(rcloneNotices), s) {
			t.Fatal("missing notice", s)
		}
	}
}

// AC: SPEC-0006 AC-05
func TestArchiveVerifiedBeforeAtomicPublication(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, e := z.Create("release/restic")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.Write([]byte("binary")); e != nil {
		t.Fatal(e)
	}
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	archiveHash := sha256.Sum256(b.Bytes())
	binaryHash := sha256.Sum256([]byte("binary"))
	a := Asset{URL: "https://example.test/file.zip", Member: "release/restic", ArchiveSHA256: hex.EncodeToString(archiveHash[:]), SHA256: hex.EncodeToString(binaryHash[:])}
	dir := t.TempDir()
	if e = installArchive("restic", a, b.Bytes(), dir); e != nil {
		t.Fatal(e)
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = root.Close() }()
	before, e := root.ReadFile("restic")
	if e != nil {
		t.Fatal(e)
	}
	for _, kind := range []string{"archive", "binary"} {
		bad := a
		if kind == "archive" {
			bad.ArchiveSHA256 = strings.Repeat("0", 64)
		} else {
			bad.SHA256 = strings.Repeat("0", 64)
		}
		if installArchive("restic", bad, b.Bytes(), dir) == nil {
			t.Fatal("mismatch published")
		}
		after, e := root.ReadFile("restic")
		if e != nil || !bytes.Equal(before, after) {
			t.Fatal("verified file changed", e)
		}
	}
}
