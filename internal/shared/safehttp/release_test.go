package safehttp_test

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/safehttp/safehttptest"
)

func releaseGet(t *testing.T, d interface {
	Do(*http.Request) (*http.Response, error)
}, method, u string) (string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := d.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// Task: TASK-0326 AC-02
func TestAttackReleaseRedirectAllowed(t *testing.T) {
	for _, s := range []string{
		"https://github.com/halvo-dev/halvo/releases/download/v1.2.3/manifest.json",
		"https://objects.githubusercontent.com/x", "https://release-assets.githubusercontent.com/x?sig=1",
		"https://GitHub.com/x", "https://github.com:443/x",
	} {
		u, err := url.Parse(s)
		if err != nil || !safehttp.ReleaseRedirectAllowed(u) {
			t.Errorf("refused %s (%v)", s, err)
		}
	}
	for _, s := range []string{
		"http://github.com/x", "https://evil.example/x", "https://github.com.evil.example/x",
		"https://user@github.com/x", "https://github.com:8443/x", "https://raw.githubusercontent.com/x",
		"https://140.82.121.4/x", "https://[2606:50c0:8000::154]/x", "https://get.halvo.dev/releases/1/x",
		"ftp://github.com/x", "https:github.com",
	} {
		u, err := url.Parse(s)
		if err == nil && safehttp.ReleaseRedirectAllowed(u) {
			t.Errorf("allowed %s", s)
		}
	}
	if safehttp.ReleaseRedirectAllowed(nil) {
		t.Error("allowed nil")
	}
	// The list is a copy: changing it widens nothing.
	hosts := safehttp.ReleaseRedirectHosts()
	hosts[0] = "evil.example"
	if slices.Contains(safehttp.ReleaseRedirectHosts(), "evil.example") {
		t.Error("ReleaseRedirectHosts returned the list itself")
	}
}

// Task: TASK-0326 AC-02
// Task: TASK-0326 AC-05
func TestReleaseClientRedirects(t *testing.T) {
	asset := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "asset "+html.EscapeString(r.URL.Path))
	})
	gh := "https://github.com/halvo-dev/halvo/releases/download"
	hosts := safehttptest.New(t, map[string]http.Handler{
		"get.halvo.dev": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			to := map[string]string{
				"/one":          "https://objects.githubusercontent.com/one",
				"/three":        gh + "/two",
				"/four":         gh + "/four-1",
				"/evil":         "https://evil.example/x",
				"/http":         "http://github.com/x",
				"/ip":           "https://140.82.121.10/x",
				"/ip6":          "https://[2606:50c0:8000::154]/x",
				"/userinfo":     (&url.URL{Scheme: "https", User: url.UserPassword("u", "p"), Host: "github.com", Path: "/x"}).String(),
				"/port":         "https://github.com:8443/x",
				"/temporary307": "https://objects.githubusercontent.com/t",
			}[r.URL.Path]
			if to == "" {
				http.NotFound(w, r)
				return
			}
			status := http.StatusFound
			if r.URL.Path == "/temporary307" {
				status = http.StatusTemporaryRedirect
			}
			http.Redirect(w, r, to, status)
		}),
		"github.com": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch strings.TrimPrefix(r.URL.Path, "/halvo-dev/halvo/releases/download") {
			case "/two":
				http.Redirect(w, r, gh+"/two-1", http.StatusFound)
			case "/two-1":
				http.Redirect(w, r, "https://release-assets.githubusercontent.com/three", http.StatusFound)
			case "/four-1":
				http.Redirect(w, r, gh+"/four-2", http.StatusFound)
			case "/four-2":
				http.Redirect(w, r, gh+"/four-3", http.StatusFound)
			case "/four-3":
				http.Redirect(w, r, "https://objects.githubusercontent.com/four", http.StatusFound)
			default:
				http.NotFound(w, r)
			}
		}),
		"objects.githubusercontent.com":        asset,
		"release-assets.githubusercontent.com": asset,
		"evil.example":                         asset,
	})
	c := hosts.Release(t)
	for _, d := range []safehttp.Doer{c.Unary(), c.Stream()} {
		if body, err := releaseGet(t, d, http.MethodGet, "https://get.halvo.dev/one"); err != nil || body != "asset /one" {
			t.Errorf("one hop: %q, %v", body, err)
		}
		if body, err := releaseGet(t, d, http.MethodGet, "https://get.halvo.dev/three"); err != nil || body != "asset /three" {
			t.Errorf("three hops: %q, %v", body, err)
		}
		if _, err := releaseGet(t, d, http.MethodGet, "https://get.halvo.dev/four"); !errors.Is(err, safehttp.ErrRedirect) {
			t.Errorf("four hops: %v, want ErrRedirect", err)
		}
		if body, err := releaseGet(t, d, http.MethodGet, "https://get.halvo.dev/temporary307"); err != nil || body != "asset /t" {
			t.Errorf("307 GET: %q, %v", body, err)
		}
		for _, p := range []string{"/evil", "/http", "/ip", "/ip6", "/userinfo", "/port"} {
			if _, err := releaseGet(t, d, http.MethodGet, "https://get.halvo.dev"+p); !errors.Is(err, safehttp.ErrRedirect) {
				t.Errorf("%s: %v, want ErrRedirect", p, err)
			}
		}
	}
	for _, seen := range hosts.Requests() {
		if strings.HasPrefix(seen, "https://evil.example") {
			t.Errorf("a refused target was requested: %s", seen)
		}
	}
	if slices.ContainsFunc(hosts.Requests(), func(s string) bool { return strings.HasSuffix(s, "objects.githubusercontent.com/four") }) {
		t.Error("the fourth redirect was followed")
	}
	// A POST is never redirected.
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://get.halvo.dev/temporary307", strings.NewReader("x"))
	resp, err := c.Unary().Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, safehttp.ErrRedirect) {
		t.Errorf("POST 307: %v, want ErrRedirect", err)
	}
	if _, err := safehttp.NewRelease(safehttp.PublicConfig{MaxRedirects: 5}); err == nil {
		t.Error("NewRelease accepted another redirect count")
	}
}

// Task: TASK-0326 AC-02
func TestAttackReleaseClientKeepsPublicDialPolicy(t *testing.T) {
	hosts := safehttptest.New(t, map[string]http.Handler{
		"get.halvo.dev": safehttptest.Redirect("https://github.com", http.StatusFound, nil),
	})
	cfg := hosts.Config()
	// github.com resolves to a private address: the hop is dialed through
	// the public policy and refused.
	cfg.Resolver = privateGitHub{cfg.Resolver}
	c, err := safehttp.NewRelease(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	if _, err := releaseGet(t, c.Unary(), http.MethodGet, "https://get.halvo.dev/x"); !errors.Is(err, safehttp.ErrBlockedAddress) {
		t.Errorf("redirect to a host with a private address: %v, want ErrBlockedAddress", err)
	}
}

type privateGitHub struct{ next safehttp.Resolver }

func (p privateGitHub) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	if host == "github.com" {
		return []netip.Addr{netip.MustParseAddr("10.0.0.7")}, nil
	}
	return p.next.LookupNetIP(ctx, network, host)
}
