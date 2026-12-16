package release_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// TestCatalogKeySlots: the catalog slots are the clearly marked
// placeholders, both empty, until Jonas enters his offline catalog key in a
// reviewed commit that updates this test (TASK-0619, SPEC-0012 D24). Empty
// slots fail closed.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestCatalogKeySlots(t *testing.T) {
	if release.TestKeyBuild() {
		t.Fatal("this test runs without the halvo_testkeys tag")
	}
	if release.CatalogKeys != [2]release.PublicKey{} {
		t.Fatalf("catalog key slots = %v, want both empty (placeholder until Jonas's offline key)", release.CatalogKeyIDs())
	}
	if ids := release.CatalogKeyIDs(); ids != [2]string{"", ""} {
		t.Fatalf("CatalogKeyIDs = %v", ids)
	}
	if _, err := release.NewCatalogVerifier(); !errors.Is(err, release.ErrKeysMissing) {
		t.Fatalf("NewCatalogVerifier with empty slots: err = %v, want ErrKeysMissing", err)
	}
}

// TestCatalogKeysSeparateFromReleaseKeys: the catalog verifier trusts only
// the catalog slots and the release verifier only the release slots; a
// filled catalog slot never repeats a release key.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestCatalogKeysSeparateFromReleaseKeys(t *testing.T) {
	for i, c := range release.CatalogKeys {
		for _, b := range release.BuiltinKeys {
			if !c.IsZero() && c == b {
				t.Fatalf("catalog slot %d holds the release key %s", i+1, c.KeyID())
			}
		}
	}
	relKey, catKey := releasetest.NewKey(t), releasetest.NewKey(t)
	release.SetBuiltinKeysForTest(t, [2]release.PublicKey{relKey.PublicKey()})
	release.SetCatalogKeysForTest(t, [2]release.PublicKey{catKey.PublicKey()})
	msg := []byte(`{"schema":1}`)

	cat, err := release.NewCatalogVerifier()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.VerifySigned(msg, catKey.Sign(msg), 1<<10); err != nil {
		t.Fatalf("catalog verifier, catalog key: %v", err)
	}
	if _, err := cat.VerifySigned(msg, relKey.Sign(msg), 1<<10); !errors.Is(err, release.ErrUnknownKeyID) {
		t.Fatalf("catalog verifier, release key: err = %v, want ErrUnknownKeyID", err)
	}
	if ids := release.CatalogKeyIDs(); ids != [2]string{catKey.KeyIDString(), ""} {
		t.Fatalf("CatalogKeyIDs = %v", ids)
	}

	rel, err := release.NewBuiltinVerifier()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rel.VerifySigned(msg, catKey.Sign(msg), 1<<10); !errors.Is(err, release.ErrUnknownKeyID) {
		t.Fatalf("release verifier, catalog key: err = %v, want ErrUnknownKeyID", err)
	}
}

// TestCatalogKeysTestBuild builds the package with -tags halvo_testkeys and a
// zz_testkeys.go overlay (as TestTestKeysBuild does): the catalog verifier
// of a test build trusts exactly the test keys and never a production
// catalog key, and -ldflags -X cannot set CatalogKeys.
// Task: TASK-0619 AC-03
func TestCatalogKeysTestBuild(t *testing.T) {
	root := moduleRoot(t)
	k := releasetest.NewKey(t)
	tmp := t.TempDir()
	zz := filepath.Join(tmp, "zz_testkeys.go")
	src := "//go:build halvo_testkeys\n\npackage release\n\nfunc init() { useTestBuildKeys(\"" + k.PublicKey().String() + "\") }\n"
	if err := os.WriteFile(zz, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]map[string]string{
		"Replace": {filepath.Join(root, pkgPath, "zz_testkeys.go"): zz},
	})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "go", append([]string{"test", "-count=1"}, args...)...) //nolint:gosec // fixed binary, arguments from this test
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "HALVO_TEST_EXPECT_CATALOG_KEY_IDS="+k.KeyIDString()+",")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	tagged := []string{"-tags", "halvo_testkeys", "-overlay", overlayPath, "-run", "^TestCatalogTestKeyBuildSlots$", "./" + pkgPath}
	if out, err := run(tagged...); err != nil || !strings.Contains(out, "ok") {
		t.Fatalf("tagged build with zz_testkeys.go: %v\n%s", err, out)
	}
	ldflags := "-ldflags=-X github.com/halvo/halvo/" + pkgPath + ".CatalogKeys=" + k.PublicKey().String()
	out, err := run(append([]string{ldflags}, tagged...)...)
	if err == nil || !strings.Contains(out, "cannot set with -X") {
		t.Fatalf("-ldflags -X on CatalogKeys: err = %v, want a link error\n%s", err, out)
	}
}
