package docker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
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
	launch := runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, Volume: "/srv/v", HeapMiB: 32}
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
		errs[kind] = create(r)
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
// health check are not the image's.
//
// Task: TASK-0651 AC-01, AC-03
// AC: SPEC-0002 AC-62
func TestImageConfigurationHasNoEffect(t *testing.T) {
	requests, errs := createEach(t, `{"Entrypoint":["/entrypoint.sh"],"User":"root","WorkingDir":"/opt/app",
		"Volumes":{"/data":{},"/var/log/":{},"/srv//a b":{},"/home/container/":{},"/mnt/server":{},"/tmp":{}},
		"Labels":{"org.opencontainers.image.title":"x","halvo":"x"},
		"Healthcheck":{"Test":["CMD-SHELL","touch /tmp/health"],"Interval":1000000}}`)
	const volume, none = "noexec,nosuid,nodev,size=64m", ""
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
		if got.User != want.user || got.WorkingDir != want.dir || len(got.Volumes) != 0 {
			t.Errorf("%s: user %q, working directory %q, volumes %v", kind, got.User, got.WorkingDir, got.Volumes)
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

// D71: an image with a label of Halvo is refused before Docker creates
// anything, and so is one with a volume path that no mount can cover.
//
// Task: TASK-0651 AC-02
// AC: SPEC-0002 AC-62
func TestImageRefused(t *testing.T) {
	for name, config := range map[string]string{
		"halvo.task":           `{"Labels":{"a":"b","halvo.task":"true"}}`,
		"halvo.netns_for":      `{"Labels":{"halvo.netns_for":"srv"}}`,
		"an unknown one":       `{"Labels":{"halvo.":""}}`,
		"volume on the rootfs": `{"Volumes":{"/data/..":{}}}`,
		"relative volume":      `{"Volumes":{"data":{}}}`,
		"empty volume":         `{"Volumes":{"":{}}}`,
	} {
		config = strings.Replace(config, "{", `{"Entrypoint":["/entrypoint.sh"],`, 1)
		requests, errs := createEach(t, config)
		for kind, err := range errs {
			if !errors.Is(err, runtime.Failure("image_not_allowed")) {
				t.Errorf("%s, %s: %v", name, kind, err)
			}
		}
		if len(errs) != 5 || len(requests) != 0 {
			t.Errorf("%s: %d kinds, %d containers created", name, len(errs), len(requests))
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
// task nor a sandbox. One with another name is found as long as it has no
// label of a task.
//
// Task: TASK-0651 AC-02
func TestServerWithLabelsOfItsImageIsListed(t *testing.T) {
	plain, labeled, renamed, other := ids.New(ids.Server), ids.New(ids.Server), ids.New(ids.Server), ids.New(ids.Server)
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
		{"web", labels(renamed, nil)},
		{installer, labels(plain, task)},
		{server.FixupName(labeled, ids.New(ids.Command), 1), labels(labeled, task)},
		{"halvo-", labels("", task)},
		{macvlan.SandboxPrefix + other, map[string]string{"halvo.netns_for": other}},
	})
	want := []string{plain, labeled, renamed}
	slices.Sort(want)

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
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("labeled %q, want %q", got, want)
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
