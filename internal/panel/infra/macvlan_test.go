package infra_test

import (
	"testing"

	"github.com/halvo/halvo/internal/panel/infra"
)

// SPEC-0013 D1, D25(19), D32(2) (TASK-0123): pools are canonical IPv4; the
// gateway lies in the subnet and outside ip_range; addresses are picked
// lowest first, never the subnet's network or broadcast address, the
// gateway or a taken address; a wanted address must be free and in range.
func TestMacvlanPoolValidation(t *testing.T) {
	ok := infra.MacvlanPool{Subnet: "192.168.50.0/24", Gateway: "192.168.50.1", IPRange: "192.168.50.128/25"}
	if f := infra.InvalidMacvlanField(ok); f != "" {
		t.Fatalf("valid pool refused at %s", f)
	}
	for want, p := range map[string]infra.MacvlanPool{
		"subnet":   {Subnet: "192.168.50.1/24", Gateway: "192.168.50.1", IPRange: "192.168.50.128/25"},
		"subnet ":  {Subnet: "192.168.50.0/31", Gateway: "192.168.50.1", IPRange: "192.168.50.0/32"},
		"subnet  ": {Subnet: "fd00::/64", Gateway: "fd00::1", IPRange: "fd00::/80"},
		"ip_range": {Subnet: "192.168.50.0/24", Gateway: "192.168.50.1", IPRange: "192.168.51.0/25"},
		"gateway":  {Subnet: "192.168.50.0/24", Gateway: "192.168.50.200", IPRange: "192.168.50.128/25"},
		"gateway ": {Subnet: "192.168.50.0/24", Gateway: "192.168.50.0", IPRange: "192.168.50.128/25"},
		// Review F1: loopback, link-local, multicast, reserved/broadcast,
		// "this network" and the unspecified address.
		"subnet   ":       {Subnet: "127.0.0.0/8", Gateway: "127.0.0.1", IPRange: "127.0.1.0/24"},
		"subnet    ":      {Subnet: "169.254.0.0/16", Gateway: "169.254.0.1", IPRange: "169.254.169.0/24"},
		"subnet     ":     {Subnet: "224.0.0.0/8", Gateway: "224.0.0.1", IPRange: "224.0.1.0/24"},
		"subnet      ":    {Subnet: "255.255.255.0/24", Gateway: "255.255.255.1", IPRange: "255.255.255.128/25"},
		"subnet       ":   {Subnet: "240.0.0.0/8", Gateway: "240.0.0.1", IPRange: "240.0.1.0/24"},
		"subnet        ":  {Subnet: "0.0.0.0/8", Gateway: "0.0.0.1", IPRange: "0.0.1.0/24"},
		"subnet         ": {Subnet: "160.0.0.0/4", Gateway: "160.0.0.1", IPRange: "161.0.0.0/8"}, // overlaps 169.254/16
	} {
		if f := infra.InvalidMacvlanField(p); f == "" || len(want) < len(f) || want[:len(f)] != f {
			t.Errorf("%v: field %q, want %q", p, f, want)
		}
	}
}

func TestPickMacvlanAddress(t *testing.T) {
	p := infra.MacvlanPool{Subnet: "10.0.0.0/24", Gateway: "10.0.0.1", IPRange: "10.0.0.0/30"}
	if a, ok := infra.PickMacvlanAddress(p, nil, nil); !ok || a != "10.0.0.2" {
		t.Fatalf("first %q %v (network and gateway skipped)", a, ok)
	}
	if a, ok := infra.PickMacvlanAddress(p, []string{"10.0.0.2"}, nil); !ok || a != "10.0.0.3" {
		t.Fatalf("second %q %v", a, ok)
	}
	if _, ok := infra.PickMacvlanAddress(p, []string{"10.0.0.2", "10.0.0.3"}, nil); ok {
		t.Fatal("a full pool gave an address")
	}
	want := "10.0.0.3"
	if a, ok := infra.PickMacvlanAddress(p, nil, &want); !ok || a != want {
		t.Fatalf("wanted %q %v", a, ok)
	}
	for _, w := range []string{"10.0.0.1", "10.0.0.9", "10.0.0.0", "x"} {
		if _, ok := infra.PickMacvlanAddress(p, nil, &w); ok {
			t.Errorf("unusable wanted address %s accepted", w)
		}
	}
	if _, ok := infra.PickMacvlanAddress(p, []string{"10.0.0.3"}, &want); ok {
		t.Fatal("a taken wanted address accepted")
	}
	bcast := infra.MacvlanPool{Subnet: "10.0.0.0/30", Gateway: "10.0.0.1", IPRange: "10.0.0.2/31"}
	if a, ok := infra.PickMacvlanAddress(bcast, []string{"10.0.0.2"}, nil); ok {
		t.Fatalf("the broadcast address %s was picked", a)
	}
	if !p.Contains("10.0.0.3") || p.Contains("10.0.0.4") {
		t.Fatal("Contains")
	}
}
