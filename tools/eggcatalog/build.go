package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
	"github.com/halvo/halvo/internal/shared/release"
)

// defaultBaseURL is the host of Halvo's catalog (decided 2026-12-16).
const defaultBaseURL = "https://eggs.halvo.dev"

// maxValidity bounds expires_at − issued_at of a catalog index, as for a
// channel index (SPEC-0012 D2, D38(13)).
const maxValidity = release.MaxIndexValidity

// fetchFunc fetches an upstream source with at most limit bytes.
type fetchFunc func(ctx context.Context, url string, limit int64) ([]byte, error)

type buildOptions struct {
	Catalog   string
	Out       string
	IssuedAt  time.Time
	ExpiresAt time.Time // zero: IssuedAt + 30 days
	// CacheDir keeps fetched upstream sources by SHA-256 ("" = no cache).
	CacheDir string
	Fetch    fetchFunc // nil: fetchHTTPS
	Stdout   io.Writer
}

// built is one egg of a build.
type built struct {
	entry    eggindex.Entry
	data     []byte
	warnings int
}

// build writes the unsigned catalog: index.json and eggs/<id>/<sha256>.json.
// Every egg goes through the SPEC-0002 importer and must import without
// errors; the stored file is the resulting halvo.egg/v1 definition in its
// canonical form. The same inputs and flags give byte-identical output.
func build(ctx context.Context, o buildOptions) error {
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if o.Out == "" {
		return errors.New("build: -out is required")
	}
	if o.IssuedAt.IsZero() {
		return errors.New("build: -issued-at is required")
	}
	issued := o.IssuedAt.UTC().Truncate(time.Second)
	expires := issued.Add(maxValidity)
	if !o.ExpiresAt.IsZero() {
		expires = o.ExpiresAt.UTC().Truncate(time.Second)
	}
	if err := checkValidity(issued, expires); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	cf, srcs, err := loadCatalog(o.Catalog)
	if err != nil {
		return err
	}
	if len(srcs) > eggindex.MaxEntries {
		return fmt.Errorf("build: %d eggs, the index allows at most %d", len(srcs), eggindex.MaxEntries)
	}
	eggs := make([]built, 0, len(srcs))
	for _, s := range srcs {
		raw, err := sourceBytes(ctx, s, o)
		if err != nil {
			return fmt.Errorf("build: %s: %w", s.ID, err)
		}
		def, data, warnings, err := convert(raw)
		if err != nil {
			return fmt.Errorf("build: %s: %w", s.ID, err)
		}
		sum := sha256.Sum256(data)
		tags := s.Tags
		if tags == nil {
			tags = def.Tags
		}
		if tags == nil {
			tags = []string{}
		}
		e := eggindex.Entry{ID: s.ID, Name: def.Name, Description: def.Description, Tags: tags,
			EggURL: eggURL(cf.BaseURL, s.ID, hex.EncodeToString(sum[:])), SHA256: hex.EncodeToString(sum[:]), Format: importer.FormatHalvo}
		eggs = append(eggs, built{entry: e, data: data, warnings: warnings})
	}
	idx := eggindex.Index{Schema: 1, Eggs: make([]eggindex.Entry, len(eggs)), IssuedAt: issued, ExpiresAt: expires}
	for i, b := range eggs {
		idx.Eggs[i] = b.entry
	}
	indexBytes, err := marshalIndex(idx)
	if err != nil {
		return err
	}
	if len(indexBytes) > eggindex.MaxIndexBytes {
		return fmt.Errorf("build: index.json would be %d bytes, the limit is %d", len(indexBytes), eggindex.MaxIndexBytes)
	}
	if _, err := eggindex.ParseIndex(indexBytes); err != nil {
		return fmt.Errorf("build: the index breaks an eggindex rule (%s): %w", eggindex.ErrorCode(err), err)
	}
	if err := prepareOut(o.Out); err != nil {
		return err
	}
	for _, b := range eggs {
		p := filepath.Join(o.Out, filepath.FromSlash(eggPath(b.entry.ID, b.entry.SHA256)))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // public catalog files
			return err
		}
		if err := os.WriteFile(p, b.data, 0o644); err != nil { //nolint:gosec // public catalog files
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(o.Out, indexName), indexBytes, 0o644); err != nil { //nolint:gosec // public catalog file
		return err
	}
	// Read back what was written with the checks of `verify`.
	if _, err := verifyTree(treeCheck{Dir: o.Out, BaseURL: cf.BaseURL}); err != nil {
		return fmt.Errorf("build: the written tree does not verify: %w", err)
	}
	_, _ = fmt.Fprintf(o.Stdout, "egg catalog: %d eggs, issued_at %s, expires_at %s\n", len(eggs),
		issued.Format(time.RFC3339), expires.Format(time.RFC3339))
	for _, b := range eggs {
		_, _ = fmt.Fprintf(o.Stdout, "  %s  %s  %d import warnings\n", b.entry.SHA256, b.entry.ID, b.warnings)
	}
	return nil
}

// checkValidity enforces issued_at < expires_at ≤ issued_at + 30 days.
func checkValidity(issued, expires time.Time) error {
	if !expires.After(issued) {
		return fmt.Errorf("expires_at %s is not after issued_at %s", expires.Format(time.RFC3339), issued.Format(time.RFC3339))
	}
	if expires.Sub(issued) > maxValidity {
		return fmt.Errorf("expires_at %s is more than 30 days after issued_at %s", expires.Format(time.RFC3339), issued.Format(time.RFC3339))
	}
	return nil
}

