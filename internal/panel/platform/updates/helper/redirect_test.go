package helper_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/platform/updates/helper"
	"github.com/halvo/halvo/internal/shared/safehttp/safehttptest"
)

// throughDownloadHost serves the world's release files as GitHub release
// assets behind get.halvo.dev (ADR-0041): get.halvo.dev/r/<path> redirects
// to target/<path>, which serves the file. The helper fetches through a
// safehttp release client.
func (w *world) throughDownloadHost(t *testing.T, target string) *safehttptest.Hosts {
	t.Helper()
	asset := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		data, ok := w.files[strings.TrimPrefix(r.URL.Path, "/")]
		w.mu.Unlock()
		if !ok {
			http.NotFound(rw, r)
			return
		}
		_, _ = rw.Write(data)
	})
	hosts := safehttptest.New(t, map[string]http.Handler{
		"get.halvo.dev":                 safehttptest.Redirect(target, http.StatusFound, func(p string) string { return strings.TrimPrefix(p, "/r") }),
		"objects.githubusercontent.com": asset,
		"evil.example":                  asset,
	})
	w.writeEnv("HALVO_UPDATE_BASE_URL=https://get.halvo.dev/r\nHALVO_UPDATE_CREDENTIALS_DIR=" + w.creds + "\nHALVO_UPDATE_RUNTIME_DIR=" + w.runD +
		"\nHALVO_UPDATE_HEALTH_URL=https://127.0.0.1:1\n")
	return hosts
}

// The root helper installs a release whose files reach it through one
// redirect from the download host to the asset host, still verified with
// the release keys; a redirect to another host is refused before anything
// is installed.
// Task: TASK-0326 AC-05
func TestApplyThroughDownloadHostRedirect(t *testing.T) {
	w := newWorld(t)
	hosts := w.throughDownloadHost(t, "https://objects.githubusercontent.com")
	env := w.env()
	release := hosts.Release(t)
	env.Fetch = func(helper.Config) (helper.Doer, helper.Doer, error) { return release.Unary(), release.Stream(), nil }
	run := w.request("1.2.0")
	if err := helper.Apply(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	st := w.state()
	if st.Run == nil || st.Run.RunID != run || st.Run.State != updates.StateSucceeded || st.Source != "https://get.halvo.dev/r" {
		t.Fatalf("state: %+v %+v", st, st.Run)
	}
	if !slices.Contains(hosts.Requests(), "https://objects.githubusercontent.com/releases/1.2.0/manifest.json.sigs") {
		t.Fatalf("the manifest did not come from the asset host: %v", hosts.Requests())
	}

	// A tampered asset behind the redirect still fails the signature check.
	w = newWorld(t)
	hosts = w.throughDownloadHost(t, "https://objects.githubusercontent.com")
	release = hosts.Release(t)
	env = w.env()
	env.Fetch = func(helper.Config) (helper.Doer, helper.Doer, error) { return release.Unary(), release.Stream(), nil }
	w.mu.Lock()
	w.files["releases/1.2.0/manifest.json"] = append(w.files["releases/1.2.0/manifest.json"], ' ')
	w.mu.Unlock()
	w.request("1.2.0")
	if err := helper.Apply(context.Background(), env); err == nil {
		t.Fatal("apply of a tampered manifest succeeded")
	}
	if st := w.state(); st.Run.State != updates.StateFailed || w.ran("/usr/bin/dpkg") {
		t.Fatalf("tampered manifest: %+v", st.Run)
	}
}

// Task: TASK-0326 AC-05
func TestApplyRefusesRedirectToForeignHost(t *testing.T) {
	w := newWorld(t)
	hosts := w.throughDownloadHost(t, "https://evil.example")
	release := hosts.Release(t)
	env := w.env()
	env.Fetch = func(helper.Config) (helper.Doer, helper.Doer, error) { return release.Unary(), release.Stream(), nil }
	w.request("1.2.0")
	if err := helper.Apply(context.Background(), env); err == nil {
		t.Fatal("apply through a foreign redirect succeeded")
	}
	if st := w.state(); st.Run.State != updates.StateFailed || w.ran("/usr/bin/dpkg") || w.markerExists() {
		t.Fatalf("run %+v", st.Run)
	}
	for _, r := range hosts.Requests() {
		if strings.HasPrefix(r, "https://evil.example") {
			t.Fatalf("the helper fetched %s", r)
		}
	}
}
