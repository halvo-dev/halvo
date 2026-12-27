package docker

import (
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
)

// A new container gets the values of the moment.
//
// Task: TASK-0582 AC-01
func TestContainerValuesAreReadPerContainer(t *testing.T) {
	s := dockerSpec()
	values := ContainerValues{LogMaxSize: "20m", LogMaxFile: 5, Timezone: "Europe/Berlin"}
	r := &Runtime{config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 3, Values: func() ContainerValues { return values }}}
	check := func(size, files, zone string) {
		t.Helper()
		o, err := r.createOptions(s, runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32}, nil)
		if err != nil {
			t.Fatal(err)
		}
		log := o.HostConfig.LogConfig.Config
		if log["max-size"] != size || log["max-file"] != files || !slices.Contains(o.Config.Env, "TZ="+zone) {
			t.Errorf("log %v, environment %v", log, o.Config.Env)
		}
	}
	check("20m", "5", "Europe/Berlin")
	values = ContainerValues{LogMaxSize: "30m", LogMaxFile: 1}
	check("30m", "1", "UTC")
}
