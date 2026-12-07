package doctor

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// Audit J-10: an active ufw or firewalld that does not allow the data path
// and SFTP is a warning with the exact allow commands; the doctor never
// changes the firewall.
func TestFirewallCheck(t *testing.T) {
	cases := []struct {
		name               string
		facts              FirewallFacts
		status             string
		detail, fix, nofix string
	}{
		{"no firewall manager", FirewallFacts{Ports: []int{8443, 2022}}, OK, "no active ufw or firewalld", "", ""},
		{"ufw blocks both", FirewallFacts{Manager: "ufw", Ports: []int{8443, 2022}, Allowed: map[int]bool{}}, Warning,
			"ufw is active and does not allow 8443/tcp, 2022/tcp", "sudo ufw allow 8443/tcp && sudo ufw allow 2022/tcp", ""},
		{"ufw blocks only SFTP", FirewallFacts{Manager: "ufw", Ports: []int{8443, 2022}, Allowed: map[int]bool{8443: true}}, Warning,
			"does not allow 2022/tcp", "sudo ufw allow 2022/tcp", "8443"},
		{"ufw allows both", FirewallFacts{Manager: "ufw", Ports: []int{8443, 2022}, Allowed: map[int]bool{8443: true, 2022: true}}, OK,
			"ufw is active and allows 8443/tcp, 2022/tcp; game ports published by Docker bypass ufw", "", ""},
		{"ufw rules unreadable", FirewallFacts{Manager: "ufw", Ports: []int{8443}, Unknown: true}, Warning,
			"its rules could not be read (run halvod doctor as root)", "sudo ufw allow 8443/tcp", ""},
		{"firewalld blocks", FirewallFacts{Manager: "firewalld", Ports: []int{443, 2022}, Allowed: map[int]bool{}}, Warning,
			"firewalld is active and does not allow 443/tcp, 2022/tcp",
			"sudo firewall-cmd --permanent --add-port=443/tcp --add-port=2022/tcp && sudo firewall-cmd --add-port=443/tcp --add-port=2022/tcp", ""},
		{"loopback only", FirewallFacts{Manager: "ufw"}, OK, "halvod listens on loopback only", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Firewall(tc.facts)
			if c.ID != "firewall" || c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) {
				t.Fatalf("%+v", c)
			}
			if tc.fix == "" && c.Fix != "" || !strings.Contains(c.Fix, tc.fix) {
				t.Fatalf("fix %q, want %q", c.Fix, tc.fix)
			}
			if tc.nofix != "" && strings.Contains(c.Fix, tc.nofix) {
				t.Fatalf("fix %q names an allowed port", c.Fix)
			}
		})
	}
}

func TestUFWAllowed(t *testing.T) {
	rules := strings.Join([]string{
		"*filter",
		"### tuple ### allow any 22 0.0.0.0/0 any 0.0.0.0/0 in",
		"-A ufw-user-input -p tcp --dport 22 -j ACCEPT",
		"### tuple ### allow tcp 8000:9000 0.0.0.0/0 any 0.0.0.0/0 in",
		"### tuple ### deny tcp 2022 0.0.0.0/0 any 0.0.0.0/0 in",
		"### tuple ### allow tcp 2022 0.0.0.0/0 any 0.0.0.0/0 out",
		"### tuple ### allow udp 443 0.0.0.0/0 any 0.0.0.0/0 in",
		"### tuple ### route:allow tcp 444 0.0.0.0/0 any 0.0.0.0/0 in",
		"### tuple ### limit tcp 80,445 0.0.0.0/0 any 0.0.0.0/0 Web%20Server - in_eth0",
		"COMMIT",
	}, "\n")
	got := UFWAllowed([]string{rules}, []int{22, 8443, 2022, 443, 444, 80, 445, 9001})
	want := map[int]bool{22: true, 8443: true, 80: true, 445: true}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for p := range want {
		if !got[p] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if all := UFWAllowed([]string{"### tuple ### allow tcp any 0.0.0.0/0 any 0.0.0.0/0 in"}, []int{2022}); !all[2022] {
		t.Fatal("an allow rule for every port allows 2022")
	}
}

func TestUFWEnabledAndPolicy(t *testing.T) {
	for conf, want := range map[string]bool{"ENABLED=yes\nLOGLEVEL=low\n": true, "ENABLED=no\n": false, "# ENABLED=yes\n": false, `ENABLED="yes"`: true, "": false} {
		if UFWEnabled(conf) != want {
			t.Fatalf("UFWEnabled(%q) != %v", conf, want)
		}
	}
	for defaults, want := range map[string]bool{`DEFAULT_INPUT_POLICY="ACCEPT"`: true, `DEFAULT_INPUT_POLICY="DROP"`: false, "": false} {
		if UFWAcceptsInput(defaults) != want {
			t.Fatalf("UFWAcceptsInput(%q) != %v", defaults, want)
		}
	}
}

// TASK-0240 AC-01: SystemInfo.checks carries the firewall check with the
// active manager and the blocked ports, so the node page shows the same
// allow commands as the doctor; the doctor's JSON output stays unchanged.
func TestFirewallProto(t *testing.T) {
	cases := []struct {
		name    string
		facts   FirewallFacts
		status  daemonv1.CheckStatus
		manager daemonv1.FirewallManager
		ports   []uint32
	}{
		{"no manager", FirewallFacts{Ports: []int{8443, 2022}}, daemonv1.CheckStatus_CHECK_STATUS_OK, 0, nil},
		{"ufw allows", FirewallFacts{Manager: "ufw", Ports: []int{8443}, Allowed: map[int]bool{8443: true}}, daemonv1.CheckStatus_CHECK_STATUS_OK, 0, nil},
		{"ufw blocks SFTP", FirewallFacts{Manager: "ufw", Ports: []int{8443, 2022}, Allowed: map[int]bool{8443: true}},
			daemonv1.CheckStatus_CHECK_STATUS_WARNING, daemonv1.FirewallManager_FIREWALL_MANAGER_UFW, []uint32{2022}},
		{"firewalld blocks both", FirewallFacts{Manager: "firewalld", Ports: []int{443, 2022}, Allowed: map[int]bool{}},
			daemonv1.CheckStatus_CHECK_STATUS_WARNING, daemonv1.FirewallManager_FIREWALL_MANAGER_FIREWALLD, []uint32{443, 2022}},
		{"rules unreadable", FirewallFacts{Manager: "ufw", Ports: []int{8443, 2022}, Unknown: true},
			daemonv1.CheckStatus_CHECK_STATUS_WARNING, daemonv1.FirewallManager_FIREWALL_MANAGER_UFW, []uint32{8443, 2022}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := Proto([]Check{Firewall(tc.facts)})
			if len(p) != 1 || p[0].GetId() != daemonv1.NodeCheckId_NODE_CHECK_ID_FIREWALL || p[0].GetStatus() != tc.status ||
				p[0].GetFirewallManager() != tc.manager || !slices.Equal(p[0].GetFirewallBlockedPorts(), tc.ports) {
				t.Fatalf("%v", p)
			}
		})
	}
	var b bytes.Buffer
	if err := Print(&b, []Check{Firewall(cases[2].facts)}, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), `"firewall_`) || strings.Contains(b.String(), `"FirewallManager"`) {
		t.Fatalf("doctor JSON changed: %s", b.String())
	}
}
