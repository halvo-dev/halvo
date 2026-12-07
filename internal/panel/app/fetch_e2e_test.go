//go:build halvo_e2e

package app

import (
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// The halvo_e2e release and egg index client reaches exactly the listed
// https test origins (D25, D38(13)) and nothing else; without the variable
// it is the public client unchanged.
func TestReleaseFetchTestOrigins(t *testing.T) {
	listed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "index") }))
	defer listed.Close()
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "x") }))
	defer other.Close()
	roots := x509.NewCertPool()
	roots.AddCert(listed.Certificate())
	roots.AddCert(other.Certificate())
	public, err := safehttp.NewPublic(safehttp.PublicConfig{RootCAs: roots})
	if err != nil {
		t.Fatal(err)
	}
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == TestOriginsEnv {
				return v
			}
			return ""
		}
	}
	f, err := releaseFetch(public.Unary(), safehttp.PolicyClientOptions{RootCAs: roots}, env(listed.URL))
	if err != nil {
		t.Fatal(err)
	}
	get := func(u string) (string, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
		if err != nil {
			return "", err
		}
		res, err := f.Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		return string(b), err
	}
	if body, err := get(listed.URL + "/channels/stable.json"); err != nil || body != "index" {
		t.Fatalf("listed origin: %q, %v", body, err)
	}
	if _, err := get(other.URL + "/channels/stable.json"); !errors.Is(err, safehttp.ErrWrongAuthority) {
		t.Fatalf("unlisted origin: %v", err)
	}
	if _, err := get("https://example.com/"); !errors.Is(err, safehttp.ErrWrongAuthority) {
		t.Fatalf("public origin with test origins set: %v", err)
	}
	for _, bad := range []string{"http://127.0.0.1:8443", "https://localhost:8443", "https://93.184.215.14:443", listed.URL + ",http://10.0.2.2:80"} {
		if _, err := releaseFetch(public.Unary(), safehttp.PolicyClientOptions{}, env(bad)); !errors.Is(err, safehttp.ErrInvalidTestOrigin) {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
	// The fresh-VM host is the QEMU user-network gateway, a private address.
	if _, err := releaseFetch(public.Unary(), safehttp.PolicyClientOptions{}, env("https://10.0.2.2:8443,"+listed.URL)); err != nil {
		t.Fatalf("private origin refused: %v", err)
	}
	if f, err := releaseFetch(public.Unary(), safehttp.PolicyClientOptions{}, env("")); err != nil || f != public.Unary() {
		t.Fatalf("no test origins: %v, %T", err, f)
	}
	if f, err := releaseFetch(public.Unary(), safehttp.PolicyClientOptions{}, nil); err != nil || f != public.Unary() {
		t.Fatalf("nil env: %v, %T", err, f)
	}
}
