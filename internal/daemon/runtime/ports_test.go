package runtime

import (
	"net/netip"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

func pb(ip string, host, ctr uint32, primary bool) *daemonv1.PortBinding {
	return &daemonv1.PortBinding{HostIp: ip, HostPort: host, ContainerPort: ctr, Primary: primary}
}

var own = []uint16{8443, 2022}

// SPEC-0005 AC-17, D2, D6, D12: the allowed forms pass and come back as
// typed bindings in input order.
// AC: SPEC-0005 AC-17
func TestValidateBindingsAccepts(t *testing.T) {
	in := []*daemonv1.PortBinding{
		pb("127.0.0.1", 25566, 25565, true),
		pb("127.0.0.2", 25570, 25570, false),
		pb("0.0.0.0", 25571, 25571, false),
		pb("::", 25571, 25571, false), // the other family's wildcard does not overlap
		pb("203.0.113.5", 25572, 25572, false),
		pb("10.1.2.3", 25573, 25573, false),
		pb("100.64.0.9", 25574, 25574, false),
		pb("2001:db8::5", 25575, 25575, false),
		pb("fd12::5", 25576, 25576, false),
		pb("203.0.113.5", 1024, 1024, false),
		pb("203.0.113.5", 65535, 65535, false),
	}
	got, err := ValidateBindings(in, own, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(in) || got[0] != (PortBinding{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 25566, ContainerPort: 25565, Primary: true}) || got[3].HostIP != netip.IPv6Unspecified() {
		t.Fatalf("%+v", got)
	}
	if got, err := ValidateBindings(nil, own, false); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

// AC-17: every invalid binding of a manipulated spec is validation_failed.
// AC: SPEC-0005 AC-17
func TestAttackHostileBindings(t *testing.T) {
	ok := pb("203.0.113.5", 25566, 25565, true)
	cases := map[string][]*daemonv1.PortBinding{
		"::1":                 {pb("::1", 25570, 25570, false)},
		"name":                {pb("localhost", 25570, 25570, false)},
		"empty ip":            {pb("", 25570, 25570, false)},
		"zone":                {pb("fe80::1%eth0", 25570, 25570, false)},
		"link-local v4":       {pb("169.254.1.1", 25570, 25570, false)},
		"link-local v6":       {pb("fe80::1", 25570, 25570, false)},
		"multicast v4":        {pb("224.0.0.1", 25570, 25570, false)},
		"multicast v6":        {pb("ff02::1", 25570, 25570, false)},
		"broadcast":           {pb("255.255.255.255", 25570, 25570, false)},
		"this network":        {pb("0.1.2.3", 25570, 25570, false)},
		"mapped":              {pb("::ffff:203.0.113.5", 25570, 25570, false)},
		"ipv4-compatible":     {pb("::203.0.113.5", 25570, 25570, false)},
		"non-canonical v6":    {pb("2001:DB8::5", 25570, 25570, false)},
		"non-canonical zero":  {pb("0:0::0", 25570, 25570, false)},
		"leading zeros":       {pb("203.0.113.005", 25570, 25570, false)},
		"cidr":                {pb("203.0.113.0/24", 25570, 25570, false)},
		"port below 1024":     {pb("203.0.113.5", 1023, 1023, false)},
		"port above 65535":    {pb("203.0.113.5", 65536, 65536, false)},
		"container below":     {pb("203.0.113.5", 25566, 80, true)},
		"additional remap":    {pb("203.0.113.5", 25570, 25571, false)},
		"api port":            {pb("203.0.113.5", 8443, 8443, false)},
		"sftp port":           {pb("0.0.0.0", 2022, 2022, false)},
		"duplicate":           {ok, pb("203.0.113.5", 25566, 25566, false)},
		"wildcard overlap":    {ok, pb("0.0.0.0", 25566, 25566, false)},
		"v6 wildcard overlap": {pb("2001:db8::5", 25570, 25570, false), pb("::", 25570, 25570, false)},
		"two primaries":       {ok, pb("203.0.113.6", 25567, 25565, true)},
		"nil":                 {nil},
	}
	for name, b := range cases {
		if _, err := ValidateBindings(b, own, true); Code(err) != "validation_failed" {
			t.Errorf("%s: %v", name, err)
		}
	}
	many := make([]*daemonv1.PortBinding, MaxBindings+1)
	for i := range many {
		many[i] = pb("203.0.113.5", uint32(20000+i), uint32(20000+i), false)
	}
	if _, err := ValidateBindings(many, own, true); Code(err) != "validation_failed" {
		t.Error("more than 100 bindings accepted")
	}
	if _, err := ValidateBindings(many[:MaxBindings], own, true); err != nil {
		t.Error("100 bindings refused", err)
	}
	// IPv6 bindings need IPv6 on the Halvo bridge.
	for _, ip := range []string{"2001:db8::5", "::"} {
		if _, err := ValidateBindings([]*daemonv1.PortBinding{pb(ip, 25570, 25570, false)}, own, false); Code(err) != "validation_failed" {
			t.Errorf("IPv6 %s accepted without bridge IPv6", ip)
		}
	}
	// A typed binding of the runtime launch is checked again.
	if CheckBindings([]PortBinding{{HostIP: netip.MustParseAddr("::1"), HostPort: 25570, ContainerPort: 25570}}) == nil || CheckBindings([]PortBinding{{HostPort: 25570, ContainerPort: 25570}}) == nil {
		t.Error("CheckBindings accepted an invalid launch binding")
	}
}

// D10: egress_ip is empty or the primary's concrete, non-loopback address.
func TestValidateEgress(t *testing.T) {
	b, err := ValidateBindings([]*daemonv1.PortBinding{pb("203.0.113.5", 25566, 25565, true), pb("203.0.113.6", 25570, 25570, false)}, own, true)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := ValidateEgress("", b, true); err != nil || a.IsValid() {
		t.Fatal(a, err)
	}
	if a, err := ValidateEgress("203.0.113.5", b, true); err != nil || a != netip.MustParseAddr("203.0.113.5") {
		t.Fatal(a, err)
	}
	for _, bad := range []string{"203.0.113.6", "203.0.113.7", "127.0.0.1", "0.0.0.0", "::", "example.com", "203.0.113.5 ", "::ffff:203.0.113.5"} {
		if _, err := ValidateEgress(bad, b, true); Code(err) != "validation_failed" {
			t.Errorf("egress %q accepted", bad)
		}
	}
	loop, _ := ValidateBindings([]*daemonv1.PortBinding{pb("127.0.0.2", 25566, 25565, true)}, own, true)
	if _, err := ValidateEgress("127.0.0.2", loop, true); Code(err) != "validation_failed" {
		t.Error("loopback primary as egress accepted")
	}
	v6, _ := ValidateBindings([]*daemonv1.PortBinding{pb("2001:db8::5", 25566, 25565, true)}, own, true)
	if _, err := ValidateEgress("2001:db8::5", v6, true); err != nil {
		t.Error(err)
	}
	if _, err := ValidateEgress("2001:db8::5", v6, false); Code(err) != "validation_failed" {
		t.Error("IPv6 egress accepted without bridge IPv6")
	}
}

// The policy refuses malformed ports and egress on the spec itself (D12),
// and a primary not mapped to container_port (D6).
func TestPolicyPorts(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	s := validSpec()
	s.Ports = []*daemonv1.PortBinding{pb("127.0.0.1", 25566, 25565, true), pb("127.0.0.2", 25570, 25570, false)}
	if err := policy.Validate(s); err != nil {
		t.Fatal(err)
	}
	s.Ports[0].ContainerPort = 25570
	if Code(policy.Validate(s)) != "validation_failed" {
		t.Error("primary not on container_port accepted")
	}
	s.Ports[0].ContainerPort = 25565
	s.EgressIp = "127.0.0.1"
	if Code(policy.Validate(s)) != "validation_failed" {
		t.Error("loopback egress accepted")
	}
	s.EgressIp = ""
	s.Ports = append(s.Ports, pb("::1", 25571, 25571, false))
	if Code(policy.Validate(s)) != "validation_failed" {
		t.Error("::1 accepted")
	}
}
