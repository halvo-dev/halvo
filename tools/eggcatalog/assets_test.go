package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

const catalogDoc = "../../docs/release/egg-catalog.md"

// TestAssets: assets verifies the signed tree and writes every file under
// its flat release asset name; the documented Cloudflare redirects map
// every URL of the catalog (index, signature, each egg_url) to exactly
// that asset.
// Task: TASK-0619 AC-05
func TestAssets(t *testing.T) {
	key := releasetest.NewKey(t)
	check, err := eggindex.NewCatalogChecker(key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	dir := buildTree(t, testIssued)
	out := filepath.Join(t.TempDir(), "assets")
	var stdout bytes.Buffer
	o := assetsOptions{Dir: dir, Out: out, Check: check, Now: func() time.Time { return testNow }, Stdout: &stdout}
	if err := assets(o); err == nil || !strings.Contains(err.Error(), sigsName) {
		t.Fatalf("unsigned tree: err = %v", err)
	}
	signTree(t, dir, key)
	if err := assets(o); err != nil {
		t.Fatalf("assets: %v", err)
	}
	vt, err := verifyTree(treeCheck{Dir: dir, Check: check, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	urls := []string{defaultBaseURL + "/" + indexName, defaultBaseURL + "/" + sigsName}
	for _, e := range vt.Index.Eggs {
		urls = append(urls, e.EggURL)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(urls) {
		t.Fatalf("%d assets for %d catalog URLs", len(entries), len(urls))
	}
	for _, u := range urls {
		name := redirectAsset(strings.TrimPrefix(u, defaultBaseURL))
		tree := strings.TrimPrefix(u, defaultBaseURL+"/")
		want, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(tree))) //nolint:gosec // test tree
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(out, name)) //nolint:gosec // test assets
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s → asset %q: %v", u, name, err)
		}
	}
	if !strings.Contains(stdout.String(), "gh release upload egg-catalog --repo halvo-dev/halvo --clobber "+out+"/egg-*.json") {
		t.Fatalf("assets does not print the upload order:\n%s", stdout.String())
	}
	if err := assets(o); err == nil || !strings.Contains(err.Error(), "new or empty") {
		t.Fatalf("assets into a used directory: %v", err)
	}
}

// TestDocsHostLayout: docs/release/egg-catalog.md documents the redirect
// rules redirectAsset implements, the re-sign cadence and the offline
// signing steps.
// Task: TASK-0619 AC-05
// AC: SPEC-0012 AC-10
func TestDocsHostLayout(t *testing.T) {
	raw, err := os.ReadFile(catalogDoc)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	for _, want := range []string{
		"| `https://eggs.halvo.dev/index.json*` | `https://github.com/halvo-dev/halvo/releases/download/egg-catalog/index.json${1}` |",
		"| `https://eggs.halvo.dev/eggs/*/*` | `https://github.com/halvo-dev/halvo/releases/download/egg-catalog/egg-${1}-${2}` |",
		"halvo-sign",
		"eggcatalog sign",
		"gh attestation verify",
		"every 30 days",
		"task eggcatalog:build",
		"task eggcatalog:verify",
		"task eggcatalog:check-live",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("%s does not contain %q", catalogDoc, want)
		}
	}
	for _, p := range []string{"/index.json", "/index.json.sigs", "/eggs/paper/" + strings.Repeat("a", 64) + ".json"} {
		if redirectAsset(p) == "" {
			t.Errorf("%s has no redirect", p)
		}
	}
	if redirectAsset("/other") != "" {
		t.Error("/other is redirected")
	}
}
