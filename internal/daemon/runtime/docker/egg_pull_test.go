package docker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/moby/moby/client"
)

const pulledRef = "registry.example/team/game@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func pull(t *testing.T, ctx context.Context, body io.Reader) ([]string, error) { //nolint:revive // t first, as in every helper here
	t.Helper()
	transport := dockerTransport(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/images/create") {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(body), Request: r}, nil
	})
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{client: c}
	defer func() { _ = r.Close() }()
	var lines []string
	out := console.NewPullOutput(func(s string) { lines = append(lines, s) }, nil)
	err = r.Pull(console.WithPullOutput(ctx, out), pulledRef, nil)
	return lines, err
}

// Task: TASK-0560 AC-02
func TestPullReportsProgress(t *testing.T) {
	stream := `{"status":"Pulling from team/game","id":"sha256:aa"}` + "\r\n" +
		`{"status":"Downloading","progressDetail":{"current":1048576,"total":4194304},"id":"abc"}` + "\r\n" +
		`{"status":"Status: Downloaded newer image {[\"x\\"}` + "\r\n"
	lines, err := pull(t, t.Context(), strings.NewReader(stream))
	if err != nil || len(lines) != 2 || lines[0] != "sha256:aa: Pulling from team/game" || lines[1] != `Status: Downloaded newer image {["x\` {
		t.Fatalf("lines = %q, err = %v", lines, err)
	}
	// Without an output the pull is the same.
	if err := readPull(t.Context(), io.NopCloser(strings.NewReader(stream)), nil); err != nil {
		t.Fatal(err)
	}
}

// Task: TASK-0560 AC-02 (S-07): an error in the stream, a broken stream and a
// message beyond the limits fail the pull.
func TestPullStreamFailures(t *testing.T) {
	ok := `{"status":"Downloading"}` + "\n"
	for name, tc := range map[string]struct {
		body string
		want string
	}{
		"error":          {ok + `{"errorDetail":{"code":500,"message":"toomanyrequests: secret"},"error":"toomanyrequests: secret"}`, "toomanyrequests: secret"},
		"cut off":        {ok + `{"status":"Down`, "unexpected EOF"},
		"not JSON":       {ok + `<html>`, "invalid character"},
		"long status":    {ok + `{"status":"` + strings.Repeat("a", maxPullMessage) + `"}`, errPullStream.Error()},
		"endless spaces": {ok + strings.Repeat(" ", maxPullMessage+1) + ok, errPullStream.Error()},
		"deep":           {ok + `{"aux":` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}`, errPullStream.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			lines, err := pull(t, t.Context(), strings.NewReader(tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(lines) != 2 || lines[0] != "Downloading" || lines[1] != "failed" {
				t.Fatalf("lines = %q", lines)
			}
		})
	}
	// The limit is per message, not for the whole pull.
	if _, err := pull(t, t.Context(), strings.NewReader(strings.Repeat(ok, 20000))); err != nil {
		t.Fatalf("a long pull failed: %v", err)
	}
}

// A registry that stalls ends with the pull deadline.
func TestPullEndsAtItsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		body, w := io.Pipe()
		defer func() { _ = w.Close() }()
		if err := readPull(ctx, body, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}
