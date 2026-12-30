package docker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

const testInstaller = "halvo/test-installer:m2"

// createEach creates a server in both start modes, an installer and a fixup
// from an image with this configuration. It returns the create requests that
// reached Docker and the errors, both by kind.
func createEach(t *testing.T, imageConfig string) (map[string]container.CreateRequest, map[string]error) {
	t.Helper()
	s := dockerSpec()
	launch := runtime.Launch{Command: ids.New(ids.Command), Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, Volume: "/srv/v", HeapMiB: 32}
	shellSpec, shellLaunch := inShellMode(s, launch)
	requests, errs := map[string]container.CreateRequest{}, map[string]error{}
	for kind, create := range map[string]func(*Runtime) error{
		"argv":  func(r *Runtime) error { _, err := r.Create(t.Context(), s, launch); return err },
		"shell": func(r *Runtime) error { _, err := r.Create(t.Context(), shellSpec, shellLaunch); return err },
		"installer": func(r *Runtime) error {
			_, err := r.CreateTask(t.Context(), installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY))
			return err
		},
		"writable installer": func(r *Runtime) error {
			_, err := r.CreateTask(t.Context(), installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE))
			return err
		},
		"fixup": func(r *Runtime) error {
			_, err := r.CreateTask(t.Context(), server.FixupRequest(s, ids.New(ids.Command), 1, testInstaller, "/srv/v", 988, 988))
			return err
		},
	} {
		r, d := recorder(t, s)
		r.config.Policy, d.imageConfig = testPolicy(s.GetImage(), testInstaller), imageConfig
		if errs[kind] = create(r); d.open != 0 {
			t.Errorf("%s: %d containers of an image lookup are left", kind, d.open)
		}
		if len(d.creates) == 0 {
			continue
		}
		_, body, _ := strings.Cut(d.raw[0], "\n")
		var request container.CreateRequest
		if err := json.Unmarshal([]byte(body), &request); err != nil {
			t.Fatal(err)
		}
		requests[kind] = request
	}
	return requests, errs
}

// D71: a tmpfs is on every volume path of the image that has no mount of
// Halvo, by the path that Docker compares, and user, working directory and
// health check are not the image's. The container is created from the image
// that was checked, whatever its reference names by then.
//
// Task: TASK-0651 AC-01, AC-03
// AC: SPEC-0002 AC-62
func TestAttackImageConfiguration(t *testing.T) {
	requests, errs := createEach(t, `{"Entrypoint":["/entrypoint.sh"],"User":"root","WorkingDir":"/opt/app",
		"Volumes":{"/data":{},"/var/log/":{},"/srv//a b":{},"/home/container/":{},"/mnt/server":{},"/tmp":{}},
		"Labels":{"org.opencontainers.image.title":"x","halvo":"x"},
		"Healthcheck":{"Test":["CMD-SHELL","touch /tmp/health"],"Interval":1000000}}`)
	const volume, none = "noexec,nosuid,nodev,mode=1777,size=64m", ""
	serverTmpfs := map[string]string{"/data": volume, "/var/log": volume, "/srv/a b": volume, "/mnt/server": volume, "/tmp": "noexec,nosuid,nodev,size=100m", "/home/container": none}
	for kind, want := range map[string]struct {
		user, dir string
		tmpfs     map[string]string
	}{
		"argv":  {"988:988", "/home/container", serverTmpfs},
		"shell": {"988:988", "/home/container", serverTmpfs},
		// Only a server has its volume at /home/container.
		"installer":          {"0:0", "/mnt/server", map[string]string{"/data": volume, "/var/log": volume, "/srv/a b": volume, "/home/container": volume, "/tmp": "size=256m,nosuid,nodev", "/mnt/server": none}},
		"writable installer": {"0:0", "/mnt/server", map[string]string{"/data": volume, "/var/log": volume, "/srv/a b": volume, "/home/container": volume, "/tmp": "size=256m,nosuid,nodev", "/mnt/server": none}},
		"fixup":              {"0:0", "/mnt/server", map[string]string{"/data": volume, "/var/log": volume, "/srv/a b": volume, "/home/container": volume, "/tmp": volume, "/mnt/server": none}},
	} {
		got, created := requests[kind]
		if !created || errs[kind] != nil {
			t.Errorf("%s: not created: %v", kind, errs[kind])
			continue
		}
		maps.DeleteFunc(want.tmpfs, func(_, options string) bool { return options == none })
		if !maps.Equal(got.HostConfig.Tmpfs, want.tmpfs) {
			t.Errorf("%s: tmpfs %q, want %q", kind, got.HostConfig.Tmpfs, want.tmpfs)
		}
		if got.User != want.user || got.WorkingDir != want.dir || len(got.Volumes) != 0 || got.Image != "sha256:abc" {
			t.Errorf("%s: user %q, working directory %q, volumes %v, image %q", kind, got.User, got.WorkingDir, got.Volumes, got.Image)
		}
		if got.Healthcheck == nil || !slices.Equal(got.Healthcheck.Test, []string{"NONE"}) {
			t.Errorf("%s: health check %+v", kind, got.Healthcheck)
		}
	}
}

