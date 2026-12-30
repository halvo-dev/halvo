package config

import (
	"fmt"
	"slices"
	"testing"
)

// SPEC-0017 D3, D4: both modes are off without their local flags. The networks
// are a list without duplicates, and a name of Docker or Halvo is refused.
// Task: TASK-0559 Negative 1, Negative 2
// Threat: T-P04
func TestNetworkModeFlags(t *testing.T) {
	c, err := ParseEnv(devRun, Env{})
	if err != nil || c.AllowHostNetwork || len(c.CustomNetworks) != 0 {
		t.Fatalf("default: %v %v %v", c.AllowHostNetwork, c.CustomNetworks, err)
	}
	c, err = ParseEnv(append(slices.Clone(devRun), "--allow-host-network", "--custom-network", "games", "--custom-network", "backend", "--custom-network", "games"), Env{})
	if err != nil || !c.AllowHostNetwork || !slices.Equal(c.CustomNetworks, []string{"backend", "games"}) {
		t.Fatalf("flags: %v %v %v", c.AllowHostNetwork, c.CustomNetworks, err)
	}
	c, err = ParseEnv(devRun, envOf(map[string]string{"HALVOD_ALLOW_HOST_NETWORK": "true", "HALVOD_CUSTOM_NETWORK": "games,backend"}))
	if err != nil || !c.AllowHostNetwork || !slices.Equal(c.CustomNetworks, []string{"backend", "games"}) {
		t.Fatalf("environment: %v %v %v", c.AllowHostNetwork, c.CustomNetworks, err)
	}
	for _, name := range []string{"host", "none", "default", "halvo", "halvo-macvlan", "container:x", "a b", "-x", "../x"} {
		if _, err = ParseEnv(append(slices.Clone(devRun), "--custom-network="+name), Env{}); err == nil {
			t.Errorf("accepted --custom-network %q", name)
		}
	}
	args := slices.Clone(devRun)
	for i := range 33 {
		args = append(args, "--custom-network", fmt.Sprintf("net%d", i))
	}
	if _, err = ParseEnv(args, Env{}); err == nil {
		t.Error("accepted 33 networks")
	}
	if _, err = ParseEnv(args[:len(args)-2], Env{}); err != nil {
		t.Errorf("32 networks: %v", err)
	}
}
