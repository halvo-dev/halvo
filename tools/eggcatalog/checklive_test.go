package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// liveServer serves a catalog built for its own https URL and signed with
// key; mod may change a response.
func liveServer(t *testing.T, key *releasetest.Key, mod func(w http.ResponseWriter, r *http.Request) bool) (*httptest.Server, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "site")
	files := http.FileServer(http.Dir(dir))
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mod != nil && mod(w, r) {
			return
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	cat := catalogWith(t, "schema: 1\nbase_url: "+srv.URL+"\ninclude_all_bundled: true\nbundled_license: AGPL-3.0-only\neggs: []\n", nil)
	if err := build(t.Context(), buildOptions{Catalog: cat, Out: dir, IssuedAt: testIssued}); err != nil {
		t.Fatal(err)
	}
	signTree(t, dir, key)
	return srv, dir
}

func liveOpts(t *testing.T, srv *httptest.Server, key *releasetest.Key, now time.Time, out *bytes.Buffer) liveOptions {
	t.Helper()
	check, err := eggindex.NewCatalogChecker(key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	return liveOptions{URL: srv.URL + "/index.json", BaseURL: srv.URL, Check: check, Client: srv.Client(),
		Now: func() time.Time { return now }, Warn: 10 * 24 * time.Hour, Eggs: true, GitHub: true, Stdout: out}
}

// TestCheckLiveExpiry: check-live passes quietly with more than 10 days
// left, warns within 10 days of expires_at and fails once the index has
// expired (fixed clock, local server).
// Task: TASK-0619 AC-04
// AC: SPEC-0012 AC-10
func TestCheckLiveExpiry(t *testing.T) {
	key := releasetest.NewKey(t)
	srv, _ := liveServer(t, key, nil)
	expires := testIssued.Add(30 * 24 * time.Hour)

	var out bytes.Buffer
	if err := checkLive(t.Context(), liveOpts(t, srv, key, expires.Add(-15*24*time.Hour), &out)); err != nil {
		t.Fatalf("15 days left: %v", err)
	}
	if strings.Contains(out.String(), "warning") || !strings.Contains(out.String(), "ok:") {
		t.Fatalf("15 days left:\n%s", out.String())
	}

	out.Reset()
	if err := checkLive(t.Context(), liveOpts(t, srv, key, expires.Add(-5*24*time.Hour), &out)); err != nil {
		t.Fatalf("5 days left: %v", err)
	}
	if !strings.Contains(out.String(), "warning: the egg catalog expires in 120h0m0s") || !strings.Contains(out.String(), "::warning title=egg catalog::") {
		t.Fatalf("5 days left, no warning:\n%s", out.String())
	}

	out.Reset()
	err := checkLive(t.Context(), liveOpts(t, srv, key, expires, &out))
	if err == nil || !strings.Contains(err.Error(), "index_expired") {
		t.Fatalf("expired: err = %v", err)
	}
}

// TestCheckLiveRefuses: check-live refuses a foreign signature, a tampered
// egg, a missing signature document, answers above the eggindex limits and
// a redirect to http (S-07).
// Task: TASK-0619 AC-04
// Task: TASK-0619 NEG-02
// AC: SPEC-0012 AC-10
func TestCheckLiveRefuses(t *testing.T) {
	key := releasetest.NewKey(t)
	now := testNow
	for name, c := range map[string]struct {
		mod  func(dir string) func(w http.ResponseWriter, r *http.Request) bool
		key  *releasetest.Key
		want string
	}{
		"foreign key": {key: releasetest.NewKey(t), want: "signature_invalid"},
		"no signature document": {mod: func(string) func(http.ResponseWriter, *http.Request) bool {
			return func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, ".sigs") {
					http.NotFound(w, r)
					return true
				}
				return false
			}
		}, want: "HTTP 404"},
		"tampered egg": {mod: func(string) func(http.ResponseWriter, *http.Request) bool {
			return func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasPrefix(r.URL.Path, "/eggs/") {
					_, _ = w.Write([]byte(`{"format":"halvo.egg/v1"}`))
					return true
				}
				return false
			}
		}, want: "egg_sha256_mismatch"},
		"egg above the import limit": {mod: func(string) func(http.ResponseWriter, *http.Request) bool {
			return func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasPrefix(r.URL.Path, "/eggs/") {
					_, _ = w.Write(make([]byte, eggindex.MaxEggBytes+1))
					return true
				}
				return false
			}
		}, want: "larger than"},
		"index above 1 MiB": {mod: func(string) func(http.ResponseWriter, *http.Request) bool {
			return func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/index.json" {
					_, _ = w.Write(make([]byte, eggindex.MaxIndexBytes+1))
					return true
				}
				return false
			}
		}, want: "larger than"},
		"signature document above 16 KiB": {mod: func(string) func(http.ResponseWriter, *http.Request) bool {
			return func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, ".sigs") {
					_, _ = w.Write(make([]byte, eggindex.MaxSigsBytes+1))
					return true
				}
				return false
			}
		}, want: "larger than"},
		"redirect to http": {mod: func(string) func(http.ResponseWriter, *http.Request) bool {
			return func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/index.json" {
					http.Redirect(w, r, "http://example.invalid/index.json", http.StatusFound)
					return true
				}
				return false
			}
		}, want: "non-https"},
	} {
		t.Run(name, func(t *testing.T) {
			var hook func(http.ResponseWriter, *http.Request) bool
			srv, dir := liveServer(t, key, func(w http.ResponseWriter, r *http.Request) bool {
				if hook != nil {
					return hook(w, r)
				}
				return false
			})
			if c.mod != nil {
				hook = c.mod(dir)
			}
			if c.key != nil {
				signTree(t, dir, c.key)
			}
			var out bytes.Buffer
			err := checkLive(t.Context(), liveOpts(t, srv, key, now, &out))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	// The request timeout is the panel's fetch timeout.
	if fetchTimeout != 20*time.Second || eggindex.FetchTimeout != fetchTimeout {
		t.Fatalf("fetch timeout %s, the panel's is %s", fetchTimeout, eggindex.FetchTimeout)
	}
}
