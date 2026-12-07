package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

func TestFirewallPorts(t *testing.T) {
	cases := []struct {
		listen, sftp string
		want         []int
	}{
		{":8443", ":2022", []int{8443, 2022}},
		{":443", "", []int{443}},
		{"0.0.0.0:8443", "[::]:2022", []int{8443, 2022}},
		{"127.0.0.1:8443", "[::1]:2022", nil},
		{"localhost:8443", "192.0.2.10:2022", []int{2022}},
		{":2022", ":2022", []int{2022}},
	}
	for _, tc := range cases {
		if got := firewallPorts(config.Config{Listen: tc.listen, SftpListen: tc.sftp}); !slices.Equal(got, tc.want) {
			t.Fatalf("%s %s: got %v, want %v", tc.listen, tc.sftp, got, tc.want)
		}
	}
}

// fakeFirewallHost is a ufw below dir and a firewall-cmd answering from
// state and the set of allowed ports or services.
func fakeFirewallHost(t *testing.T, programs []string, state string, allowed map[string]bool) (firewallHost, *[]string) {
	t.Helper()
	dir := t.TempDir()
	var calls []string
	return firewallHost{
		UFWConf:     filepath.Join(dir, "ufw.conf"),
		UFWDefaults: filepath.Join(dir, "default-ufw"),
		UFWRules:    []string{filepath.Join(dir, "user.rules"), filepath.Join(dir, "user6.rules")},
		LookPath: func(name string) error {
			if slices.Contains(programs, name) {
				return nil
			}
			return errors.New("not found")
		},
		Run: func(_ context.Context, name string, args ...string) (int, string) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			switch {
			case args[0] == "--state" && state == "running":
				return 0, "running\n"
			case args[0] == "--state":
				return 252, "not running\n"
			case allowed[args[0]]:
				return 0, "yes\n"
			case allowed["denied"]:
				return 126, ""
			}
			return 1, "no\n"
		},
	}, &calls
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

const ufwAllow8443 = "### tuple ### allow tcp 8443 0.0.0.0/0 any 0.0.0.0/0 in\n-A ufw-user-input -p tcp --dport 8443 -j ACCEPT\n"

// Audit J-10: with ufw active, a data path and SFTP port without an allow
// rule are a warning with the exact ufw commands.
func TestFirewallCheckUFW(t *testing.T) {
	c := config.Config{Listen: ":8443", SftpListen: ":2022"}
	h, calls := fakeFirewallHost(t, []string{"ufw"}, "", nil)
	if ch := firewallCheck(t.Context(), c, h); ch.Status != doctor.OK || ch.Detail != "no active ufw or firewalld" {
		t.Fatalf("no ufw.conf: %+v", ch)
	}
	writeFile(t, h.UFWConf, "ENABLED=yes\n")
	writeFile(t, h.UFWDefaults, `DEFAULT_INPUT_POLICY="DROP"`+"\n")
	writeFile(t, h.UFWRules[0], ufwAllow8443)
	writeFile(t, h.UFWRules[1], "")
	ch := firewallCheck(t.Context(), c, h)
	if ch.Status != doctor.Warning || !strings.Contains(ch.Detail, "does not allow 2022/tcp") || ch.Fix != "allow halvod's ports: sudo ufw allow 2022/tcp" {
		t.Fatalf("ufw without 2022: %+v", ch)
	}
	writeFile(t, h.UFWRules[1], "### tuple ### allow tcp 2022 ::/0 any ::/0 in\n")
	if ch := firewallCheck(t.Context(), c, h); ch.Status != doctor.OK || !strings.Contains(ch.Detail, "bypass ufw") {
		t.Fatalf("ufw allowing both: %+v", ch)
	}
	writeFile(t, h.UFWRules[1], "")
	writeFile(t, h.UFWDefaults, `DEFAULT_INPUT_POLICY="ACCEPT"`+"\n")
	if ch := firewallCheck(t.Context(), c, h); ch.Status != doctor.OK {
		t.Fatalf("ufw accepting input: %+v", ch)
	}
	writeFile(t, h.UFWDefaults, `DEFAULT_INPUT_POLICY="DROP"`+"\n")
	if err := os.Chmod(h.UFWRules[0], 0o000); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if ch := firewallCheck(t.Context(), c, h); ch.Status != doctor.Warning || !strings.Contains(ch.Detail, "could not be read") || !strings.Contains(ch.Fix, "sudo ufw allow 8443/tcp && sudo ufw allow 2022/tcp") {
			t.Fatalf("unreadable rules: %+v", ch)
		}
	}
	h.LookPath = func(string) error { return errors.New("not found") }
	if ch := firewallCheck(t.Context(), c, h); ch.Detail != "no active ufw or firewalld" {
		t.Fatalf("ufw.conf without the ufw program: %+v", ch)
	}
	if len(*calls) != 0 {
		t.Fatalf("the ufw check ran a program: %v", *calls)
	}
}

