package updates_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/safehttp/safehttptest"
)

// downloadHost serves a signed release (1.2.0 on stable) as GitHub release
// assets behind get.halvo.dev (ADR-0041): every path of get.halvo.dev
// redirects to the same path on target.
func downloadHost(t *testing.T, key *releasetest.Key, now time.Time, target string) (*safehttptest.Hosts, map[string][]byte) {
	t.Helper()
	deb := []byte("debian package 1.2.0")
	m := releasetest.Manifest("1.2.0", "stable", deb)
	md := releasetest.Marshal(m)
	idx := releasetest.Marshal(releasetest.Index("stable", "1.2.0", now.Add(-time.Hour), 7*24*time.Hour, map[string][]byte{"1.2.0": md}))
	files := map[string][]byte{
		"channels/stable.json": idx, "channels/stable.json.sigs": key.Sign(idx),
		"releases/1.2.0/manifest.json": md, "releases/1.2.0/manifest.json.sigs": key.Sign(md),
		"releases/1.2.0/" + m.Artifacts[0].URL: deb,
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
		"get.halvo.dev":                 safehttptest.Redirect(target, http.StatusFound, nil),
		"objects.githubusercontent.com": asset,
		"evil.example":                  asset,
	}), files
}

// The panel's index check and manifest fetch work through one redirect
// from get.halvo.dev to the asset host and still verify with the release
// keys; the client the panel uses (safehttp.NewRelease) refuses a redirect
// to another host.
// Task: TASK-0326 AC-05
func TestFetchThroughDownloadHostRedirect(t *testing.T) {
	key := releasetest.NewKey(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	hosts, files := downloadHost(t, key, now, "https://objects.githubusercontent.com")
	c := hosts.Release(t)
	ctx := context.Background()
	base := "https://get.halvo.dev"
	v, err := release.NewVerifier([]release.PublicKey{key.PublicKey()}, release.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	data, err := updates.Fetch(ctx, c.Unary(), updates.IndexURL(base, "stable"), release.MaxIndexBytes)
	if err != nil {
		t.Fatal(err)
	}
	sigs, err := updates.Fetch(ctx, c.Unary(), updates.IndexURL(base, "stable")+".sigs", 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := v.VerifyIndex(data, sigs, release.IndexCheck{Channel: "stable"})
	if err != nil {
		t.Fatal(err)
	}
	md, err := updates.Fetch(ctx, c.Unary(), updates.ManifestURL(base, "1.2.0"), release.MaxManifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := updates.Fetch(ctx, c.Unary(), updates.ManifestURL(base, "1.2.0")+".sigs", 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	m, err := v.VerifyManifest(md, ms, idx, release.ManifestCheck{Version: "1.2.0", Installed: "1.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	art, err := updates.Fetch(ctx, c.Unary(), updates.ArtifactURL(base, m.Version, m.Artifacts[0]), m.Artifacts[0].Size)
	if err != nil || string(art) != string(files["releases/1.2.0/"+m.Artifacts[0].URL]) {
		t.Fatalf("artifact: %q, %v", art, err)
	}
	if got := hosts.Requests()[1]; got != "https://objects.githubusercontent.com/channels/stable.json" {
		t.Fatalf("second request %s, want the asset host", got)
	}

	// A changed index behind the redirect does not verify.
	files["channels/stable.json"] = append([]byte(nil), append(files["channels/stable.json"], ' ')...)
	data, err = updates.Fetch(ctx, c.Unary(), updates.IndexURL(base, "stable"), release.MaxIndexBytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.VerifyIndex(data, sigs, release.IndexCheck{Channel: "stable"}); err == nil {
		t.Fatal("a changed index verified")
	}
}

// Task: TASK-0326 AC-05
func TestFetchRefusesRedirectToForeignHost(t *testing.T) {
	key := releasetest.NewKey(t)
	hosts, _ := downloadHost(t, key, time.Now(), "https://evil.example")
	c := hosts.Release(t)
	_, err := updates.Fetch(context.Background(), c.Unary(), updates.IndexURL("https://get.halvo.dev", "stable"), release.MaxIndexBytes)
	if !errors.Is(err, safehttp.ErrRedirect) {
		t.Fatalf("err = %v, want ErrRedirect", err)
	}
	for _, r := range hosts.Requests() {
		if strings.HasPrefix(r, "https://evil.example") {
			t.Fatalf("fetched %s", r)
		}
	}
}
