package docker

import (
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/client"
)

// Nothing the daemon creates switches the OOM killer off. Cgroup v2 cannot do
// it, and on cgroup v1 a container without it would hang at its memory limit.
// The request is checked as it is sent, so that a new field is noticed too.
//
// Task: TASK-0558 AC-01
func TestAttackOOMKillerStaysOn(t *testing.T) {
	spec := dockerSpec()
	r, _ := recorder(t, spec)
	var sent []string
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(func(q *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(q.Body)
		if err != nil {
			return nil, err
		}
		sent = append(sent, string(body))
		return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"Id":"x"}`)), Request: q}, nil
	})}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()

	server, err := r.createOptions(spec, runtime.Launch{Image: spec.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.ContainerCreate(t.Context(), server); err != nil {
		t.Fatal(err)
	}
	task, err := taskHostConfig(installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.ContainerCreate(t.Context(), client.ContainerCreateOptions{Config: server.Config, HostConfig: task}); err != nil {
		t.Fatal(err)
	}
	r.client = c
	id := ids.New(ids.Server)
	if _, err = r.CreateSandbox(t.Context(), macvlan.SandboxSpec{Network: macvlan.NetworkName, ServerID: id, Name: macvlan.SandboxPrefix + id, Image: "sha256:" + strings.Repeat("a", 64), Address: netip.MustParseAddr("192.0.2.7"), UID: 988, GID: 988}); err != nil {
		t.Fatal(err)
	}

	if len(sent) != 3 {
		t.Fatalf("%d create requests", len(sent))
	}
	for i, body := range sent {
		var got struct {
			HostConfig struct {
				Memory, MemorySwap int64
				OomKillDisable     *bool
				OomScoreAdj        int
			}
		}
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if h := got.HostConfig; h.Memory <= 0 || h.MemorySwap <= 0 || h.OomScoreAdj != 0 || h.OomKillDisable != nil && *h.OomKillDisable {
			t.Errorf("request %d: %+v", i, h)
		}
	}
}
