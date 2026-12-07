//go:build halvo_e2e

package helper

import (
	"bytes"
	"context"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fetchAll(c Doer, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return io.ReadAll(resp.Body)
}

// D38(13): the fresh-VM release host is https on a private address
// (https://10.0.2.2:10444, the QEMU slirp host); the halvo_systemd container
// test uses http on loopback. Both stream artifacts beyond the 1 MiB unary
// bound; nothing else is reachable.
func TestTestOriginFetchStreamsHTTPAndHTTPS(t *testing.T) {
	big := bytes.Repeat([]byte("p"), 3<<20)
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/artifact", http.StatusFound)
			return
		}
		_, _ = w.Write(big)
	})
	tlsSrv := httptest.NewTLSServer(serve)
	defer tlsSrv.Close()
	plainSrv := httptest.NewServer(serve)
	defer plainSrv.Close()
	other := httptest.NewServer(serve)
	defer other.Close()
	roots := x509.NewCertPool()
	roots.AddCert(tlsSrv.Certificate())

	unary, stream, err := testOriginFetch([]string{tlsSrv.URL, plainSrv.URL}, roots)
	if err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{tlsSrv.URL, plainSrv.URL} {
		got, err := fetchAll(stream, base+"/artifact")
		if err != nil || !bytes.Equal(got, big) {
			t.Fatalf("stream %s: %d bytes, %v", base, len(got), err)
		}
		if _, err := fetchAll(unary, base+"/artifact"); err == nil {
			t.Fatalf("unary %s read past its 1 MiB bound", base)
		}
		if _, err := fetchAll(stream, base+"/redirect"); err == nil || !strings.Contains(err.Error(), "redirect") {
			t.Fatalf("stream %s followed a redirect: %v", base, err)
		}
	}
	if _, err := fetchAll(stream, other.URL+"/artifact"); err == nil || !strings.Contains(err.Error(), "unlisted") {
		t.Fatalf("unlisted origin: %v", err)
	}
	if _, err := fetchAll(stream, "https://1.1.1.1:443/artifact"); err == nil || !strings.Contains(err.Error(), "unlisted") {
		t.Fatalf("public address: %v", err)
	}
	// Without the test CA the https origin fails verification.
	_, noRoots, err := testOriginFetch([]string{tlsSrv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fetchAll(noRoots, tlsSrv.URL+"/artifact"); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
}

func TestTestOriginFetchOrigins(t *testing.T) {
	if _, _, err := defaultFetch(Config{TestOrigins: []string{"https://10.0.2.2:10444", "http://127.0.0.1:8080"}}); err != nil {
		t.Fatalf("fresh-VM release host refused: %v", err)
	}
	for _, o := range []string{"https://1.1.1.1:443", "http://8.8.8.8:80", "https://example.com:443", "https://10.0.2.2", "ftp://127.0.0.1:21"} {
		if _, _, err := defaultFetch(Config{TestOrigins: []string{o}}); err == nil {
			t.Errorf("%s accepted as a test origin", o)
		}
	}
}
