package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// treeBytes maps every file of a tree to its content.
func treeBytes(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p) //nolint:gosec // test tree
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestBuildCatalog: the checked-in catalog builds into a valid index and
// egg files; every egg imports through the SPEC-0002 importer without
// errors; every bundled default egg is in it (a new one joins without a
// code change); two builds with the same inputs and flags are
// byte-identical, also over an earlier build in the same directory.
// Task: TASK-0619 AC-01
// AC: SPEC-0012 AC-10
func TestBuildCatalog(t *testing.T) {
	a := buildTree(t, testIssued)
	b := buildTree(t, testIssued)
	ta, tb := treeBytes(t, a), treeBytes(t, b)
	if len(ta) != len(tb) {
		t.Fatalf("builds differ in their files: %d against %d", len(ta), len(tb))
	}
	for p, c := range ta {
		if tb[p] != c {
			t.Fatalf("%s differs between two builds with the same flags", p)
		}
	}
	vt, err := verifyTree(treeCheck{Dir: a})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	ids := make([]string, 0, len(vt.Index.Eggs))
	for _, e := range vt.Index.Eggs {
		ids = append(ids, e.ID)
		res, err := importer.Import(vt.Eggs[eggPath(e.ID, e.SHA256)], importer.Options{})
		if err != nil || res.ErrorCount != 0 || res.Format != importer.FormatHalvo {
			t.Fatalf("%s: import: %v, %d errors, format %s", e.ID, err, res.ErrorCount, res.Format)
		}
	}
	for _, name := range defaults.Names {
		if !slices.Contains(ids, strings.TrimSuffix(name, ".json")) {
			t.Fatalf("bundled egg %s is not in the catalog (ids %v)", name, ids)
		}
	}
	if vt.Index.IssuedAt != testIssued || vt.Index.ExpiresAt != testIssued.Add(30*24*time.Hour) {
		t.Fatalf("dates %s / %s", vt.Index.IssuedAt, vt.Index.ExpiresAt)
	}
	// Building again into the same directory replaces the earlier tree.
	if err := build(t.Context(), buildOptions{Catalog: repoCatalog, Out: a, IssuedAt: testIssued}); err != nil {
		t.Fatalf("rebuild into the same directory: %v", err)
	}
	for p, c := range treeBytes(t, a) {
		if tb[p] != c {
			t.Fatalf("%s differs after a rebuild into the same directory", p)
		}
	}
	// The default base URL of verify, sign and check-live is the catalog's.
	cf, _, err := loadCatalog(repoCatalog)
	if err != nil {
		t.Fatal(err)
	}
	if cf.BaseURL != defaultBaseURL {
		t.Fatalf("catalog.yaml base_url %s, the tool's default is %s", cf.BaseURL, defaultBaseURL)
	}
}

// TestBuildRefuses: the build refuses every input that would break an
// eggindex rule or a catalog rule.
// Task: TASK-0619 AC-02
// AC: SPEC-0012 AC-10
func TestBuildRefuses(t *testing.T) {
	const head = "schema: 1\nbase_url: https://eggs.halvo.dev\n"
	vanilla := curatedEgg(t, nil)
	longDesc := curatedEgg(t, func(m map[string]any) { m["description"] = strings.Repeat("A long description. ", 200) })
	many := func(n int, file string) string {
		var b strings.Builder
		b.WriteString(head + "eggs:\n")
		for i := range n {
			fmt.Fprintf(&b, "  - {id: egg-%04d, file: %s, license: MIT}\n", i, file)
		}
		return b.String()
	}
	for name, c := range map[string]struct {
		catalog string
		files   map[string]string
		issued  time.Time
		expires time.Time
		want    string
	}{
		"entry count above 1000":        {catalog: many(eggindex.MaxEntries+1, "e.json"), files: map[string]string{"e.json": vanilla}, want: "at most 1000"},
		"index above 1 MiB":             {catalog: many(300, "e.json"), files: map[string]string{"e.json": longDesc}, want: "index.json would be"},
		"http base URL":                 {catalog: "schema: 1\nbase_url: http://eggs.halvo.dev\neggs: [{id: a, file: e.json, license: MIT}]\n", files: map[string]string{"e.json": vanilla}, want: "absolute https URL"},
		"base URL with query":           {catalog: "schema: 1\nbase_url: https://eggs.halvo.dev?x=1\neggs: [{id: a, file: e.json, license: MIT}]\n", files: map[string]string{"e.json": vanilla}, want: "absolute https URL"},
		"base URL with user":            {catalog: "schema: 1\nbase_url: https://u@eggs.halvo.dev\neggs: [{id: a, file: e.json, license: MIT}]\n", files: map[string]string{"e.json": vanilla}, want: "absolute https URL"},
		"validity above 30 days":        {catalog: head + "eggs: [{id: a, file: e.json, license: MIT}]\n", files: map[string]string{"e.json": vanilla}, expires: testIssued.Add(30*24*time.Hour + time.Second), want: "more than 30 days"},
		"expires before issued":         {catalog: head + "eggs: [{id: a, file: e.json, license: MIT}]\n", files: map[string]string{"e.json": vanilla}, expires: testIssued, want: "not after issued_at"},
		"import errors":                 {catalog: head + "eggs: [{id: a, file: e.json, license: MIT}]\n", files: map[string]string{"e.json": curatedEgg(t, func(m map[string]any) { m["default_port"] = 80 })}, want: "import: 1 errors"},
		"source above the import limit": {catalog: head + "eggs: [{id: a, file: e.json, license: MIT}]\n", files: map[string]string{"e.json": strings.Repeat(" ", importer.MaxSourceBytes+1)}, want: "larger than"},
		"not an egg":                    {catalog: head + "eggs: [{id: a, file: e.json, license: MIT}]\n", files: map[string]string{"e.json": `{"hello":"world"}`}, want: "import:"},
		"invalid id":                    {catalog: head + "eggs: [{id: Paper, file: e.json, license: MIT}]\n", files: map[string]string{"e.json": vanilla}, want: "id must match"},
		"duplicate id":                  {catalog: head + "eggs: [{id: a, file: e.json, license: MIT}, {id: a, file: e.json, license: MIT}]\n", files: map[string]string{"e.json": vanilla}, want: "duplicate id"},
		"unknown license":               {catalog: head + "eggs: [{id: a, file: e.json, license: Proprietary}]\n", files: map[string]string{"e.json": vanilla}, want: "license"},
		"two sources":                   {catalog: head + "eggs: [{id: a, file: e.json, bundled: paper.json, license: MIT}]\n", files: map[string]string{"e.json": vanilla}, want: "exactly one of"},
		"file outside the catalog":      {catalog: head + "eggs: [{id: a, file: ../e.json, license: MIT}]\n", want: "below the catalog"},
		"unpinned upstream":             {catalog: head + "eggs: [{id: a, upstream: {url: 'https://raw.githubusercontent.com/o/r/main/egg.json', sha256: '" + strings.Repeat("a", 64) + "'}, license: MIT}]\n", want: "40-hex commit"},
		"bad tag":                       {catalog: head + "eggs: [{id: a, file: e.json, license: MIT, tags: ['" + strings.Repeat("t", 33) + "']}]\n", files: map[string]string{"e.json": vanilla}, want: "entry_invalid"},
		"unknown field":                 {catalog: head + "egs: []\n", want: "not found"},
		"empty catalog":                 {catalog: head + "eggs: []\n", want: "lists no egg"},
	} {
		t.Run(name, func(t *testing.T) {
			path := catalogWith(t, c.catalog, c.files)
			issued := c.issued
			if issued.IsZero() {
				issued = testIssued
			}
			out := filepath.Join(t.TempDir(), "out")
			err := build(t.Context(), buildOptions{Catalog: path, Out: out, IssuedAt: issued, ExpiresAt: c.expires})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to mention %q", err, c.want)
			}
			if _, err := os.Stat(filepath.Join(out, indexName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a refused build wrote %s", indexName)
			}
		})
	}
}

