package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// File names of a catalog tree (host layout: /index.json, /index.json.sigs,
// /eggs/<id>/<sha256>.json).
const (
	indexName = "index.json"
	sigsName  = "index.json.sigs"
)

// treeCheck is what verifyTree checks.
type treeCheck struct {
	Dir     string
	BaseURL string
	// Check verifies index.json.sigs with the panel's checker; nil checks
	// an unsigned tree (a fresh build or the CI artifact): no signature
	// and no freshness check.
	Check eggindex.Checker
	Now   time.Time
	// SigsPath is the signature document ("" = <Dir>/index.json.sigs).
	SigsPath string
}

// verifiedTree is a tree that passed verifyTree.
type verifiedTree struct {
	Index      *eggindex.Index
	IndexBytes []byte
	Sigs       []byte
	// Eggs maps each slash-separated egg path to its bytes.
	Eggs map[string][]byte
}

// verifyTree checks a catalog tree with the panel's parser and checker
// (eggindex.VerifyCatalog, ParseIndex, CheckEgg): the layout holds only
// the index, its signature document and the listed egg files (no
// symlinks), the index meets every eggindex rule and expires at most 30
// days after it was issued, every egg_url is <base>/eggs/<id>/<sha256>.json,
// and every egg file matches its entry and imports through the SPEC-0002
// importer without errors.
func verifyTree(tc treeCheck) (*verifiedTree, error) {
	if tc.BaseURL == "" {
		tc.BaseURL = defaultBaseURL
	}
	files, err := treeFiles(tc.Dir)
	if err != nil {
		return nil, err
	}
	vt := &verifiedTree{Eggs: map[string][]byte{}}
	if vt.IndexBytes, err = readLimited(filepath.Join(tc.Dir, indexName), eggindex.MaxIndexBytes); err != nil {
		return nil, err
	}
	if tc.Check != nil {
		sigsPath := tc.SigsPath
		if sigsPath == "" {
			sigsPath = filepath.Join(tc.Dir, sigsName)
		}
		if vt.Sigs, err = readLimited(sigsPath, eggindex.MaxSigsBytes); err != nil {
			return nil, err
		}
		if vt.Index, err = eggindex.VerifyCatalog(tc.Check, vt.IndexBytes, vt.Sigs, tc.Now); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", indexName, eggindex.ErrorCode(err), err)
		}
	} else if vt.Index, err = eggindex.ParseIndex(vt.IndexBytes); err != nil {
		return nil, fmt.Errorf("%s: %s: %w", indexName, eggindex.ErrorCode(err), err)
	}
	if err := checkValidity(vt.Index.IssuedAt, vt.Index.ExpiresAt); err != nil {
		return nil, fmt.Errorf("%s: %w", indexName, err)
	}
	listed := map[string]bool{}
	for _, e := range vt.Index.Eggs {
		p := eggPath(e.ID, e.SHA256)
		if e.EggURL != eggURL(tc.BaseURL, e.ID, e.SHA256) {
			return nil, fmt.Errorf("%s: egg_url %s is not %s", e.ID, e.EggURL, eggURL(tc.BaseURL, e.ID, e.SHA256))
		}
		if e.Format != importer.FormatHalvo {
			return nil, fmt.Errorf("%s: format %s, the catalog serves %s only", e.ID, e.Format, importer.FormatHalvo)
		}
		if !slices.Contains(files, p) {
			return nil, fmt.Errorf("%s: %s is missing", e.ID, p)
		}
		data, err := readLimited(filepath.Join(tc.Dir, filepath.FromSlash(p)), eggindex.MaxEggBytes)
		if err != nil {
			return nil, err
		}
		if err := eggindex.CheckEgg(e, data); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", p, eggindex.ErrorCode(err), err)
		}
		if err := checkStoredEgg(data); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		listed[p] = true
		vt.Eggs[p] = data
	}
	for _, f := range files {
		if strings.HasPrefix(f, "eggs/") && !listed[f] {
			return nil, fmt.Errorf("%s is not listed in %s", f, indexName)
		}
	}
	return vt, nil
}

// treeFiles lists the files of a catalog tree (slash-separated, sorted) and
// refuses anything outside the layout: symlinks, other files and
// directories, egg files not named eggs/<id>/<sha256>.json.
func treeFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlinks are not part of a catalog", rel)
		}
		parts := strings.Split(rel, "/")
		switch {
		case d.IsDir() && (rel == "eggs" || (len(parts) == 2 && parts[0] == "eggs" && eggindex.ValidEntryID(parts[1]))):
			return nil
		case d.Type().IsRegular() && (rel == indexName || rel == sigsName):
		case d.Type().IsRegular() && len(parts) == 3 && parts[0] == "eggs" && eggindex.ValidEntryID(parts[1]) &&
			strings.HasSuffix(parts[2], ".json") && sha256Hex.MatchString(strings.TrimSuffix(parts[2], ".json")):
		default:
			return fmt.Errorf("%s is not part of a catalog tree (index.json, index.json.sigs, eggs/<id>/<sha256>.json)", rel)
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !slices.Contains(files, indexName) {
		return nil, fmt.Errorf("%s: no %s", dir, indexName)
	}
	slices.Sort(files)
	return files, nil
}

// prepareOut makes out an empty directory for a build. An existing
// directory must be empty or hold an earlier catalog tree and nothing
// else; that tree is removed. Anything else is refused, so a wrong OUT
// never deletes unrelated files.
func prepareOut(out string) error {
	st, err := os.Lstat(out)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(out, 0o755) //nolint:gosec // public catalog files
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s exists and is not a directory", out)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	if _, err := treeFiles(out); err != nil {
		return fmt.Errorf("%s is not empty and not an earlier catalog build, refusing to replace it: %w", out, err)
	}
	for _, name := range []string{indexName, sigsName} {
		if err := os.Remove(filepath.Join(out, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.RemoveAll(filepath.Join(out, "eggs"))
}

// compareTrees requires two verified trees to list the same entries and
// hold byte-identical egg files; only issued_at and expires_at may differ.
func compareTrees(a, b *verifiedTree) error {
	if len(a.Index.Eggs) != len(b.Index.Eggs) {
		return fmt.Errorf("%d entries against %d", len(a.Index.Eggs), len(b.Index.Eggs))
	}
	for i := range a.Index.Eggs {
		ea, eb := a.Index.Eggs[i], b.Index.Eggs[i]
		if ea.ID != eb.ID || ea.Name != eb.Name || ea.Description != eb.Description || !slices.Equal(ea.Tags, eb.Tags) ||
			ea.EggURL != eb.EggURL || ea.SHA256 != eb.SHA256 || ea.Format != eb.Format {
			return fmt.Errorf("entry %d differs (%s against %s)", i, ea.ID, eb.ID)
		}
	}
	if len(a.Eggs) != len(b.Eggs) {
		return fmt.Errorf("%d egg files against %d", len(a.Eggs), len(b.Eggs))
	}
	for p, data := range a.Eggs {
		if other, ok := b.Eggs[p]; !ok || string(other) != string(data) {
			return fmt.Errorf("%s differs", p)
		}
	}
	return nil
}
