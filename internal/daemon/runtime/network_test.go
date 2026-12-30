package runtime

import (
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
)

// SPEC-0013 D1, D3, D32(2), TASK-0120 forward note (fail closed): only
// UNSPECIFIED reads as BRIDGE; a MACVLAN spec carries canonical IPv4
// addresses and no ports or egress address.
func TestValidateNetwork(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	macvlan := func() *daemonv1.ServerSpec {
		s := validSpec()
		s.Network = &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_MACVLAN, AddressV4: "192.168.50.130", Gateway: "192.168.50.1"}
		return s
	}
	for name, s := range map[string]*daemonv1.ServerSpec{
		"unset": validSpec(),
		"bridge": func() *daemonv1.ServerSpec {
			s := validSpec()
			s.Network = &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_BRIDGE}
			return s
		}(),
		"macvlan": macvlan(),
	} {
		if err := policy.Validate(s); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	if !IsMacvlan(macvlan()) || IsMacvlan(validSpec()) {
		t.Fatal("IsMacvlan")
	}
	cases := map[string]func(*daemonv1.ServerSpec){
		"unknown mode": func(s *daemonv1.ServerSpec) { s.Network.Mode = 5 },
		"network name": func(s *daemonv1.ServerSpec) { s.Network.NetworkName = "backend" },
		"ports": func(s *daemonv1.ServerSpec) {
			s.Ports = []*daemonv1.PortBinding{{HostIp: "0.0.0.0", HostPort: 25565, ContainerPort: 25565, Primary: true}}
		},
		"egress":           func(s *daemonv1.ServerSpec) { s.EgressIp = "203.0.113.7" },
		"no address":       func(s *daemonv1.ServerSpec) { s.Network.AddressV4 = "" },
		"ipv6 address":     func(s *daemonv1.ServerSpec) { s.Network.AddressV4 = "fd00::5" },
		"mapped address":   func(s *daemonv1.ServerSpec) { s.Network.AddressV4 = "::ffff:192.168.50.130" },
		"padded address":   func(s *daemonv1.ServerSpec) { s.Network.AddressV4 = "192.168.050.130" },
		"loopback":         func(s *daemonv1.ServerSpec) { s.Network.AddressV4 = "127.0.0.5" },
		"link-local":       func(s *daemonv1.ServerSpec) { s.Network.AddressV4 = "169.254.169.254" },
		"no gateway":       func(s *daemonv1.ServerSpec) { s.Network.Gateway = "" },
		"gateway is self":  func(s *daemonv1.ServerSpec) { s.Network.Gateway = s.Network.AddressV4 },
		"bridge with addr": func(s *daemonv1.ServerSpec) { s.Network.Mode = daemonv1.NetworkMode_NETWORK_MODE_BRIDGE },
		"unspecified addr": func(s *daemonv1.ServerSpec) { s.Network.Mode = daemonv1.NetworkMode_NETWORK_MODE_UNSPECIFIED },
	}
	for name, mutate := range cases {
		s := proto.Clone(macvlan()).(*daemonv1.ServerSpec)
		mutate(s)
		if err := policy.Validate(s); Code(err) != "validation_failed" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// SPEC-0017 D3, D4: which fields belong to HOST and CUSTOM. Everything else is
// refused, so no field is ignored that the panel meant.
// Task: TASK-0559 Negative 1, Negative 2
func TestValidateHostAndCustomNetwork(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	host, custom := daemonv1.NetworkMode_NETWORK_MODE_HOST, daemonv1.NetworkMode_NETWORK_MODE_CUSTOM
	port := func(ip string) []*daemonv1.PortBinding {
		return []*daemonv1.PortBinding{{HostIp: ip, HostPort: 25570, ContainerPort: 25565, Primary: true}}
	}
	for _, tc := range []struct {
		name   string
		net    *daemonv1.ServerNetwork
		ports  []*daemonv1.PortBinding
		egress string
		ok     bool
	}{
		{"host", &daemonv1.ServerNetwork{Mode: host}, port("203.0.113.7"), "", true},
		{"host without ports", &daemonv1.ServerNetwork{Mode: host}, nil, "", true},
		{"host with an address", &daemonv1.ServerNetwork{Mode: host, AddressV4: "192.168.50.130"}, nil, "", false},
		{"host with a gateway", &daemonv1.ServerNetwork{Mode: host, Gateway: "192.168.50.1"}, nil, "", false},
		{"host with a network", &daemonv1.ServerNetwork{Mode: host, NetworkName: "backend"}, nil, "", false},
		{"host with an outgoing address", &daemonv1.ServerNetwork{Mode: host}, port("203.0.113.7"), "203.0.113.7", false},
		{"custom bridge", &daemonv1.ServerNetwork{Mode: custom, NetworkName: "backend"}, port("0.0.0.0"), "", true},
		{"custom macvlan", &daemonv1.ServerNetwork{Mode: custom, NetworkName: "lan", AddressV4: "192.168.50.130", Gateway: "192.168.50.1"}, nil, "", true},
		{"custom without a name", &daemonv1.ServerNetwork{Mode: custom}, nil, "", false},
		{"custom with a container's network", &daemonv1.ServerNetwork{Mode: custom, NetworkName: "container:abc"}, nil, "", false},
		{"custom with a path", &daemonv1.ServerNetwork{Mode: custom, NetworkName: "../backend"}, nil, "", false},
		{"custom with an option", &daemonv1.ServerNetwork{Mode: custom, NetworkName: "-backend"}, nil, "", false},
		{"custom with an address and ports", &daemonv1.ServerNetwork{Mode: custom, NetworkName: "lan", AddressV4: "192.168.50.130", Gateway: "192.168.50.1"}, port("0.0.0.0"), "", false},
		{"custom without a gateway", &daemonv1.ServerNetwork{Mode: custom, NetworkName: "lan", AddressV4: "192.168.50.130"}, nil, "", false},
		{"custom with an outgoing address", &daemonv1.ServerNetwork{Mode: custom, NetworkName: "backend"}, port("203.0.113.7"), "203.0.113.7", false},
		{"bridge with a network", &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_BRIDGE, NetworkName: "backend"}, nil, "", false},
	} {
		s := validSpec()
		s.ContainerPort, s.Network, s.Ports, s.EgressIp = 25565, tc.net, tc.ports, tc.egress
		if err := policy.Validate(s); (err == nil) != tc.ok || err != nil && Code(err) != "validation_failed" {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// SPEC-0017 D3: without a port mapping the game binds its allocation itself.
// Task: TASK-0559 AC-01
func TestEndpoint(t *testing.T) {
	s := validSpec()
	s.ContainerPort = 25565
	s.Ports = []*daemonv1.PortBinding{
		{HostIp: "203.0.113.7", HostPort: 25580, ContainerPort: 25580},
		{HostIp: "203.0.113.8", HostPort: 25570, ContainerPort: 25565, Primary: true},
	}
	check := func(what, ip string, port uint32) {
		t.Helper()
		if gotIP, gotPort := Endpoint(s); gotIP != ip || gotPort != port {
			t.Errorf("%s: %s:%d, want %s:%d", what, gotIP, gotPort, ip, port)
		}
	}
	check("bridge", "0.0.0.0", 25565)
	s.Network = &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_CUSTOM, NetworkName: "backend"}
	check("custom", "0.0.0.0", 25565)
	s.Network = &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_HOST}
	check("host", "203.0.113.8", 25570)
	s.Ports = s.Ports[:1]
	check("host without a primary", "0.0.0.0", 25565)
}