// marshalIndex encodes the index deterministically (two-space indent, no
// HTML escaping, trailing newline).
func marshalIndex(idx eggindex.Index) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(idx); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// convert imports a source through the SPEC-0002 importer and returns the
// definition and its canonical halvo.egg/v1 bytes. A source with import
// errors is refused; the stored bytes must import again without errors to
// the same bytes.
func convert(raw []byte) (format.Definition, []byte, int, error) {
	res, err := importer.Import(raw, importer.Options{})
	if err != nil {
		return format.Definition{}, nil, 0, fmt.Errorf("import: %w", err)
	}
	if res.ErrorCount > 0 || res.Definition == nil {
		return format.Definition{}, nil, 0, fmt.Errorf("import: %d errors: %s", res.ErrorCount, issueSummary(res.Issues))
	}
	data, err := format.Canonical(*res.Definition)
	if err != nil {
		return format.Definition{}, nil, 0, err
	}
	if len(data) > eggindex.MaxEggBytes {
		return format.Definition{}, nil, 0, fmt.Errorf("the egg is %d bytes, the import limit is %d", len(data), eggindex.MaxEggBytes)
	}
	if err := checkStoredEgg(data); err != nil {
		return format.Definition{}, nil, 0, err
	}
	return *res.Definition, data, res.WarningCount, nil
}

// checkStoredEgg imports a stored egg file as the panel's preview will: a
// halvo.egg/v1 source without errors whose canonical form is the file.
func checkStoredEgg(data []byte) error {
	res, err := importer.Import(data, importer.Options{})
	if err != nil {
		return fmt.Errorf("stored egg: import: %w", err)
	}
	if res.ErrorCount > 0 || res.Definition == nil {
		return fmt.Errorf("stored egg: import: %d errors: %s", res.ErrorCount, issueSummary(res.Issues))
	}
	if res.Format != importer.FormatHalvo {
		return fmt.Errorf("stored egg: format %s, want %s", res.Format, importer.FormatHalvo)
	}
	again, err := format.Canonical(*res.Definition)
	if err != nil {
		return err
	}
	if !bytes.Equal(again, data) {
		return errors.New("stored egg: importing it does not give the same definition back")
	}
	return nil
}

func issueSummary(issues []importer.Issue) string {
	var parts []string
	for _, is := range issues {
		if is.Severity != importer.SeverityError {
			continue
		}
		p := ""
		if is.TargetPointer != nil {
			p = *is.TargetPointer
		} else if is.SourcePointer != nil {
			p = *is.SourcePointer
		}
		parts = append(parts, is.Code+" at "+p+": "+is.Detail)
		if len(parts) == 5 {
			break
		}
	}
	return strings.Join(parts, "; ")
}

// sourceBytes returns the raw source of one entry; an upstream source must
// match its pinned SHA-256.
func sourceBytes(ctx context.Context, s source, o buildOptions) ([]byte, error) {
	switch s.Kind {
	case "bundled":
		return defaults.Source(s.Ref)
	case "file":
		return readLimited(s.Ref, importer.MaxSourceBytes)
	case "upstream":
		return upstreamBytes(ctx, s, o)
	}
	return nil, fmt.Errorf("unknown source kind %q", s.Kind)
}

func upstreamBytes(ctx context.Context, s source, o buildOptions) ([]byte, error) {
	cached := ""
	if o.CacheDir != "" {
		cached = filepath.Join(o.CacheDir, s.SHA256)
		if data, err := readLimited(cached, importer.MaxSourceBytes); err == nil && sha256String(data) == s.SHA256 {
			return data, nil
		}
	}
	fetch := o.Fetch
	if fetch == nil {
		fetch = fetchHTTPS
	}
	data, err := fetch(ctx, s.Ref, importer.MaxSourceBytes)
	if err != nil {
		return nil, fmt.Errorf("upstream: %w", err)
	}
	if got := sha256String(data); got != s.SHA256 {
		return nil, fmt.Errorf("upstream: SHA-256 %s differs from the pinned %s", got, s.SHA256)
	}
	if cached != "" {
		if err := os.MkdirAll(o.CacheDir, 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(cached, data, 0o600); err != nil {
			return nil, err
		}
	}
	return data, nil
}

func sha256String(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// fetchTimeout bounds one request of the tool (the panel's FetchTimeout).
const fetchTimeout = eggindex.FetchTimeout

// maxRedirects is the panel's redirect limit for egg fetches.
const maxRedirects = 3

// httpsClient follows at most maxRedirects redirects, each to https.
func httpsClient(base *http.Client) *http.Client {
	c := *base
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return fmt.Errorf("more than %d redirects", maxRedirects)
		}
		if req.URL.Scheme != "https" {
			return errors.New("redirect to a non-https URL")
		}
		return nil
	}
	return &c
}

// fetchHTTPS fetches url with the tool's client.
func fetchHTTPS(ctx context.Context, url string, limit int64) ([]byte, error) {
	return getLimited(ctx, httpsClient(&http.Client{}), url, limit)
}

// getLimited sends one GET within fetchTimeout and returns at most limit
// bytes of a 200 answer; a longer body is refused.
func getLimited(ctx context.Context, c *http.Client, url string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	if !strings.HasPrefix(url, "https://") {
		return nil, fmt.Errorf("%s: not an https URL", url)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", url, limit)
	}
	return data, nil
}
