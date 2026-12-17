package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
)

// The host layout on the get.halvo.dev pattern (docs/release/egg-catalog.md):
// eggs.halvo.dev answers with a 302 to an asset of the GitHub pre-release
// catalogTag. GitHub release assets are flat, so an egg file
// eggs/<id>/<sha256>.json travels as egg-<id>-<sha256>.json.
const (
	catalogRepo = "halvo-dev/halvo"
	catalogTag  = "egg-catalog"
)

// assetName is the flat release asset name of a tree file.
func assetName(treePath string) (string, error) {
	if treePath == indexName || treePath == sigsName {
		return treePath, nil
	}
	parts := strings.Split(treePath, "/")
	if len(parts) != 3 || parts[0] != "eggs" || !eggindex.ValidEntryID(parts[1]) || !sha256Hex.MatchString(strings.TrimSuffix(parts[2], ".json")) || !strings.HasSuffix(parts[2], ".json") {
		return "", fmt.Errorf("%s is not a catalog file", treePath)
	}
	return "egg-" + parts[1] + "-" + parts[2], nil
}

// redirectAsset is what the two Cloudflare Single Redirects of the docs do
// with a request path: /index.json* → index.json${1}, /eggs/*/* →
// egg-${1}-${2}; "" for any other path (GitHub answers 404 there).
func redirectAsset(path string) string {
	if rest, ok := strings.CutPrefix(path, "/"+indexName); ok {
		return indexName + rest
	}
	if rest, ok := strings.CutPrefix(path, "/eggs/"); ok {
		id, file, found := strings.Cut(rest, "/")
		if found {
			return "egg-" + id + "-" + file
		}
	}
	return ""
}

// assetsOptions are the inputs of `eggcatalog assets`.
type assetsOptions struct {
	Dir     string
	Out     string
	BaseURL string
	Check   eggindex.Checker
	Now     func() time.Time
	Stdout  io.Writer
}

// assets verifies a signed tree as the panel will and writes its files
// under their flat asset names into an empty directory, then prints the
// upload commands: egg files first, the index and its signature last.
func assets(o assetsOptions) error {
	if o.Dir == "" || o.Out == "" {
		return errors.New("assets: -dir and -out are required")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	vt, err := verifyTree(treeCheck{Dir: o.Dir, BaseURL: o.BaseURL, Check: o.Check, Now: o.Now()})
	if err != nil {
		return fmt.Errorf("assets: %w", err)
	}
	if err := os.MkdirAll(o.Out, 0o755); err != nil { //nolint:gosec // public catalog files
		return err
	}
	if entries, err := os.ReadDir(o.Out); err != nil || len(entries) > 0 {
		return fmt.Errorf("assets: %s must be a new or empty directory", o.Out)
	}
	files := map[string][]byte{indexName: vt.IndexBytes, sigsName: vt.Sigs}
	for p, data := range vt.Eggs {
		files[p] = data
	}
	for p, data := range files {
		name, err := assetName(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(o.Out, name), data, 0o644); err != nil { //nolint:gosec // public catalog files
			return err
		}
	}
	_, _ = fmt.Fprintf(o.Stdout, "wrote %d assets to %s; upload the egg files first, the index and its signature last:\n", len(files), o.Out)
	_, _ = fmt.Fprintf(o.Stdout, "gh release upload %s --repo %s --clobber %s/egg-*.json\n", catalogTag, catalogRepo, o.Out)
	_, _ = fmt.Fprintf(o.Stdout, "gh release upload %s --repo %s --clobber %s %s\n", catalogTag, catalogRepo, filepath.Join(o.Out, indexName), filepath.Join(o.Out, sigsName))
	return nil
}
