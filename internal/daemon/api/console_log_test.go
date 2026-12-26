package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/datapath"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// oneConsole is the console backend of a single server.
type oneConsole struct {
	serverID string
	pipeline *console.Pipeline
}

func (c oneConsole) Pipeline(id string) (*console.Pipeline, bool) {
	return c.pipeline, id == c.serverID
}

func (h *filesHarness) console() *console.Pipeline {
	p := console.NewPipeline(nil)
	h.files.Console = oneConsole{serverID: h.serverID, pipeline: p}
	return p
}

func consoleLog(t *testing.T, h *filesHarness, query string) (int, []byte, http.Header) {
	t.Helper()
	endpoint, ok := datapath.Lookup("getConsoleLog")
	if !ok {
		t.Fatal("missing console log endpoint")
	}
	req := endpointRequest(t, h, endpoint, h.token(tokens.ScopeConsoleRead))
	req.URL.RawQuery = query
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, body, res.Header
}

func consoleLines(t *testing.T, h *filesHarness, query string) []string {
	t.Helper()
	status, body, header := consoleLog(t, h, query)
	if status != http.StatusOK || header.Get("Content-Type") != "application/json" || header.Get("Cache-Control") != "no-store" || len(body) > consoleTailBytes {
		t.Fatalf("%q: %d %v, %d bytes", query, status, header, len(body))
	}
	var answer map[string][]string
	if err := json.Unmarshal(body, &answer); err != nil || len(answer) != 1 || answer["lines"] == nil {
		t.Fatalf("%q: %.200s, %v", query, body, err)
	}
	return answer["lines"]
}

// Task: TASK-0560 AC-03
func TestConsoleLogTail(t *testing.T) {
	h := newFilesHarness(t)
	p := h.console()
	if got := consoleLines(t, h, ""); len(got) != 0 {
		t.Fatalf("nothing retained, got %q", got)
	}
	var all []string
	for i := range 150 {
		all = append(all, fmt.Sprintf("line %d \x1b[31m<é>\"", i))
		p.Line(all[i])
	}
	for query, n := range map[string]int{"": 100, "tail=100": 100, "tail=7": 7, "tail=1": 1} {
		if got := consoleLines(t, h, query); !slices.Equal(got, all[150-n:]) {
			t.Errorf("%q: %d lines from %q, want the last %d", query, len(got), got[0], n)
		}
	}
	if h.roots.acquisitions.Load() != 0 {
		t.Error("the console log opened the server's files")
	}
	h.files.Console = oneConsole{serverID: "another"}
	if status, body, _ := consoleLog(t, h, ""); status != http.StatusNotFound || !strings.Contains(string(body), `"not_found"`) {
		t.Fatalf("unknown server: %d %s", status, body)
	}
}

// Task: TASK-0560 AC-03 (S-07): the answer stays within 1 MiB after JSON
// escaping, drops the oldest lines and always holds the newest.
func TestConsoleLogOutputCeiling(t *testing.T) {
	h := newFilesHarness(t)
	p := h.console()
	for i := range 15 {
		p.Line(strings.Repeat("\x01", 65535) + string(rune('a'+i))) // six bytes each when encoded
	}
	got := consoleLines(t, h, "")
	if len(got) != 2 || !strings.HasSuffix(got[0], "n") || !strings.HasSuffix(got[1], "o") {
		t.Fatalf("%d lines", len(got))
	}
}

// Task: TASK-0560 (S-03): a revoked grant gets no console line.
func TestConsoleLogRevoked(t *testing.T) {
	h := newFilesHarness(t)
	h.console().Line("secret content")
	session := revocation.Session{UserID: h.userID, ServerID: h.serverID, AuthVersion: 1, GrantGeneration: 1}
	if err := h.authority.Apply(t.Context(), []store.RevocationEntry{{Seq: 1, UserID: h.userID, AuthVersion: 2}}, 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.authority.Check(session); !errors.Is(err, revocation.ErrRevoked) {
		t.Fatal("the harness did not revoke", err)
	}
	status, body, _ := consoleLog(t, h, "")
	if status != http.StatusUnauthorized || !strings.Contains(string(body), `"session_revoked"`) || strings.Contains(string(body), "secret content") {
		t.Fatalf("%d %s", status, body)
	}
}
