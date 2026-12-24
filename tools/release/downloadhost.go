package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// The download host (ADR-0041): https://get.halvo.dev redirects every
// layout path to a GitHub Release asset of the public repository. Release
// files are assets of release v<V>; the channel indexes and the runtime
// advisory list are assets of the fixed pre-release "channels", replaced on
// every publish, together with the install scripts of the newest release of
// any channel; the install scripts of the newest stable release come from
// GitHub's "latest" release. The redirect host and GitHub are untrusted
// transport: everything is verified with the minisign release keys.
const (
	// DefaultDownloadHost is the stable origin the clients use.
	DefaultDownloadHost = "https://get.halvo.dev"
	// PublicRepository is the public repository whose releases the download
	// host redirects to.
	PublicRepository = "halvo-dev/halvo"
	// ChannelsTag is the release that holds the channel indexes and the
	// advisory list.
	ChannelsTag = "channels"
	// advisoriesAsset is advisories/runtime.json's asset name in ChannelsTag.
	advisoriesAsset = "advisories-runtime.json"
)

var (
	repoName  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$`)
	assetName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,199}$`)
)

// githubAssetURL maps a path of the download host layout to the GitHub
// Release asset it redirects to (ADR-0041; docs/release/get-halvo-dev.md
// lists the same mapping as Cloudflare rules):
//
//	releases/<V>/<file>          → releases/download/v<V>/<file>
//	channels/<channel>.json[.sigs] → releases/download/channels/<channel>.json[.sigs]
//	channels/install.sh, channels/node.sh[.sigs|.minisig] → releases/download/channels/<file>
//	advisories/runtime.json[.sigs] → releases/download/channels/advisories-runtime.json[.sigs]
//	install.sh, node.sh[.sigs|.minisig] → releases/latest/download/<file>
func githubAssetURL(repo, p string) (string, error) {
	if !repoName.MatchString(repo) || strings.Contains(repo, "..") {
		return "", fmt.Errorf("download host: %q is not an owner/repository name", repo)
	}
	base := "https://github.com/" + repo + "/releases/"
	parts := strings.Split(p, "/")
	for _, s := range parts {
		if !assetName.MatchString(s) || strings.Contains(s, "..") {
			return "", fmt.Errorf("download host: %q is not a layout path", p)
		}
	}
	switch {
	case len(parts) == 3 && parts[0] == "releases":
		if err := checkReleaseVersion(parts[1]); err != nil {
			return "", err
		}
		return base + "download/v" + parts[1] + "/" + parts[2], nil
	case len(parts) == 2 && parts[0] == "channels":
		for _, s := range channelScripts {
			if slices.Contains(channelScriptFiles(s), parts[1]) {
				return base + "download/" + ChannelsTag + "/" + parts[1], nil
			}
		}
		ch := strings.TrimSuffix(strings.TrimSuffix(parts[1], ".sigs"), ".json")
		if (ch != "stable" && ch != "beta") || (parts[1] != ch+".json" && parts[1] != ch+".json.sigs") {
			return "", fmt.Errorf("download host: unknown channel file %q", p)
		}
		return base + "download/" + ChannelsTag + "/" + parts[1], nil
	case p == release.AdvisoriesPath || p == release.AdvisoriesPath+".sigs":
		return base + "download/" + ChannelsTag + "/" + advisoriesAsset + strings.TrimPrefix(p, release.AdvisoriesPath), nil
	case len(parts) == 1:
		for _, s := range channelScripts {
			if slices.Contains(channelScriptFiles(s), p) {
				return base + "latest/download/" + p, nil
			}
		}
	}
	return "", fmt.Errorf("download host: %q is not a layout path", p)
}

// layoutSource builds the URL of a layout path: below an https base URL
// (the download host), or "github:<owner>/<repo>" for the GitHub assets
// directly (before the redirect rules exist, or to compare).
func layoutSource(from string) (func(p string) (string, error), error) {
	if repo, ok := strings.CutPrefix(from, "github:"); ok {
		if _, err := githubAssetURL(repo, "channels/stable.json"); err != nil {
			return nil, err
		}
		return func(p string) (string, error) { return githubAssetURL(repo, p) }, nil
	}
	if err := checkBaseURL(from); err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(from, "/")
	return func(p string) (string, error) { return base + "/" + p, nil }, nil
}

func checkBaseURL(raw string) error {
	if !strings.HasPrefix(raw, "https://") || strings.ContainsAny(raw, "?#@ ") || len(raw) > 512 {
		return fmt.Errorf("download host: %q must be an https URL without user info, query or fragment, or github:<owner>/<repo>", raw)
	}
	return nil
}

