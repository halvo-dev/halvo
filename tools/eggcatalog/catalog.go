package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/panel/eggs/defaults"
)

// maxCatalogFile bounds catalog.yaml (it is repository input, still parsed
// with limits, S-07).
const maxCatalogFile = 1 << 20

// catalogFile is tools/eggcatalog/catalog.yaml.
type catalogFile struct {
	Schema  int    `yaml:"schema"`
	BaseURL string `yaml:"base_url"`
	// IncludeAllBundled adds every bundled default egg that no entry names,
	// with BundledLicense and the egg's own tags: a new default egg joins
	// the catalog without a change here.
	IncludeAllBundled bool          `yaml:"include_all_bundled"`
	BundledLicense    string        `yaml:"bundled_license"`
	Eggs              []catalogSpec `yaml:"eggs"`
}

// catalogSpec is one egg of catalog.yaml with exactly one source.
type catalogSpec struct {
	ID string `yaml:"id"`
	// Bundled names a file of internal/panel/eggs/defaults (defaults.Names).
	Bundled string `yaml:"bundled"`
	// File is a curated egg next to catalog.yaml (relative path).
	File string `yaml:"file"`
	// Upstream is a community egg pinned to a commit and a SHA-256.
	Upstream *upstreamSource `yaml:"upstream"`
	License  string          `yaml:"license"`
	// Tags replace the egg's own tags in the index; nil keeps them.
	Tags []string `yaml:"tags"`
}

type upstreamSource struct {
	URL    string `yaml:"url"`
	SHA256 string `yaml:"sha256"`
}

// licenses are the upstream licenses an egg in the catalog may carry
// (SPDX identifiers); anything else needs a review first.
var licenses = []string{"AGPL-3.0-only", "AGPL-3.0-or-later", "MIT", "Apache-2.0", "BSD-2-Clause", "BSD-3-Clause", "ISC", "MPL-2.0", "CC0-1.0"}

// upstreamURL is a raw file of a GitHub repository at a full commit ID.
var upstreamURL = regexp.MustCompile(`^https://raw\.githubusercontent\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/[0-9a-f]{40}/[A-Za-z0-9_./-]+\.(json|ya?ml)$`)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// source is one resolved catalog entry.
type source struct {
	ID      string
	Kind    string // bundled, file, upstream
	Ref     string // file name, path or URL
	SHA256  string // upstream pin
	License string
	Tags    []string
}

// loadCatalog reads and checks catalog.yaml and resolves its entries,
// sorted by ID.
func loadCatalog(path string) (*catalogFile, []source, error) {
	data, err := readLimited(path, maxCatalogFile)
	if err != nil {
		return nil, nil, err
	}
	var cf catalogFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cf); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	if cf.Schema != 1 {
		return nil, nil, fmt.Errorf("%s: schema must be 1", path)
	}
	if err := checkBaseURL(cf.BaseURL); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	dir := filepath.Dir(path)
	var out []source
	seen := map[string]bool{}
	usedBundled := map[string]bool{}
	for i, s := range cf.Eggs {
		where := fmt.Sprintf("%s: eggs[%d] (%s)", path, i, s.ID)
		src, err := resolve(s, dir)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", where, err)
		}
		if seen[src.ID] {
			return nil, nil, fmt.Errorf("%s: duplicate id", where)
		}
		seen[src.ID] = true
		if src.Kind == "bundled" {
			usedBundled[src.Ref] = true
		}
		out = append(out, src)
	}
	if cf.IncludeAllBundled {
		if !slices.Contains(licenses, cf.BundledLicense) {
			return nil, nil, fmt.Errorf("%s: bundled_license %q is not one of %s", path, cf.BundledLicense, strings.Join(licenses, ", "))
		}
		for _, name := range defaults.Names {
			if usedBundled[name] {
				continue
			}
			id := strings.TrimSuffix(name, ".json")
			if !eggindex.ValidEntryID(id) || seen[id] {
				return nil, nil, fmt.Errorf("%s: bundled egg %s: id %q is invalid or taken; list it under eggs with its own id", path, name, id)
			}
			seen[id] = true
			out = append(out, source{ID: id, Kind: "bundled", Ref: name, License: cf.BundledLicense})
		}
	}
	if len(out) == 0 {
		return nil, nil, fmt.Errorf("%s: the catalog lists no egg", path)
	}
	slices.SortFunc(out, func(a, b source) int { return strings.Compare(a.ID, b.ID) })
	return &cf, out, nil
}

func resolve(s catalogSpec, dir string) (source, error) {
	if !eggindex.ValidEntryID(s.ID) {
		return source{}, errors.New("id must match ^[a-z0-9][a-z0-9._-]{0,127}$")
	}
	if !slices.Contains(licenses, s.License) {
		return source{}, fmt.Errorf("license %q is not one of %s", s.License, strings.Join(licenses, ", "))
	}
	src := source{ID: s.ID, License: s.License, Tags: s.Tags}
	n := 0
	if s.Bundled != "" {
		n++
		if !slices.Contains(defaults.Names, s.Bundled) {
			return source{}, fmt.Errorf("bundled %q is not a default egg (%s)", s.Bundled, strings.Join(defaults.Names, ", "))
		}
		src.Kind, src.Ref = "bundled", s.Bundled
	}
	if s.File != "" {
		n++
		clean := filepath.Clean(s.File)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return source{}, fmt.Errorf("file %q must be a path below the catalog's directory", s.File)
		}
		src.Kind, src.Ref = "file", filepath.Join(dir, clean)
	}
	if s.Upstream != nil {
		n++
		if !upstreamURL.MatchString(s.Upstream.URL) || strings.Contains(s.Upstream.URL, "/../") || strings.Contains(s.Upstream.URL, "/./") {
			return source{}, fmt.Errorf("upstream url %q must be https://raw.githubusercontent.com/<owner>/<repo>/<40-hex commit>/<path>", s.Upstream.URL)
		}
		if !sha256Hex.MatchString(s.Upstream.SHA256) {
			return source{}, errors.New("upstream sha256 must be 64 lowercase hex digits")
		}
		src.Kind, src.Ref, src.SHA256 = "upstream", s.Upstream.URL, s.Upstream.SHA256
	}
	if n != 1 {
		return source{}, errors.New("exactly one of bundled, file and upstream is required")
	}
	return src, nil
}

// checkBaseURL requires an absolute https URL without user info, query,
// fragment or trailing slash; egg URLs are <base>/eggs/<id>/<sha256>.json.
func checkBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" ||
		strings.HasSuffix(raw, "/") || !eggindex.ValidSourceURL(raw) {
		return fmt.Errorf("base_url %q must be an absolute https URL without user info, query, fragment or trailing slash", raw)
	}
	return nil
}

// eggURL is the URL of an egg file below base.
func eggURL(base, id, sum string) string { return base + "/" + eggPath(id, sum) }

// eggPath is the slash-separated path of an egg file in a catalog tree.
func eggPath(id, sum string) string { return "eggs/" + id + "/" + sum + ".json" }

// readLimited reads at most limit bytes of path and refuses a longer file.
func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // operator-given path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, limit)
	}
	return data, nil
}
