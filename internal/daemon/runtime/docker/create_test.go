package docker

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/moby/moby/client"
)

// createDocker is a fake Docker API whose containers/create hangs until the
// client gives up, while the container appears in the list anyway (the
// ambiguous create of SPEC-0014 D68).
type createDocker struct {
	mu      sync.Mutex
	server  string
	name    string // the listed container's name, "" for the server's
	labels  string // its generation and command labels
	state   string
	removed []string
	lists   []string
}

func (d *createDocker) roundTrip(r *http.Request) (*http.Response, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	body, status := "", http.StatusOK
	path := r.URL.Path
	switch {
	case strings.HasSuffix(path, "/containers/halvo-"+d.server+"/json"):
		status, body = http.StatusNotFound, `{"message":"No such container"}`
	case strings.Contains(path, "/images/") && strings.HasSuffix(path, "/json"):
		body = `{"Id":"sha256:abc"}`
	case strings.HasSuffix(path, "/containers/create"):
		d.mu.Unlock()
		<-r.Context().Done()
		d.mu.Lock()
		return nil, r.Context().Err()
	case strings.HasSuffix(path, "/containers/json"):
		d.lists = append(d.lists, r.URL.Query().Get("filters"))
		body = fmt.Sprintf(`[{"Id":"created","Names":[%q],"State":%q,"Labels":{"halvo.server_id":%q,%s}}]`, "/"+cmp.Or(d.name, "halvo-"+d.server), d.state, d.server, d.labels)
	case strings.HasSuffix(path, "/containers/created/json"):
		body = fmt.Sprintf(`{"Id":"created","Config":{"Labels":{"halvo.server_id":%q,%s}},"State":{"Running":false,"ExitCode":0}}`, d.server, d.labels)
	case r.Method == http.MethodDelete && strings.HasSuffix(path, "/containers/created"):
		d.removed = append(d.removed, "created")
		status = http.StatusNoContent
	default:
		status, body = http.StatusNotFound, `{"message":"unexpected `+path+`"}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// SPEC-0014 AC-05, D68: after a containers/create that ends in a client-side
// timeout, the runtime re-observes by the halvo.server_id label: it adopts
// the container whose generation and command labels match the create, and
// removes one that does not match, so no orphan stays behind.
// AC: SPEC-0014 AC-05
func TestAmbiguousCreateIsReobserved(t *testing.T) {
	for _, tc := range []struct {
		name, container, labels string
		adopted, removed        bool
	}{
		{"adopt", "", `"halvo.generation":"1","halvo.command_id":"cmd-1"`, true, false},
		{"remove", "", `"halvo.generation":"1","halvo.command_id":"other-command"`, false, true},
		// A label of its image does not make a server's container a task (TASK-0651).
		{"adopt with a label of the image", "", `"halvo.generation":"1","halvo.command_id":"cmd-1","halvo.task":"true"`, true, false},
		// Nor do copied labels make another container the server's (TASK-0651).
		{"keep another container", "operators-own", `"halvo.generation":"1","halvo.command_id":"other-command"`, false, false},
		{"do not adopt another container", "operators-own", `"halvo.generation":"1","halvo.command_id":"cmd-1"`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := dockerSpec()
				d := &createDocker{server: s.GetServerId(), name: tc.container, labels: tc.labels, state: "created"}
				c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(d.roundTrip)}))
				if err != nil {
					t.Fatal(err)
				}
				r := &Runtime{client: c, config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 3}}
				defer func() { _ = r.Close() }()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				got, err := r.Create(ctx, s, runtime.Launch{Command: "cmd-1", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32})
				d.mu.Lock()
				defer d.mu.Unlock()
				if len(d.lists) != 1 || !strings.Contains(d.lists[0], "halvo.server_id="+s.GetServerId()) {
					t.Fatalf("no re-observation by label: %v", d.lists)
				}
				if adopted := err == nil && got != nil && got.ID == "created"; adopted != tc.adopted || (err == nil) != tc.adopted || (len(d.removed) == 1) != tc.removed {
					t.Fatalf("container %v, %v, removed %v", got, err, d.removed)
				}
			})
		})
	}
	// A running container of the server is never removed by the
	// re-observation.
	synctest.Test(t, func(t *testing.T) {
		s := dockerSpec()
		d := &createDocker{server: s.GetServerId(), labels: `"halvo.generation":"9","halvo.command_id":"x"`, state: "running"}
		c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(d.roundTrip)}))
		if err != nil {
			t.Fatal(err)
		}
		r := &Runtime{client: c, config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 3}}
		defer func() { _ = r.Close() }()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err = r.Create(ctx, s, runtime.Launch{Command: "cmd-1", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32}); err == nil || len(d.removed) != 0 {
			t.Fatalf("running container removed: %v %v", err, d.removed)
		}
	})
}
