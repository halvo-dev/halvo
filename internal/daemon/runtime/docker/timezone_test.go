package docker

import (
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
)

// A server's own time zone replaces the zone of the node; a server without one
// keeps the node's, and a node without one is UTC. TZ is in the environment
// once. The zone reaches nothing else: no file of the host is mounted for it.
//
// Task: TASK-0558 AC-03
func TestServerTimezone(t *testing.T) {
	s := dockerSpec()
	for _, c := range []struct{ server, node, want string }{
		{"Asia/Tokyo", "Europe/Berlin", "Asia/Tokyo"},
		{"Asia/Tokyo", "", "Asia/Tokyo"},
		{"UTC", "Europe/Berlin", "UTC"},
		{"", "Europe/Berlin", "Europe/Berlin"},
		{"", "", "UTC"},
	} {
		r := &Runtime{config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 3, Timezone: c.node}}
		options, err := r.createOptions(s, runtime.Launch{Argv: []string{"/halvo-test-server"}, HeapMiB: 32, Timezone: c.server}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var zones []string
		for _, v := range options.Config.Env {
			if strings.HasPrefix(v, "TZ=") {
				zones = append(zones, v)
			}
		}
		if !slices.Equal(zones, []string{"TZ=" + c.want}) || len(options.HostConfig.Mounts) != 0 {
			t.Errorf("server %q on a node with %q: %q, mounts %+v", c.server, c.node, zones, options.HostConfig.Mounts)
		}
	}
}