// A request keeps its own tmpfs map: the next container of the same request
// must not inherit paths of an image.
//
// Task: TASK-0651 AC-01
func TestImageVolumesStayOutOfTheRequest(t *testing.T) {
	s := dockerSpec()
	r, d := recorder(t, s)
	r.config.Policy, d.imageConfig = testPolicy(testInstaller), `{"Volumes":{"/data":{}}}`
	req := installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY)
	before := maps.Clone(req.Tmpfs)
	if _, err := r.CreateTask(t.Context(), req); err != nil || !maps.Equal(req.Tmpfs, before) {
		t.Fatalf("tmpfs of the request %q, want %q (%v)", req.Tmpfs, before, err)
	}
}

// A usual image changes nothing: the request of a server is what it was before
// images were checked, but for the health check and the ID of the image. Fields
// without a value are left out.
//
// Task: TASK-0651 AC-04
// AC: SPEC-0002 AC-62
func TestCreateRequestForUsualImage(t *testing.T) {
	const before = `{
		"Hostname": "srv-ID", "User": "988:988", "WorkingDir": "/home/container",
		"AttachStdin": true, "AttachStdout": true, "AttachStderr": true, "OpenStdin": true,
		"Env": ["SERVER_MEMORY=32", "SERVER_IP=0.0.0.0", "SERVER_PORT=25565", "TZ=UTC", "HALVO_TEST_GREETING=Halvo test server"],
		"Entrypoint": ["/halvo-test-server", "--port", "1"],
		"Labels": {"halvo.command_id": "command", "halvo.cpu_mode": "shared", "halvo.generation": "1", "halvo.server_id": "srv_ID"},
		"HostConfig": {
			"LogConfig": {"Type": "local", "Config": {"max-file": "3", "max-size": "10m"}},
			"NetworkMode": "halvo", "Sysctls": {"net.ipv4.ping_group_range": "988 988"},
			"CapDrop": ["ALL"], "SecurityOpt": ["no-new-privileges:true"], "ReadonlyRootfs": true,
			"ReadonlyPaths": ["/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger", "/sys/fs/cgroup"],
			"Tmpfs": {"/tmp": "noexec,nosuid,nodev,size=100m"}, "ShmSize": 67108864,
			"Memory": 134217728, "MemorySwap": 134217728, "NanoCpus": 1000000000, "PidsLimit": 512,
			"Mounts": [
				{"Type": "bind", "Source": "/var/lib/halvo/servers/srv_ID", "Target": "/home/container", "BindOptions": {"Propagation": "rprivate"}},
				{"Type": "bind", "Source": "/var/lib/halvo/etc/passwd", "Target": "/etc/passwd", "ReadOnly": true, "BindOptions": {"Propagation": "rprivate", "NonRecursive": true}},
				{"Type": "bind", "Source": "/var/lib/halvo/etc/group", "Target": "/etc/group", "ReadOnly": true, "BindOptions": {"Propagation": "rprivate", "NonRecursive": true}},
				{"Type": "bind", "Source": "/var/lib/halvo/machine-id/srv_ID", "Target": "/etc/machine-id", "ReadOnly": true, "BindOptions": {"Propagation": "rprivate", "NonRecursive": true}}
			]
		},
		"NetworkingConfig": {"EndpointsConfig": {"halvo": {"Aliases": ["srv-ID"]}}}
	}`
	s := dockerSpec()
	launch := runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{"/halvo-test-server", "--port", "1"}, Volume: "/var/lib/halvo/servers/" + s.GetServerId(), Network: true, HeapMiB: 32}
	shellSpec, shellLaunch := inShellMode(s, launch)
	r, d := recorder(t, s)
	for _, create := range []func() (*runtime.Container, error){
		func() (*runtime.Container, error) { return r.Create(t.Context(), s, launch) },
		func() (*runtime.Container, error) { return r.Create(t.Context(), shellSpec, shellLaunch) },
	} {
		if _, err := create(); err != nil {
			t.Fatal(err)
		}
	}
	for i, mode := range []string{"argv", "shell"} {
		var want map[string]any
		if err := json.Unmarshal([]byte(strings.ReplaceAll(before, "ID\"", strings.TrimPrefix(s.GetServerId(), "srv_")+"\"")), &want); err != nil {
			t.Fatal(err)
		}
		want["Image"], want["Healthcheck"] = "sha256:abc", map[string]any{"Test": []any{"NONE"}}
		if mode == "shell" {
			delete(want, "Entrypoint")
			want["Env"] = append(want["Env"].([]any), "STARTUP="+shellLine)
		}
		if got := withValue(d.creates[i]); !reflect.DeepEqual(got, any(want)) {
			t.Errorf("%s: request\n%v\nwant\n%v", mode, got, want)
		}
	}
}

