package docker

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/moby/moby/api/types/network"
)

// SPEC-0005 AC-17, D6, D-DOCK-01: every binding is published for TCP and
// UDP with its literal host address and port; the container port of the
// primary is container_port, an additional one keeps its number.
// AC: SPEC-0005 AC-17
func TestPublishedPorts(t *testing.T) {
	s := dockerSpec()
	r := &Runtime{config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 3}}
	ports := []runtime.PortBinding{
		{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 25566, ContainerPort: 25565, Primary: true},
		{HostIP: netip.MustParseAddr("127.0.0.2"), HostPort: 25566, ContainerPort: 25566}, // an additional binding keeps its port
		{HostIP: netip.MustParseAddr("0.0.0.0"), HostPort: 25570, ContainerPort: 25570},
		{HostIP: netip.MustParseAddr("::"), HostPort: 25570, ContainerPort: 25570},
	}
	options, err := r.createOptions(s, runtime.Launch{Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32, Ports: ports}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, h := options.Config, options.HostConfig
	want := map[string][]network.PortBinding{
		"25565/tcp": {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: "25566"}},
		"25565/udp": {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: "25566"}},
		"25566/tcp": {{HostIP: netip.MustParseAddr("127.0.0.2"), HostPort: "25566"}},
		"25566/udp": {{HostIP: netip.MustParseAddr("127.0.0.2"), HostPort: "25566"}},
		"25570/tcp": {{HostIP: netip.IPv4Unspecified(), HostPort: "25570"}, {HostIP: netip.IPv6Unspecified(), HostPort: "25570"}},
		"25570/udp": {{HostIP: netip.IPv4Unspecified(), HostPort: "25570"}, {HostIP: netip.IPv6Unspecified(), HostPort: "25570"}},
	}
	if len(c.ExposedPorts) != len(want) || len(h.PortBindings) != len(want) {
		t.Fatalf("exposed %v bindings %v", c.ExposedPorts, h.PortBindings)
	}
	for key, bindings := range want {
		port := network.MustParsePort(key)
		if _, ok := c.ExposedPorts[port]; !ok {
			t.Fatalf("%s not exposed", key)
		}
		got := h.PortBindings[port]
		if len(got) != len(bindings) {
			t.Fatalf("%s: %v", key, got)
		}
		for i := range got {
			if got[i] != bindings[i] {
				t.Fatalf("%s: %v want %v", key, got, bindings)
			}
		}
	}
	if h.NetworkMode != "halvo" || h.PublishAllPorts {
		t.Fatal("ports outside the Halvo bridge", h.NetworkMode)
	}
	// Without ports nothing is published.
	options, err = r.createOptions(s, runtime.Launch{Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32}, nil)
	if err != nil || len(options.Config.ExposedPorts) != 0 || len(options.HostConfig.PortBindings) != 0 {
		t.Fatal(options.HostConfig.PortBindings, err)
	}
	// Ports need the bridge, and launch bindings are checked again (S-15).
	for name, l := range map[string]runtime.Launch{
		"no network":    {Argv: []string{"/halvo-test-server"}, HeapMiB: 32, Ports: ports[:1]},
		"::1":           {Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32, Ports: []runtime.PortBinding{{HostIP: netip.IPv6Loopback(), HostPort: 25570, ContainerPort: 25570}}},
		"low port":      {Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32, Ports: []runtime.PortBinding{{HostIP: netip.IPv4Unspecified(), HostPort: 22, ContainerPort: 22}}},
		"duplicate":     {Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32, Ports: []runtime.PortBinding{ports[0], ports[0]}},
		"two primaries": {Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32, Ports: []runtime.PortBinding{ports[0], {HostIP: netip.MustParseAddr("127.0.0.3"), HostPort: 25567, ContainerPort: 25565, Primary: true}}},
	} {
		if _, err := r.createOptions(s, l, nil); runtime.Code(err) != "validation_failed" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// AC-17: Docker's bind errors map to allocation_in_use (proxy on and off
// wording) and an address missing on the host to allocation_unavailable.
// AC: SPEC-0005 AC-17
func TestBindFailure(t *testing.T) {
	for msg, want := range map[string]runtime.Failure{
		"driver failed programming external connectivity on endpoint halvo-srv (abc): Bind for 127.0.0.1:25566 failed: port is already allocated":                      "allocation_in_use",
		"failed to set up container networking: driver failed programming external connectivity: failed to bind host port 127.0.0.2:25566/tcp: address already in use": "allocation_in_use",
		"listen udp4 127.0.0.2:25566: bind: cannot assign requested address":                                                                                           "allocation_unavailable",
		"OCI runtime create failed": "",
	} {
		if got := bindFailure(errors.New(msg)); got != want {
			t.Errorf("%q → %q, want %q", msg, got, want)
		}
	}
}
