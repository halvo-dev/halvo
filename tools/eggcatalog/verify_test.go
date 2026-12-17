package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// firstEgg returns the path of the first egg file of a built tree.
func firstEgg(t *testing.T, dir string) string {
	t.Helper()
	vt, err := verifyTree(treeCheck{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	e := vt.Index.Eggs[0]
	return filepath.Join(dir, filepath.FromSlash(eggPath(e.ID, e.SHA256)))
}

// TestVerifySigned: `verify` accepts a tree signed with the catalog key and
// refuses a tampered index, a tampered egg file, a stripped signature, a
// foreign key and an expired index, with the panel's checks.
// Task: TASK-0619 AC-03
func TestVerifySigned(t *testing.T) {
	key := releasetest.NewKey(t)
	check, err := eggindex.NewCatalogChecker(key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	fresh := func(t *testing.T) string {
		t.Helper()
		dir := buildTree(t, testIssued)
		signTree(t, dir, key)
		return dir
	}
	if _, err := verifyTree(treeCheck{Dir: fresh(t), Check: check, Now: testNow}); err != nil {
		t.Fatalf("signed tree: %v", err)
	}
	for name, c := range map[string]struct {
		mod  func(t *testing.T, dir string)
		now  string
		want string
	}{
		"tampered index": {mod: func(t *testing.T, dir string) {
			p := filepath.Join(dir, indexName)
			data, _ := os.ReadFile(p) //nolint:gosec // test tree
			writeFile(t, p, strings.Replace(string(data), `"name": "Paper"`, `"name": "Paqer"`, 1))
		}, want: "signature_invalid"},
		"tampered egg file": {mod: func(t *testing.T, dir string) {
			p := firstEgg(t, dir)
			data, _ := os.ReadFile(p) //nolint:gosec // test tree
			writeFile(t, p, strings.Replace(string(data), `"stop_timeout_seconds":`, `"stop_timeout_seconds": `, 1))
		}, want: "egg_sha256_mismatch"},
		"stripped signature": {mod: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, sigsName)); err != nil {
				t.Fatal(err)
			}
		}, want: "no such file"},
		"empty signature document": {mod: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, sigsName), `{"signatures":[]}`)
		}, want: "signature_invalid"},
		"foreign key": {mod: func(t *testing.T, dir string) { signTree(t, dir, releasetest.NewKey(t)) }, want: "signature_invalid"},
		"expired":     {now: "2026-12-31T00:00:00Z", want: "index_expired"},
		"stray file":  {mod: func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, "eggs", "README"), "x") }, want: "not part of a catalog"},
		"unlisted egg": {mod: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "eggs", "extra", strings.Repeat("a", 64)+".json"), "{}")
		}, want: "not listed"},
		"missing egg": {mod: func(t *testing.T, dir string) {
			if err := os.Remove(firstEgg(t, dir)); err != nil {
				t.Fatal(err)
			}
		}, want: "is missing"},
		"symlink": {mod: func(t *testing.T, dir string) {
			if err := os.Symlink("/etc/passwd", filepath.Join(dir, "eggs", "link")); err != nil {
				t.Fatal(err)
			}
		}, want: "symlinks"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := fresh(t)
			if c.mod != nil {
				c.mod(t, dir)
			}
			now := testNow
			if c.now != "" {
				var err error
				if now, err = parseTime("now", c.now, true); err != nil {
					t.Fatal(err)
				}
			}
			_, err := verifyTree(treeCheck{Dir: dir, Check: check, Now: now})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	// Another base URL than the one in the index is refused.
	if _, err := verifyTree(treeCheck{Dir: fresh(t), BaseURL: "https://mirror.example", Check: check, Now: testNow}); err == nil || !strings.Contains(err.Error(), "egg_url") {
		t.Fatalf("other base URL: %v", err)
	}
}
