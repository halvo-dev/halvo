package config

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

func pullTarget(t *testing.T, host string, ports ...uint32) safehttp.PrivateTarget {
	t.Helper()
	target, err := safehttp.ParsePrivateTarget(host, ports)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

// The three settings of a pull are flags with a safe default (SPEC-0014 D78).
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-01
// Task: TASK-0579 AC-02
func TestPullTargetFlags(t *testing.T) {
	c, err := ParseEnv(devRun, envOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.PullPrivateAllowlist) != 0 || c.PullPlainHTTP != safehttp.PlainHTTPOff || c.PullMaxRedirects != 5 {
		t.Fatalf("defaults: %v, %v, %d", c.PullPrivateAllowlist, c.PullPlainHTTP, c.PullMaxRedirects)
	}
	want := []safehttp.PrivateTarget{pullTarget(t, "10.0.0.5", 80, 443), pullTarget(t, "mirror.lan", 443), pullTarget(t, "fd12::/48", 8443)}
	file := writeFile(t, filepath.Join(confDir(t), "halvod.env"), "HALVOD_PULL_PRIVATE_ALLOWLIST=\"10.0.0.5 443,mirror.lan 443,10.0.0.5 80, fd12::/48  8443\"\nHALVOD_PULL_PLAIN_HTTP=private\nHALVOD_PULL_MAX_REDIRECTS=0\n", 0o640)
	for name, input := range map[string][]string{
		"flags": append(slices.Clone(devRun), "--pull-private-allowlist", "10.0.0.5 443", "--pull-private-allowlist", "Mirror.LAN 443", "--pull-private-allowlist", "10.0.0.5 80",
			"--pull-private-allowlist", "fd12::/48 8443", "--pull-plain-http", "private", "--pull-max-redirects", "0"),
		"env file": args(file),
	} {
		c, err := ParseEnv(input, envOf(nil))
		if err != nil {
			t.Fatal(name, err)
		}
		if !reflect.DeepEqual(c.PullPrivateAllowlist, want) || c.PullPlainHTTP != safehttp.PlainHTTPPrivate || c.PullMaxRedirects != 0 {
			t.Errorf("%s: %+v, %v, %d", name, c.PullPrivateAllowlist, c.PullPlainHTTP, c.PullMaxRedirects)
		}
		for _, flag := range []string{"pull-private-allowlist", "pull-plain-http", "pull-max-redirects"} {
			if s, ok := c.Setting(flag); !ok || s.Source == SourceDefault {
				t.Errorf("%s: %s has the source %v", name, flag, s.Source)
			}
		}
	}
}

// none is a list without entries that the node sets itself, so the list of the
// panel stays out. An empty value in the environment counts as not set.
//
// Task: TASK-0579 AC-02
func TestPullTargetsNone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
		env   map[string]string
		want  Source
	}{
		{"flag", []string{"--pull-private-allowlist", "none"}, nil, SourceFlag},
		{"flag over the environment", []string{"--pull-private-allowlist=none"}, map[string]string{"HALVOD_PULL_PRIVATE_ALLOWLIST": "10.0.0.5 443"}, SourceFlag},
		{"environment", nil, map[string]string{"HALVOD_PULL_PRIVATE_ALLOWLIST": "none"}, SourceEnv},
		{"environment with spaces", nil, map[string]string{"HALVOD_PULL_PRIVATE_ALLOWLIST": " none "}, SourceEnv},
		{"empty environment", nil, map[string]string{"HALVOD_PULL_PRIVATE_ALLOWLIST": ""}, SourceDefault},
		{"not set", nil, nil, SourceDefault},
	} {
		c, err := ParseEnv(append(slices.Clone(devRun), tc.flags...), envOf(tc.env))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if s, ok := c.Setting("pull-private-allowlist"); !ok || s.Source != tc.want || len(c.PullPrivateAllowlist) != 0 {
			t.Errorf("%s: source %v, list %v; want %v and an empty one", tc.name, s.Source, c.PullPrivateAllowlist, tc.want)
		}
	}
	// A host with this name needs its port like any other.
	c, err := ParseEnv(append(slices.Clone(devRun), "--pull-private-allowlist", "none 443"), envOf(nil))
	if want := []safehttp.PrivateTarget{pullTarget(t, "none", 443)}; err != nil || !reflect.DeepEqual(c.PullPrivateAllowlist, want) {
		t.Errorf("the host none: %v, %v", c.PullPrivateAllowlist, err)
	}
}

// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-02
func TestPullTargetFlagsRefuse(t *testing.T) {
	list := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("10.0.0.%d 443", i+1))
		}
		return strings.Join(out, ",")
	}
	ports := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("10.0.0.1 %d", i+1))
		}
		return strings.Join(out, ",")
	}
	for _, good := range []string{list(32), ports(16)} {
		if _, err := ParseEnv(append(slices.Clone(devRun), "--pull-private-allowlist", good), envOf(nil)); err != nil {
			t.Error(err)
		}
	}
	for _, bad := range [][2]string{
		{"pull-plain-http", "yes"}, {"pull-plain-http", ""}, {"pull-plain-http", "ALL"},
		{"pull-max-redirects", "-1"}, {"pull-max-redirects", "11"},
		{"pull-private-allowlist", "10.0.0.5"}, {"pull-private-allowlist", "10.0.0.5:443"}, {"pull-private-allowlist", "10.0.0.5 443 80"},
		{"pull-private-allowlist", "10.0.0.5 0"}, {"pull-private-allowlist", "10.0.0.5 65536"}, {"pull-private-allowlist", "10.0.0.5 https"},
		{"pull-private-allowlist", "10.0.0.5 443,"}, {"pull-private-allowlist", "0.0.0.0/0 443"}, {"pull-private-allowlist", "127.0.0.1 443"},
		{"pull-private-allowlist", "169.254.169.254 80"}, {"pull-private-allowlist", "8.8.8.8 443"}, {"pull-private-allowlist", "*.lan 443"},
		{"pull-private-allowlist", "none,10.0.0.5 443"}, {"pull-private-allowlist", "10.0.0.5 443,none"}, {"pull-private-allowlist", "none,none"}, {"pull-private-allowlist", "NONE"},
		{"pull-private-allowlist", list(33)}, {"pull-private-allowlist", ports(17)},
	} {
		if _, err := ParseEnv(append(slices.Clone(devRun), "--"+bad[0]+"="+bad[1]), envOf(nil)); err == nil || !strings.Contains(err.Error(), bad[0]) {
			t.Errorf("--%s=%q: %v", bad[0], bad[1], err)
		}
	}
}
