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
		"unknown mode": func(s *daemonv1.ServerSpec) { s.Network.Mode = 3 },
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
