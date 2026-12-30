package config

import (
	"slices"
	"testing"
)

// --docker-mode and --docker-host: root is the default, and a rootless Docker
// needs a socket and excludes macvlan.
//
// Task: TASK-0585 AC-02
func TestDockerMode(t *testing.T) {
	base := []string{"run", "--dev", "--listen", "127.0.0.1:8443"}
	const socket = "unix:///run/user/995/docker.sock"
	for _, tc := range []struct {
		args       []string
		mode, host string // "" refuses
	}{
		{nil, DockerRoot, ""},
		{[]string{"--docker-host", socket}, DockerRoot, socket},
		{[]string{"--docker-mode", "rootless", "--docker-host", socket}, DockerRootless, socket},
		{args: []string{"--docker-mode", "rootless"}},
		{args: []string{"--docker-mode", ""}},
		{args: []string{"--docker-mode", "podman", "--docker-host", socket}},
		{args: []string{"--docker-mode", "rootless", "--docker-host", socket, "--macvlan-parent", "eth0"}},
		{args: []string{"--docker-mode", "rootless", "--docker-host", socket, "--allow-host-network"}},
		{args: []string{"--docker-mode", "rootless", "--docker-host", socket, "--custom-network", "backend"}},
		{args: []string{"--docker-host", "tcp://127.0.0.1:2375"}},
		{args: []string{"--docker-host", "unix://run/docker.sock"}},
		{args: []string{"--docker-host", "unix:///run/../tmp/docker.sock"}},
		{args: []string{"--docker-host", socket + "?x=1"}},
	} {
		c, err := Parse(append(slices.Clone(base), tc.args...))
		if (err == nil) != (tc.mode != "") || c.DockerMode != tc.mode || c.DockerHost != tc.host {
			t.Errorf("%v: %q, %q, %v", tc.args, c.DockerMode, c.DockerHost, err)
		}
	}
}