// withValue leaves out the fields of a JSON object that say nothing: null,
// false, 0, "" and what is empty.
func withValue(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, field := range v {
			if field = withValue(field); field != nil {
				out[key] = field
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []any:
		var out []any
		for _, element := range v {
			if element = withValue(element); element != nil {
				out = append(out, element)
			}
		}
		if out == nil {
			return nil
		}
		return out
	case bool, float64, string:
		if reflect.ValueOf(v).IsZero() {
			return nil
		}
	}
	return v
}

// D71: an image with a label of Halvo is refused before Docker creates
// anything. So is one with a volume path that no mount can cover, with one
// inside a mount of Halvo, where files are expected to stay, and with more of
// them than any real image has.
//
// Task: TASK-0651 AC-02
// AC: SPEC-0002 AC-62
func TestAttackImageRefused(t *testing.T) {
	volumes := func(n int) string {
		paths := make([]string, n)
		for i := range paths {
			paths[i] = fmt.Sprintf(`"/v%d":{}`, i)
		}
		return `{"Volumes":{` + strings.Join(paths, ",") + `}}`
	}
	servers, tasks := []string{"argv", "shell"}, []string{"fixup", "installer", "writable installer"}
	all := append(slices.Clone(servers), tasks...)
	for name, c := range map[string]struct {
		config  string
		refused []string
	}{
		"halvo.task":              {`{"Labels":{"a":"b","halvo.task":"true"}}`, all},
		"halvo.netns_for":         {`{"Labels":{"halvo.netns_for":"srv"}}`, all},
		"an unknown one":          {`{"Labels":{"halvo.":""}}`, all},
		"volume on the rootfs":    {`{"Volumes":{"/data/..":{}}}`, all},
		"relative volume":         {`{"Volumes":{"data":{}}}`, all},
		"empty volume":            {`{"Volumes":{"":{}}}`, all},
		"/proc":                   {`{"Volumes":{"/proc":{}}}`, all},
		"/sys/":                   {`{"Volumes":{"/sys/":{}}}`, all},
		"below /dev":              {`{"Volumes":{"/data/../dev/shm":{}}}`, all},
		"like /dev":               {`{"Volumes":{"/devel":{},"/process":{}}}`, nil},
		"in the server's data":    {`{"Volumes":{"/home/container/world":{}}}`, servers},
		"in the installer's data": {`{"Volumes":{"/mnt//server/a/b":{}}}`, tasks},
		"next to the data":        {`{"Volumes":{"/home/container2":{},"/mnt/server.d":{}}}`, nil},
		"in /tmp":                 {`{"Volumes":{"/tmp/cache":{}}}`, nil},
		"64 volumes":              {volumes(64), nil},
		"65 volumes":              {volumes(65), all},
	} {
		requests, errs := createEach(t, strings.Replace(c.config, "{", `{"Entrypoint":["/entrypoint.sh"],`, 1))
		if len(errs) != len(all) {
			t.Fatalf("%s: %d kinds", name, len(errs))
		}
		for kind, err := range errs {
			_, created := requests[kind]
			if refused := slices.Contains(c.refused, kind); refused != errors.Is(err, runtime.Failure("image_not_allowed")) || !refused && err != nil || created == refused {
				t.Errorf("%s, %s: created %v, %v", name, kind, created, err)
			}
		}
	}
}

// The log says why: the operator sees only image_not_allowed in the panel.
//
// Task: TASK-0651 AC-02
func TestRefusedImageIsLogged(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	for config, want := range map[string]string{
		`{"Labels":{"halvo.task":"true"}}`:              `it has the reserved label \"halvo.task\"`,
		`{"Volumes":{"/home/container/a\nb/world":{}}}`: `its volume path \"/home/container/a\\nb/world\" is inside /home/container`,
		`{"Volumes":{"/proc/x":{}}}`:                    `it has the unusable volume path \"/proc/x\"`,
	} {
		var log strings.Builder
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		s := dockerSpec()
		r, d := recorder(t, s)
		d.imageConfig = config
		_, err := r.Create(t.Context(), s, runtime.Launch{Command: "command", Image: s.GetImage(), Argv: s.GetStartupArgv(), Volume: "/srv/v", HeapMiB: 32})
		if err == nil || !strings.Contains(log.String(), "image="+s.GetImage()+" reason=\""+want+"\"\n") {
			t.Errorf("%s: %v, log %s", config, err, log.String())
		}
	}
}

// A task without a user would run as the image's, and one without its image
// has the code of a server without it.
//
// Task: TASK-0651 AC-03
func TestTaskNeedsUserAndImage(t *testing.T) {
	r, d := recorder(t, dockerSpec())
	r.config.Policy = testPolicy(testInstaller)
	req := installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY)
	req.User = ""
	if _, err := r.CreateTask(t.Context(), req); !errors.Is(err, runtime.Failure("validation_failed")) {
		t.Errorf("without a user: %v", err)
	}
	req.User, d.imageConfig = "0:0", ""
	if _, err := r.CreateTask(t.Context(), req); !errors.Is(err, runtime.Failure("image_unavailable")) {
		t.Errorf("without the image: %v", err)
	}
	if len(d.creates) != 0 {
		t.Errorf("%d containers created", len(d.creates))
	}
}

