package nodelink

import (
	"errors"
	"slices"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

func firewallSystem(checks ...*daemonv1.NodeCheck) *daemonv1.SystemInfo {
	return &daemonv1.SystemInfo{
		DiskQuotaMode:        daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_MEASURED,
		UserlandProxy:        daemonv1.UserlandProxy_USERLAND_PROXY_DISABLED,
		TransparentHugePages: daemonv1.ThpMode_THP_MODE_MADVISE,
		Checks:               checks,
	}
}

const (
	fwID   = daemonv1.NodeCheckId_NODE_CHECK_ID_FIREWALL
	fwOK   = daemonv1.CheckStatus_CHECK_STATUS_OK
	fwWarn = daemonv1.CheckStatus_CHECK_STATUS_WARNING
	fwUFW  = daemonv1.FirewallManager_FIREWALL_MANAGER_UFW
	fwFwd  = daemonv1.FirewallManager_FIREWALL_MANAGER_FIREWALLD
)

// TASK-0240 AC-01: the firewall check reaches the panel with its manager
// and blocked ports; anything else on it, or the fields on another check,
// is refused like every other malformed fact (S-07).
func TestFactsFirewallCheck(t *testing.T) {
	f, err := facts(firewallSystem(
		&daemonv1.NodeCheck{Id: daemonv1.NodeCheckId_NODE_CHECK_ID_MEMORY, Status: fwOK},
		&daemonv1.NodeCheck{Id: fwID, Status: fwWarn, FirewallManager: fwFwd, FirewallBlockedPorts: []uint32{8443, 2022}},
	))
	if err != nil {
		t.Fatal(err)
	}
	want := []infra.Check{{ID: "memory", Status: "ok"}, {ID: "firewall", Status: "warning", FirewallManager: "firewalld", FirewallBlockedPorts: []int{8443, 2022}}}
	if !slices.EqualFunc(f.Checks, want, infra.Check.Equal) {
		t.Fatalf("checks %+v", f.Checks)
	}
	if f, err := facts(firewallSystem(&daemonv1.NodeCheck{Id: fwID, Status: fwOK})); err != nil || !slices.EqualFunc(f.Checks, []infra.Check{{ID: "firewall", Status: "ok"}}, infra.Check.Equal) {
		t.Fatalf("ok firewall check: %+v, %v", f.Checks, err)
	}

	for name, c := range map[string]*daemonv1.NodeCheck{
		"failed":                     {Id: fwID, Status: daemonv1.CheckStatus_CHECK_STATUS_FAILED},
		"warning without manager":    {Id: fwID, Status: fwWarn, FirewallBlockedPorts: []uint32{8443}},
		"warning without ports":      {Id: fwID, Status: fwWarn, FirewallManager: fwUFW},
		"ok with ports":              {Id: fwID, Status: fwOK, FirewallManager: fwUFW, FirewallBlockedPorts: []uint32{8443}},
		"ok with manager":            {Id: fwID, Status: fwOK, FirewallManager: fwUFW},
		"unknown manager":            {Id: fwID, Status: fwWarn, FirewallManager: 7, FirewallBlockedPorts: []uint32{8443}},
		"port 0":                     {Id: fwID, Status: fwWarn, FirewallManager: fwUFW, FirewallBlockedPorts: []uint32{0}},
		"port above 65535":           {Id: fwID, Status: fwWarn, FirewallManager: fwUFW, FirewallBlockedPorts: []uint32{65536}},
		"duplicate port":             {Id: fwID, Status: fwWarn, FirewallManager: fwUFW, FirewallBlockedPorts: []uint32{8443, 8443}},
		"three ports":                {Id: fwID, Status: fwWarn, FirewallManager: fwUFW, FirewallBlockedPorts: []uint32{1, 2, 3}},
		"fields on another check":    {Id: daemonv1.NodeCheckId_NODE_CHECK_ID_CGROUP, Status: fwWarn, FirewallManager: fwUFW, FirewallBlockedPorts: []uint32{8443}},
		"manager on another check":   {Id: daemonv1.NodeCheckId_NODE_CHECK_ID_CGROUP, Status: fwOK, FirewallManager: fwUFW},
		"ports on another check":     {Id: daemonv1.NodeCheckId_NODE_CHECK_ID_MEMORY, Status: fwOK, FirewallBlockedPorts: []uint32{22}},
		"unspecified with fw fields": {Status: fwWarn, FirewallManager: fwUFW, FirewallBlockedPorts: []uint32{22}},
	} {
		if _, err := facts(firewallSystem(c)); !errors.Is(err, errInvalidFacts) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := facts(firewallSystem(&daemonv1.NodeCheck{Id: fwID, Status: fwOK}, &daemonv1.NodeCheck{Id: fwID, Status: fwOK})); !errors.Is(err, errInvalidFacts) {
		t.Errorf("duplicate firewall check: %v", err)
	}
}