func TestFirewallCheckFirewalld(t *testing.T) {
	c := config.Config{Listen: ":443", SftpListen: ":2022"}
	h, calls := fakeFirewallHost(t, []string{"firewall-cmd"}, "not running", nil)
	if ch := firewallCheck(t.Context(), c, h); ch.Detail != "no active ufw or firewalld" {
		t.Fatalf("firewalld stopped: %+v", ch)
	}
	if !slices.Equal(*calls, []string{"firewall-cmd --state"}) {
		t.Fatalf("calls %v", *calls)
	}
	h, calls = fakeFirewallHost(t, []string{"firewall-cmd"}, "running", map[string]bool{"--query-service=https": true})
	ch := firewallCheck(t.Context(), c, h)
	want := "allow halvod's ports: sudo firewall-cmd --permanent --add-port=2022/tcp && sudo firewall-cmd --add-port=2022/tcp"
	if ch.Status != doctor.Warning || ch.Fix != want {
		t.Fatalf("firewalld without 2022: %+v", ch)
	}
	if !slices.Equal(*calls, []string{"firewall-cmd --state", "firewall-cmd --query-port=443/tcp", "firewall-cmd --query-service=https", "firewall-cmd --query-port=2022/tcp"}) {
		t.Fatalf("calls %v", *calls)
	}
	h, _ = fakeFirewallHost(t, []string{"firewall-cmd"}, "running", map[string]bool{"denied": true})
	if ch := firewallCheck(t.Context(), c, h); ch.Status != doctor.Warning || !strings.Contains(ch.Detail, "could not be read") {
		t.Fatalf("firewall-cmd refused: %+v", ch)
	}
}

// halvod doctor prints the firewall check; it reads the host only through
// hostFirewall.
func TestDoctorPrintsFirewallCheck(t *testing.T) {
	saved, savedRuntime := hostFirewall, openDoctorRuntime
	t.Cleanup(func() { hostFirewall, openDoctorRuntime = saved, savedRuntime })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return &fakeDoctorRuntime{}, nil }
	h, _ := fakeFirewallHost(t, []string{"ufw"}, "", nil)
	writeFile(t, h.UFWConf, "ENABLED=yes\n")
	writeFile(t, h.UFWRules[0], "")
	writeFile(t, h.UFWRules[1], "")
	hostFirewall = h
	ch := doctorChecks(t)["firewall"]
	if ch.Status != doctor.Warning || !strings.Contains(ch.Fix, "sudo ufw allow 8443/tcp && sudo ufw allow 2022/tcp") {
		t.Fatalf("%+v", ch)
	}
}

// TASK-0240 AC-01: halvod run reports the firewall check in
// SystemInfo.checks to a v1.10 panel, with the manager and blocked ports;
// a v1.9 contract (no NodeCheckId 9) gets nothing.
func TestLinkFirewallChecks(t *testing.T) {
	c := config.Config{Listen: ":8443", SftpListen: ":2022"}
	h, _ := fakeFirewallHost(t, []string{"firewall-cmd"}, "running", map[string]bool{"--query-port=8443/tcp": true})
	got := linkFirewallChecks(t.Context(), "v1.10", c, h)
	if len(got) != 1 || got[0].ID != "firewall" || got[0].Status != doctor.Warning || got[0].FirewallManager != "firewalld" || !slices.Equal(got[0].FirewallBlockedPorts, []int{2022}) {
		t.Fatalf("v1.10: %+v", got)
	}
	p := doctor.Proto(got)
	if len(p) != 1 || p[0].GetFirewallManager().String() != "FIREWALL_MANAGER_FIREWALLD" || !slices.Equal(p[0].GetFirewallBlockedPorts(), []uint32{2022}) {
		t.Fatalf("proto: %v", p)
	}
	h, calls := fakeFirewallHost(t, []string{"firewall-cmd"}, "running", nil)
	if got := linkFirewallChecks(t.Context(), "v1.9", c, h); got != nil || len(*calls) != 0 {
		t.Fatalf("v1.9: %+v, calls %v", got, *calls)
	}
}