// TestBuildUpstream: an upstream egg pinned to a commit is fetched once,
// checked against its SHA-256, imported (a community PTDL egg becomes
// halvo.egg/v1) and cached; a different SHA-256 is refused.
// Task: TASK-0619 AC-01
func TestBuildUpstream(t *testing.T) {
	// A clean community egg of the importer corpus (TASK-0017).
	src, err := os.ReadFile("../../internal/panel/eggs/importer/testdata/corpus/pelican-eggs-minecraft--java--paper--pterodactyl-egg-paper.json")
	if err != nil {
		t.Fatal(err)
	}
	url := "https://raw.githubusercontent.com/owner/eggs/" + strings.Repeat("0", 40) + "/paper/egg-paper.json"
	calls := 0
	fetch := func(_ context.Context, u string, limit int64) ([]byte, error) {
		calls++
		if u != url || int64(len(src)) > limit {
			return nil, fmt.Errorf("unexpected fetch %s", u)
		}
		return src, nil
	}
	cat := func(sum string) string {
		return catalogWith(t, "schema: 1\nbase_url: https://eggs.halvo.dev\neggs:\n  - id: community-paper\n    upstream: {url: '"+url+"', sha256: '"+sum+"'}\n    license: MIT\n    tags: [minecraft]\n", nil)
	}
	cache := t.TempDir()
	out := filepath.Join(t.TempDir(), "out")
	opts := buildOptions{Catalog: cat(sha256String(src)), Out: out, IssuedAt: testIssued, CacheDir: cache, Fetch: fetch}
	if err := build(t.Context(), opts); err != nil {
		t.Fatalf("build: %v", err)
	}
	if err := build(t.Context(), opts); err != nil || calls != 1 {
		t.Fatalf("second build: %v, %d fetches (want 1, the cache)", err, calls)
	}
	vt, err := verifyTree(treeCheck{Dir: out})
	if err != nil {
		t.Fatal(err)
	}
	if e := vt.Index.Eggs[0]; e.Format != importer.FormatHalvo || !slices.Equal(e.Tags, []string{"minecraft"}) {
		t.Fatalf("entry %+v", e)
	}
	opts.Catalog, opts.CacheDir = cat(strings.Repeat("b", 64)), ""
	if err := build(t.Context(), opts); err == nil || !strings.Contains(err.Error(), "differs from the pinned") {
		t.Fatalf("wrong pin: err = %v", err)
	}
}

// TestBuildOutGuard: an OUT that holds anything but an earlier catalog
// build is refused and left alone.
func TestBuildOutGuard(t *testing.T) {
	out := t.TempDir()
	writeFile(t, filepath.Join(out, "notes.txt"), "keep me")
	err := build(t.Context(), buildOptions{Catalog: repoCatalog, Out: out, IssuedAt: testIssued})
	if err == nil || !strings.Contains(err.Error(), "refusing to replace") {
		t.Fatalf("err = %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(out, "notes.txt")); err != nil || !bytes.Equal(data, []byte("keep me")) { //nolint:gosec // test file
		t.Fatalf("notes.txt changed: %v", err)
	}
}