// listed is a container of the fake list below.
type listed struct {
	name   string
	labels map[string]string
}

// listingRuntime answers container lists with the containers that have the
// label of the filter, and inspections of them.
func listingRuntime(t *testing.T, all []listed) *Runtime {
	t.Helper()
	reply := func(r *http.Request, status int, v any) (*http.Response, error) {
		b, err := json.Marshal(v)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, err
	}
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/containers/json") {
			var filters struct {
				Label map[string]bool `json:"label"`
			}
			if err := json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters); err != nil {
				return nil, err
			}
			out := []map[string]any{}
			for i, c := range all {
				if slices.ContainsFunc(slices.Collect(maps.Keys(filters.Label)), func(f string) bool {
					key, value, exact := strings.Cut(f, "=")
					v, has := c.labels[key]
					return has && (!exact || v == value)
				}) {
					out = append(out, map[string]any{"Id": fmt.Sprint("id-", i), "Names": []string{"/" + c.name}, "Labels": c.labels, "State": "running"})
				}
			}
			return reply(r, http.StatusOK, out)
		}
		for i, c := range all {
			if strings.HasSuffix(r.URL.Path, fmt.Sprint("/containers/id-", i, "/json")) {
				return reply(r, http.StatusOK, map[string]any{"Id": fmt.Sprint("id-", i), "Name": "/" + c.name, "Config": map[string]any{"Labels": c.labels}, "State": map[string]any{"Status": "running", "Running": true, "Pid": 7}})
			}
		}
		return reply(r, http.StatusNotFound, map[string]string{"message": "No such container"})
	})}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &Runtime{client: c}
}

