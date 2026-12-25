package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/safehttp/safehttptest"
)

// Task: TASK-0326 AC-01
// Task: TASK-0326 AC-05
func TestGitHubAssetURL(t *testing.T) {
	t.Parallel()
	gh := "https://github.com/halvo-dev/halvo/releases/"
	for p, want := range map[string]string{
		"releases/1.2.3/manifest.json":                             gh + "download/v1.2.3/manifest.json",
		"releases/1.2.3/manifest.json.sigs":                        gh + "download/v1.2.3/manifest.json.sigs",
		"releases/1.3.0-beta.1/halvo_1.3.0-beta.1_noble_amd64.deb": gh + "download/v1.3.0-beta.1/halvo_1.3.0-beta.1_noble_amd64.deb",
		"channels/stable.json":                                     gh + "download/channels/stable.json",
		"channels/beta.json.sigs":                                  gh + "download/channels/beta.json.sigs",
		"channels/install.sh":                                      gh + "download/channels/install.sh",
		"channels/node.sh.minisig":                                 gh + "download/channels/node.sh.minisig",
		"advisories/runtime.json":                                  gh + "download/channels/advisories-runtime.json",
		"advisories/runtime.json.sigs":                             gh + "download/channels/advisories-runtime.json.sigs",
		"install.sh":                                               gh + "latest/download/install.sh",
		"node.sh.minisig":                                          gh + "latest/download/node.sh.minisig",
	} {
		got, err := githubAssetURL(PublicRepository, p)
		if err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", p, got, err, want)
		}
	}
	for _, p := range []string{
		"", "releases/1.2.3", "releases/v1.2.3/manifest.json", "releases/1.2/x", "releases/1.2.3/../x", "releases/1.2.3/a/b",
		"channels/nightly.json", "channels/evil.sh", "channels/install.sh.sigstore.json", "channels/stable.json.minisig", "channels/../x", "advisories/other.json", "evil.sh",
		"releases/1.2.3/.hidden", "/install.sh", "install.sh/", "releases/1.2.3+build/x",
	} {
		if got, err := githubAssetURL(PublicRepository, p); err == nil {
			t.Errorf("%q mapped to %q", p, got)
		}
	}
	for _, repo := range []string{"", "halvo", "a/b/c", "../x", "halvo-dev/..", "halvo dev/halvo"} {
		if _, err := githubAssetURL(repo, "install.sh"); err == nil {
			t.Errorf("repository %q accepted", repo)
		}
	}
	if _, err := layoutSource("http://get.halvo.dev"); err == nil {
		t.Error("http download host accepted")
	}
	if _, err := layoutSource("https://u@get.halvo.dev"); err == nil {
		t.Error("download host with user info accepted")
	}
}

// githubAssets serves a built layout as the GitHub Release assets the
// download host maps it to: github.com/<repo>/releases/download/<tag>/<asset>
// redirects to objects.githubusercontent.com/<tag>/<asset>, which serves the
// layout file.
func githubAssets(out string) map[string]http.Handler {
	file := func(tag, asset string) string {
		switch {
		case tag == ChannelsTag && asset == advisoriesAsset, tag == ChannelsTag && asset == advisoriesAsset+".sigs":
			return filepath.Join(out, "advisories", strings.Replace(asset, advisoriesAsset, "runtime.json", 1))
		case tag == ChannelsTag:
			return filepath.Join(out, "channels", asset)
		case strings.HasPrefix(tag, "v"):
			return filepath.Join(releaseDir(out, strings.TrimPrefix(tag, "v")), asset)
		}
		return ""
	}
	return map[string]http.Handler{
		"github.com": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rest, ok := strings.CutPrefix(r.URL.Path, "/"+PublicRepository+"/releases/download/")
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Location", "https://objects.githubusercontent.com/"+rest)
			w.WriteHeader(http.StatusFound)
		}),
		"objects.githubusercontent.com": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tag, asset, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
			p := file(tag, asset)
			if !ok || p == "" || strings.Contains(asset, "/") {
				http.NotFound(w, r)
				return
			}
			http.ServeFile(w, r, p)
		}),
	}
}

// getHalvoDev is the Cloudflare redirect of docs/release/get-halvo-dev.md.
func getHalvoDev() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, err := githubAssetURL(PublicRepository, strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Location", u)
		w.WriteHeader(http.StatusFound)
	})
}

// release verify -from fetches a published release through the download
// host (get.halvo.dev → github.com → asset host) with the clients' release
// client and verifies it as the publish gate does; a redirect elsewhere or a
// changed index is refused before any artifact is downloaded.
// Task: TASK-0326 AC-03
// Task: TASK-0326 AC-05
func TestVerifyThroughDownloadHost(t *testing.T) {
	parallelFixtureTest(t)
	c := newVerifyCase(t, "2.0.0")
	handlers := githubAssets(c.out)
	handlers["get.halvo.dev"] = getHalvoDev()
	handlers["evil.example"] = handlers["objects.githubusercontent.com"]
	hosts := safehttptest.New(t, handlers)
	client := hosts.Release(t)
	for _, from := range []string{DefaultDownloadHost, "github:" + PublicRepository} {
		dir := filepath.Join(t.TempDir(), "published")
		fo := fetchOptions{From: from, Dir: dir, Version: "2.0.0", Keys: c.opts.Keys, Now: c.opts.Now, Client: client.Stream(), Stdout: io.Discard}
		if err := fetchLayout(t.Context(), fo); err != nil {
			t.Fatalf("%s: %v", from, err)
		}
		o := c.opts
		o.Dir = dir
		if err := verifyRelease(t.Context(), o); err != nil {
			t.Fatalf("%s: verify: %v", from, err)
		}
		// The layout must be fetched into a fresh directory.
		if err := fetchLayout(t.Context(), fo); err == nil || !strings.Contains(err.Error(), "not empty") {
			t.Fatalf("%s: second fetch into the same directory: %v", from, err)
		}
	}

	// A download host that redirects to another host.
	evil := safehttptest.New(t, map[string]http.Handler{
		"get.halvo.dev": safehttptest.Redirect("https://evil.example", http.StatusFound, nil),
		"evil.example":  handlers["objects.githubusercontent.com"],
	})
	dir := filepath.Join(t.TempDir(), "evil")
	err := fetchLayout(t.Context(), fetchOptions{From: DefaultDownloadHost, Dir: dir, Version: "2.0.0", Keys: c.opts.Keys, Now: c.opts.Now, Client: evil.Release(t).Stream()})
	if err == nil || !strings.Contains(err.Error(), "not a release host") {
		t.Fatalf("redirect to evil.example: %v", err)
	}

	// A changed channel index stops the fetch before the artifacts.
	idx := indexPath(c.out, "stable")
	data, err := os.ReadFile(idx) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(idx, append(data, ' '), 0o644); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}
	before := len(hosts.Requests())
	dir = filepath.Join(t.TempDir(), "tampered")
	if err := fetchLayout(t.Context(), fetchOptions{From: DefaultDownloadHost, Dir: dir, Version: "2.0.0", Keys: c.opts.Keys, Now: c.opts.Now, Client: client.Stream()}); err == nil {
		t.Fatal("a changed index was accepted")
	}
	for _, r := range hosts.Requests()[before:] {
		if strings.Contains(r, ".tar") || strings.Contains(r, ".deb") {
			t.Fatalf("downloaded an artifact after a failed signature check: %s", r)
		}
	}
}
