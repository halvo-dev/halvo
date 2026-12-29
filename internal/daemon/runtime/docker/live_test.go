package docker

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/moby/moby/client"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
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

// Only a container with one log file gets a third option: Docker does not start
// it with the compression that the log driver uses by default.
//
// Task: TASK-0728 AC-01
func TestLogOptionsForEveryNumberOfFiles(t *testing.T) {
	s := dockerSpec()
	for files := 1; files <= 10; files++ {
		r := &Runtime{config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: files}}
		o, err := r.createOptions(s, runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32}, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"max-size": "10m", "max-file": strconv.Itoa(files)}
		if files == 1 {
			want["compress"] = "false"
		}
		if log := o.HostConfig.LogConfig; log.Type != "local" || !maps.Equal(log.Config, want) {
			t.Errorf("%d files: %+v, want %v", files, log, want)
		}
	}
}

// A container from before the option stays the container of its server: halvod
// neither creates a second one nor removes it.
//
// Task: TASK-0728 AC-02
func TestLogOptionsKeepTheContainer(t *testing.T) {
	s := dockerSpec()
	transport := dockerTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		body := fmt.Sprintf(`{"Id":"before","Config":{"Labels":{"halvo.server_id":%q,"halvo.generation":"%d"}},"State":{"Running":false,"ExitCode":0},"HostConfig":{"LogConfig":{"Type":"local","Config":{"max-size":"10m","max-file":"1"}}}}`, s.GetServerId(), s.GetGeneration())
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{client: c, config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 1}}
	defer func() { _ = r.Close() }()
	got, err := r.Create(t.Context(), s, runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32})
	if err != nil || got == nil || got.ID != "before" {
		t.Errorf("%+v, %v", got, err)
	}
}

// The log options of a container give the space it may use.
//
// Task: TASK-0582 AC-01 (S-06)
func TestLogBytesOfAContainer(t *testing.T) {
	for _, tc := range []struct {
		size, files string
		want        uint64
	}{
		{"20m", "5", 100 << 20}, {"512k", "2", 1 << 20}, {"1g", "3", 3 << 30}, {"10MiB", "3", 30 << 20}, {"1048576", "1", 1 << 20},
		{"", "", 0}, {"10m", "", 0}, {"", "3", 0}, {"-1", "3", 0}, {"99999999999g", "3", 0}, {"10m", "-1", 0},
	} {
		if got := logBytes(map[string]string{"max-size": tc.size, "max-file": tc.files}); got != tc.want {
			t.Errorf("%q in %q files: %d, want %d", tc.size, tc.files, got, tc.want)
		}
	}
	serverID := ids.New(ids.Server)
	transport := dockerTransport(func(r *http.Request) (*http.Response, error) {
		body := fmt.Sprintf(`{"Id":"c","Config":{"Labels":{"halvo.server_id":%q,"halvo.generation":"1"}},"State":{"Running":false,"ExitCode":0},"HostConfig":{"LogConfig":{"Type":"local","Config":{"max-size":"20m","max-file":"5"}}}}`, serverID)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{client: c}
	defer func() { _ = r.Close() }()
	if found, err := r.Find(t.Context(), serverID); err != nil || found.LogBytes != 100<<20 {
		t.Errorf("%+v, %v", found, err)
	}
}
