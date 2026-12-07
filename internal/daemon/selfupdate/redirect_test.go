package selfupdate_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/selfupdate"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/safehttp/safehttptest"
)

// releaseHosts serves a signed halvod release (1.2.0 on stable) as GitHub
// release assets behind get.halvo.dev (ADR-0041): every path redirects to
// the same path on target.
func releaseHosts(t *testing.T, key *releasetest.Key, now time.Time, target string) (*safehttptest.Hosts, []byte) {
	t.Helper()
	tarball := bytes.Repeat([]byte("halvod tarball "), 100_000) // larger than one unary response
	m := releasetest.PackageManifest(release.PackageDaemon, "1.2.0", "stable", tarball)
	md := releasetest.Marshal(m)
	idx := releasetest.Marshal(releasetest.Index("stable", "1.2.0", now.Add(-time.Hour), 7*24*time.Hour, map[string][]byte{"1.2.0": md}))
	files := map[string][]byte{
		"channels/stable.json": idx, "channels/stable.json.sigs": key.Sign(idx),
		"releases/1.2.0/manifest.json": md, "releases/1.2.0/manifest.json.sigs": key.Sign(md),
		"releases/1.2.0/" + m.Artifacts[0].URL: tarball,
	}
	asset := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	})
	return safehttptest.New(t, map[string]http.Handler{
		"get.halvo.dev":                        safehttptest.Redirect(target, http.StatusFound, nil),
		"release-assets.githubusercontent.com": asset,
		"evil.example":                         asset,
	}), tarball
}

// halvod's self-update fetches index, manifest and artifact through one
// redirect from get.halvo.dev to the asset host, through the release client
// of release builds (safehttp.NewRelease), and verifies them as before.
// Task: TASK-0326 AC-05
func TestFetcherThroughDownloadHostRedirect(t *testing.T) {
	key := releasetest.NewKey(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	hosts, tarball := releaseHosts(t, key, now, "https://release-assets.githubusercontent.com")
	c := hosts.Release(t)
	f := &selfupdate.Fetcher{Base: "https://get.halvo.dev", Unary: c.Unary(), Stream: c.Stream()}
	v, err := release.NewVerifier([]release.PublicKey{key.PublicKey()}, release.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	data, sigs, err := f.Pair(ctx, selfupdate.IndexURL(f.Base, "stable"), release.MaxIndexBytes)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := v.VerifyIndex(data, sigs, release.IndexCheck{Channel: "stable"})
	if err != nil {
		t.Fatal(err)
	}
	md, ms, err := f.Pair(ctx, selfupdate.ManifestURL(f.Base, "1.2.0"), release.MaxManifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	m, err := v.VerifyManifest(md, ms, idx, release.ManifestCheck{Version: "1.2.0", Installed: "1.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := f.Download(ctx, selfupdate.ArtifactURL(f.Base, m.Version, m.Artifacts[0]), m.Artifacts[0].Size, &got, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), tarball) || releasetest.SHA256(got.Bytes()) != m.Artifacts[0].SHA256 {
		t.Fatal("artifact differs")
	}
}

// Task: TASK-0326 AC-05
func TestFetcherRefusesRedirectToForeignHost(t *testing.T) {
	key := releasetest.NewKey(t)
	hosts, _ := releaseHosts(t, key, time.Now(), "https://evil.example")
	c := hosts.Release(t)
	f := &selfupdate.Fetcher{Base: "https://get.halvo.dev", Unary: c.Unary(), Stream: c.Stream()}
	if _, _, err := f.Pair(context.Background(), selfupdate.IndexURL(f.Base, "stable"), release.MaxIndexBytes); !errors.Is(err, safehttp.ErrRedirect) {
		t.Fatalf("index: %v, want ErrRedirect", err)
	}
	var sink bytes.Buffer
	if err := f.Download(context.Background(), f.Base+"/releases/1.2.0/x.tar.gz", 10, &sink, nil); !errors.Is(err, safehttp.ErrRedirect) {
		t.Fatalf("artifact: %v, want ErrRedirect", err)
	}
	for _, r := range hosts.Requests() {
		if strings.HasPrefix(r, "https://evil.example") {
			t.Fatalf("fetched %s", r)
		}
	}
}
