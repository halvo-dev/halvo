//go:build halvo_e2e

package platform

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The halvo_e2e release client reaches exactly the listed test origins and
// downloads packages beyond safehttp's 1 MiB unary bound.
func TestTestOriginFetcher(t *testing.T) {
	big := bytes.Repeat([]byte("p"), 3<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(big) }))
	defer srv.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "x") }))
	defer other.Close()
	t.Setenv(TestOriginsEnv, srv.URL)
	f, err := releaseFetcher(srv.URL + "/halvo")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err = f.Download(t.Context(), srv.URL+"/halvo/x.deb", int64(len(big)), &buf, nil); err != nil || buf.Len() != len(big) {
		t.Fatalf("download %d bytes: %v", buf.Len(), err)
	}
	if err = f.Download(t.Context(), other.URL+"/x.deb", 1, io.Discard, nil); err == nil || !strings.Contains(err.Error(), "unlisted") {
		t.Fatalf("unlisted origin: %v", err)
	}
	if _, err = releaseFetcher("http://127.0.0.1:1/x?y=1"); err == nil {
		t.Fatal("query accepted")
	}
}