// A container of an earlier version can have labels from its image. A server
// is found by its name and its server ID whatever they say, and is neither a
// task nor a sandbox. A container with another name is none of Halvo's, even
// with all of its labels: only the report of unknown containers shows it.
//
// Task: TASK-0651 AC-02
func TestAttackLabelsOfAnotherContainer(t *testing.T) {
	plain, labeled, copied, other := ids.New(ids.Server), ids.New(ids.Server), ids.New(ids.Server), ids.New(ids.Server)
	labels := func(id string, more map[string]string) map[string]string {
		l := map[string]string{"halvo.server_id": id, "halvo.generation": "1"}
		maps.Copy(l, more)
		return l
	}
	task := map[string]string{"halvo.task": "true"}
	installer := server.InstallerName(plain, ids.New(ids.Command))
	r := listingRuntime(t, []listed{
		{"halvo-" + plain, labels(plain, nil)},
		{"halvo-" + labeled, labels(labeled, map[string]string{"halvo.task": "true", "halvo.netns_for": plain})},
		{"web", labels(copied, nil)},
		{"halvo-" + plain + "-copy", labels(plain, nil)},
		{"halvo-" + other, labels(plain, nil)},
		{installer, labels(plain, task)},
		{server.FixupName(labeled, ids.New(ids.Command), 1), labels(labeled, task)},
		{"halvo-", labels("", task)},
		{"halvo-x", labels("x", nil)},
		{macvlan.SandboxPrefix + other, map[string]string{"halvo.netns_for": other}},
	})
	want, reported := []string{plain, labeled}, []string{plain, labeled, copied, plain, plain, "x"}
	slices.Sort(want)
	slices.Sort(reported)

	list, err := r.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range list {
		got = append(got, c.ServerID)
	}
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("servers %q, want %q", got, want)
	}
	inventory, err := r.Labeled(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, c := range inventory {
		got = append(got, c.ServerID)
	}
	if slices.Sort(got); !slices.Equal(got, reported) {
		t.Errorf("reported %q, want %q", got, reported)
	}
	tasks, err := r.ListTasks(t.Context())
	if err != nil || len(tasks) != 2 || slices.ContainsFunc(tasks, func(s runtime.TaskState) bool { return s.Name == "halvo-"+labeled }) {
		t.Errorf("tasks %+v, %v", tasks, err)
	}
	boxes, err := r.ListSandboxes(t.Context())
	if err != nil || len(boxes) != 1 || boxes[0].ServerID != other {
		t.Errorf("sandboxes %+v, %v", boxes, err)
	}
}