// fetchOptions are the inputs of fetchLayout.
type fetchOptions struct {
	From    string // see layoutSource
	Dir     string // empty or missing directory for the layout
	Version string
	Keys    []release.PublicKey
	Now     func() time.Time
	// Client sends the requests; nil uses safehttp.NewRelease, the client
	// of the panel and halvod (at most 3 redirects, GitHub hosts only).
	Client httpDoer
	Stdout io.Writer
}

// httpDoer sends one request (safehttp.Doer, or a test client).
type httpDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// fetchLayout downloads a published release into the download host layout
// below o.Dir: the channel index, the advisory list and the manifest with
// their signatures first, verified with o.Keys exactly as clients verify
// them, then every artifact the manifest lists (size-bounded) and the
// scripts' signatures. verifyRelease checks the result.
func fetchLayout(ctx context.Context, o fetchOptions) error {
	if err := checkReleaseVersion(o.Version); err != nil {
		return err
	}
	url, err := layoutSource(o.From)
	if err != nil {
		return err
	}
	if ents, err := os.ReadDir(o.Dir); err == nil && len(ents) > 0 {
		return fmt.Errorf("download host: %s is not empty", o.Dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	client := o.Client
	if client == nil {
		c, err := safehttp.NewRelease(safehttp.PublicConfig{})
		if err != nil {
			return err
		}
		defer c.CloseIdleConnections()
		client = c.Stream()
	}
	get := func(p string, limit int64) error {
		u, err := url(p)
		if err != nil {
			return err
		}
		if o.Stdout != nil {
			_, _ = fmt.Fprintf(o.Stdout, "fetch %s\n", u)
		}
		return download(ctx, client, u, limit, filepath.Join(o.Dir, filepath.FromSlash(p)))
	}
	ch := channelOf(o.Version)
	rel := path.Join("releases", o.Version)
	for _, f := range []struct {
		p     string
		limit int64
	}{
		{"channels/" + ch + ".json", release.MaxIndexBytes},
		{release.AdvisoriesPath, release.MaxAdvisoriesBytes},
		{rel + "/manifest.json", release.MaxManifestBytes},
	} {
		if err := get(f.p, f.limit); err != nil {
			return err
		}
		if err := get(f.p+".sigs", release.MaxSigsBytes); err != nil {
			return err
		}
	}
	files := signedFiles{
		Manifest: filepath.Join(releaseDir(o.Dir, o.Version), "manifest.json"),
		Index:    indexPath(o.Dir, ch), Channel: ch, Advisories: advisoriesPath(o.Dir),
	}
	if err := verifySigned(o.Keys, files, o.Version, o.Now); err != nil {
		return fmt.Errorf("download host: %w", err)
	}
	mData, err := readLimitedFile(files.Manifest, release.MaxManifestBytes)
	if err != nil {
		return err
	}
	m, err := release.ParseManifest(mData)
	if err != nil {
		return err
	}
	for _, a := range m.Artifacts {
		if !assetName.MatchString(a.URL) || strings.Contains(a.URL, "..") {
			return fmt.Errorf("download host: artifact URL %q is not one file name", a.URL)
		}
		if err := get(rel+"/"+a.URL, a.Size); err != nil {
			return err
		}
		if a.Kind == release.KindScript {
			if err := get(rel+"/"+a.URL+".sigs", release.MaxSigsBytes); err != nil {
				return err
			}
			if err := get(rel+"/"+a.URL+".minisig", release.MaxMinisigBytes); err != nil {
				return err
			}
		}
	}
	return nil
}

// fetchTimeout bounds one download (the panel image archives are the
// largest files).
const fetchTimeout = 30 * time.Minute

// download GETs u into dst (created 0644, parents 0755), at most limit
// bytes; anything but 200 or a longer body is an error.
func download(ctx context.Context, d httpDoer, u string, limit int64, dst string) (err error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	res, err := d.Do(req)
	if err != nil {
		return fmt.Errorf("download host: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("download host: GET %s: HTTP %d", u, res.StatusCode)
	}
	if res.ContentLength > limit {
		return fmt.Errorf("download host: GET %s: larger than %d bytes", u, limit)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { //nolint:gosec // public release layout
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // public release layout
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	n, err := io.Copy(f, io.LimitReader(res.Body, limit+1))
	if err != nil {
		return fmt.Errorf("download host: GET %s: %w", u, err)
	}
	if n > limit {
		return fmt.Errorf("download host: GET %s: larger than %d bytes", u, limit)
	}
	return nil
}
