package http

import (
	"encoding/json"
	"testing"

	"github.com/halvo/halvo/internal/panel/infra"
)

// TASK-0240 AC-01: the firewall check carries its manager and blocked
// ports to the node page; every other check keeps the id/status shape.
func TestNodeCheckFirewallFields(t *testing.T) {
	for _, c := range []struct {
		in   infra.Check
		want string
	}{
		{infra.Check{ID: "memory", Status: "ok"}, `{"id":"memory","status":"ok"}`},
		{infra.Check{ID: "firewall", Status: "ok"}, `{"id":"firewall","status":"ok"}`},
		{
			infra.Check{ID: "firewall", Status: "warning", FirewallManager: "ufw", FirewallBlockedPorts: []int{8443, 2022}},
			`{"firewall_blocked_ports":[8443,2022],"firewall_manager":"ufw","id":"firewall","status":"warning"}`,
		},
	} {
		b, err := json.Marshal(nodeCheck(c.in))
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != c.want {
			t.Errorf("%+v: %s", c.in, b)
		}
	}
}
