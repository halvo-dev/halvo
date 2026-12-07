//go:build halvo_e2e

package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// SPEC-0014 D39, D76: in halvo_e2e builds a pull reaches the listed test
// origins through safehttp.NewTestOriginClient, plain http included, and
// nothing else.
func TestPullThroughTestOriginClient(t *testing.T) {
	p := newPullHarness(t, fileops.PullConfig{})
	origin := p.source.URL // http://127.0.0.1:<port>
	client, err := safehttp.NewTestOriginClient([]string{origin}, safehttp.PolicyClientOptions{MaxRedirects: 5})
	if err != nil {
		t.Fatal(err)
	}
	p.ops.Pull.Client = client
	res, body := p.pull(t, fmt.Sprintf(`{"url":"%s/dl/file.jar","directory":".","use_header_name":false,"foreground":true}`, origin))
	op := decodeJSON[daemonapi.FileOperation](t, body)
	if res.StatusCode != http.StatusAccepted || op.State != "succeeded" || op.Target == nil || *op.Target != "file.jar" {
		t.Fatal("test origin pull", res.StatusCode, string(body))
	}
	if got, _ := os.ReadFile(filepath.Join(p.data, "file.jar")); string(got) != "hello world" {
		t.Fatalf("content %q", got)
	}
	// Another loopback port is not a listed origin.
	other := strings.Replace(origin, "127.0.0.1", "127.0.0.2", 1)
	if res, body = p.pull(t, fmt.Sprintf(`{"url":"%s/dl/file.jar","directory":".","filename":"x.jar","use_header_name":false,"foreground":false}`, other)); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "pull_target_forbidden") {
		t.Fatal("unlisted origin", res.StatusCode, string(body))
	}
}
