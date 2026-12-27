package docker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

func installerRequest(rootfs daemonv1.InstallRootfs) runtime.TaskRequest {
	spec := dockerSpec()
	spec.Install = &daemonv1.InstallSpec{Rootfs: rootfs}
	return server.InstallerRequest(spec, ids.New(ids.Command), "halvo/test-installer:m2", "/srv/v", "/srv/s", 1<<30, "")
}

// D68: package mode opens exactly the rootfs and adds exactly two
// capabilities. The whole host config is compared, so a weaker seccomp
// profile, a device, a mount or a missing limit would show.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-60
func TestAttackWritableInstallerHostConfig(t *testing.T) {
	build := func(rootfs daemonv1.InstallRootfs, scratch uint64) *container.HostConfig {
		r := installerRequest(rootfs)
		r.ScratchBytes = scratch
		h, err := taskHostConfig(r)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	readOnly := build(daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY, 0)
	measured, bounded := build(daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE, 0), build(daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE, 1<<30)
	if want := map[string]string{"size": "1073741824"}; !reflect.DeepEqual(bounded.StorageOpt, want) || measured.StorageOpt != nil || readOnly.StorageOpt != nil {
		t.Errorf("storage options %v, %v and %v", bounded.StorageOpt, measured.StorageOpt, readOnly.StorageOpt)
	}
	bounded.StorageOpt = nil
	if !reflect.DeepEqual(bounded, measured) {
		t.Errorf("the scratch mode changes more than the size:\n%+v\n%+v", bounded, measured)
	}
	if measured.ReadonlyRootfs || !readOnly.ReadonlyRootfs || measured.Privileged || !slices.Equal(measured.CapDrop, []string{"ALL"}) {
		t.Errorf("rootfs or privileges: %+v", measured)
	}
	if want := []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID"}; !slices.Equal(measured.CapAdd, want) {
		t.Errorf("capabilities %q", measured.CapAdd)
	}
	measured.ReadonlyRootfs, measured.CapAdd = true, readOnly.CapAdd
	if !reflect.DeepEqual(measured, readOnly) {
		t.Errorf("host configs differ:\nwritable  %+v\nread-only %+v", measured, readOnly)
	}
}

// Only an installer gets a writable rootfs, and only with one the
// capabilities of package mode or a scratch size.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-60
func TestAttackWritableTaskRefused(t *testing.T) {
	spec := dockerSpec()
	fixup := func() runtime.TaskRequest {
		return server.FixupRequest(spec, ids.New(ids.Command), 1, "halvo/test-installer:m2", "/srv/v", 988, 988)
	}
	readOnly := func() runtime.TaskRequest { return installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY) }
	writable := func() runtime.TaskRequest { return installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE) }
	r, d := recorder(t, spec)
	r.config.Policy = testPolicy("halvo/test-installer:m2")
	for name, c := range map[string]struct {
		request runtime.TaskRequest
		change  func(*runtime.TaskRequest)
	}{
		"writable fixup":               {fixup(), func(r *runtime.TaskRequest) { r.ReadonlyRootfs = false }},
		"fixup with SETUID":            {fixup(), func(r *runtime.TaskRequest) { r.CapAdd = append(r.CapAdd, "SETUID") }},
		"read-only with SETUID":        {readOnly(), func(r *runtime.TaskRequest) { r.CapAdd = append(r.CapAdd, "SETUID") }},
		"read-only with SETGID":        {readOnly(), func(r *runtime.TaskRequest) { r.CapAdd = append(r.CapAdd, "SETGID") }},
		"read-only with a size":        {readOnly(), func(r *runtime.TaskRequest) { r.ScratchBytes = 1 }},
		"writable with MKNOD":          {writable(), func(r *runtime.TaskRequest) { r.CapAdd = append(r.CapAdd, "MKNOD") }},
		"writable with SETFCAP":        {writable(), func(r *runtime.TaskRequest) { r.CapAdd = append(r.CapAdd, "SETFCAP") }},
		"writable with SYS_CHROOT":     {writable(), func(r *runtime.TaskRequest) { r.CapAdd = append(r.CapAdd, "SYS_CHROOT") }},
		"writable with NET_RAW":        {writable(), func(r *runtime.TaskRequest) { r.CapAdd = append(r.CapAdd, "NET_RAW") }},
		"writable with another name":   {writable(), func(r *runtime.TaskRequest) { r.Name = strings.Replace(r.Name, "-install-", "-other-", 1) }},
		"writable with a server's one": {writable(), func(r *runtime.TaskRequest) { r.Name = "halvo-" + spec.GetServerId() }},
	} {
		if _, err := taskHostConfig(c.request); err != nil {
			t.Fatalf("%s: refused before the change: %v", name, err)
		}
		c.change(&c.request)
		if _, err := r.CreateTask(t.Context(), c.request); !errors.Is(err, runtime.Failure("validation_failed")) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(d.creates) != 0 {
		t.Fatalf("%d containers created", len(d.creates))
	}
	if _, err := r.CreateTask(t.Context(), writable()); err != nil || len(d.creates) != 1 {
		t.Fatalf("the installer itself: %v, %d created", err, len(d.creates))
	}
}

// scratchDocker answers the calls of the scratch probe and of a measurement.
type scratchDocker struct {
	info      string
	createErr string
	inspect   string
	calls     []string
	create    container.CreateRequest
}

func (d *scratchDocker) roundTrip(r *http.Request) (*http.Response, error) {
	_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/") // without the API version
	d.calls = append(d.calls, r.Method+" "+path)
	status, body := http.StatusOK, `{}`
	switch {
	case path == "info":
		body = d.info
	case path == "containers/create":
		if err := json.NewDecoder(r.Body).Decode(&d.create); err != nil {
			return nil, err
		}
		if status, body = http.StatusCreated, `{"Id":"probe"}`; d.createErr != "" {
			status, body = http.StatusBadRequest, fmt.Sprintf(`{"message":%q}`, d.createErr)
		}
	case path == "images/create":
		if b, err := io.ReadAll(r.Body); err != nil || len(b) != 1024 || strings.Trim(string(b), "\x00") != "" {
			return nil, fmt.Errorf("not an empty archive: %d bytes, %w", len(b), err)
		}
		body = `{"status":"sha256:abc"}`
	case strings.HasPrefix(path, "images/"):
		body = `[]`
	case r.Method == http.MethodDelete:
		status, body = http.StatusNotFound, `{"message":"No such container"}`
	case strings.HasSuffix(path, "/json"):
		if r.URL.Query().Get("size") != "1" {
			return nil, errors.New("inspect without the size")
		}
		body = d.inspect
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func scratchRuntime(t *testing.T, d *scratchDocker) *Runtime {
	t.Helper()
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(d.roundTrip)}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &Runtime{client: c}
}

// D69: only overlay2 that accepts a size counts as a quota. The containerd
// image store accepts the option and ignores it, so it is never asked, and
// every other doubt means that the daemon measures.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestProbeScratch(t *testing.T) {
	const refusal = "--storage-opt is supported only for overlay over xfs with 'pquota' mount option"
	for name, c := range map[string]struct {
		info, createErr   string
		quota, containerd bool
		reason            string
	}{
		"overlay2 with quotas":        {`{"Driver":"overlay2","DriverStatus":[["Backing Filesystem","xfs"]]}`, "", true, false, ""},
		"overlay2 without them":       {`{"Driver":"overlay2","DriverStatus":[["Backing Filesystem","extfs"]]}`, refusal, false, false, refusal},
		"containerd image store":      {`{"Driver":"overlayfs","DriverStatus":[["driver-type","io.containerd.snapshotter.v1"]]}`, "", false, true, "overlayfs"},
		"containerd with that driver": {`{"Driver":"overlay2","DriverStatus":[["driver-type","io.containerd.snapshotter.v1"]]}`, "", false, true, "overlay2"},
		"another driver":              {`{"Driver":"btrfs"}`, "", false, false, "btrfs"},
		"no driver":                   {`{}`, "", false, false, "size limit"},
	} {
		t.Run(name, func(t *testing.T) {
			d := &scratchDocker{info: c.info, createErr: c.createErr}
			got, err := scratchRuntime(t, d).ProbeScratch(t.Context(), 4<<30)
			if err != nil || got.Quota != c.quota || got.Containerd != c.containerd || !strings.Contains(got.Reason, c.reason) || (got.Reason == "") != c.quota {
				t.Fatalf("%+v, %v", got, err)
			}
			asked := !c.containerd && strings.Contains(c.info, `"overlay2"`)
			if !asked {
				if !slices.Equal(d.calls, []string{"GET info"}) {
					t.Fatalf("calls %q", d.calls)
				}
				return
			}
			want := []string{"GET info", "DELETE containers/halvo-scratch-probe", "POST images/create", "POST containers/create", "DELETE containers/halvo-scratch-probe", "DELETE images/halvo/scratch-probe:empty"}
			if !slices.Equal(d.calls, want) {
				t.Fatalf("calls %q", d.calls)
			}
			if h := d.create.HostConfig; h.StorageOpt["size"] != "4294967296" || h.NetworkMode != "none" || h.Privileged || len(h.Mounts)+len(h.Binds) != 0 {
				t.Fatalf("probe %+v", h)
			}
		})
	}
	t.Run("no answer", func(t *testing.T) {
		if got, err := scratchRuntime(t, &scratchDocker{info: "x"}).ProbeScratch(t.Context(), 1); err == nil || got.Quota {
			t.Fatalf("%+v, %v", got, err)
		}
	})
}

// D69: the image store's directory is read from containerd's configuration, and
// nothing in that file can stop the daemon.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestContainerdRoot(t *testing.T) {
	dir := t.TempDir()
	const fallback = "/var/lib/containerd"
	for name, c := range map[string]struct{ config, want string }{
		"moved":         {"version = 3\nroot = \"/data/containerd/\"\n[plugins]\nroot = \"/other\"\n", "/data/containerd"},
		"default":       {"disabled_plugins = [\"cri\"]\n#root = \"/data\"\n", fallback},
		"of a plugin":   {"[plugins.x]\nroot = \"/other\"\n", fallback},
		"relative":      {"root = \"data\"", fallback},
		"no string":     {"root = 5", fallback},
		"broken":        {"root = ", fallback},
		"cut at a MiB":  {"root = \"/data\"\nx = \"" + strings.Repeat("x", 1<<20) + "\"", fallback},
		"empty":         {"", fallback},
		"another field": {"state = \"/run/x\"", fallback},
	} {
		path := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(path, []byte(c.config), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := ContainerdRoot(path); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	for _, path := range []string{filepath.Join(dir, "missing"), dir} {
		if got := ContainerdRoot(path); got != fallback {
			t.Errorf("%s: %q", path, got)
		}
	}
}

// D69: a container without a layer size is not an empty one.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestLayerBytes(t *testing.T) {
	for inspect, want := range map[string]struct {
		size uint64
		ok   bool
	}{
		`{"Id":"x","SizeRw":12345}`: {12345, true},
		`{"Id":"x","SizeRw":0}`:     {0, true},
		`{"Id":"x"}`:                {0, false},
		`{"Id":"x","SizeRw":-1}`:    {0, false},
	} {
		got, err := scratchRuntime(t, &scratchDocker{inspect: inspect}).LayerBytes(t.Context(), "x")
		if got != want.size || (err == nil) != want.ok {
			t.Errorf("%s: %d, %v", inspect, got, err)
		}
	}
}

// D69: whether an installer is measured is read from its container.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestInspectTaskScratch(t *testing.T) {
	name := installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE).Name
	for host, want := range map[string]struct {
		writable bool
		bytes    uint64
	}{
		`{"ReadonlyRootfs":true}`:                                 {false, 0},
		`{"ReadonlyRootfs":false}`:                                {true, 0},
		`{"StorageOpt":{"size":"4294967296"}}`:                    {true, 4 << 30},
		`{"StorageOpt":{"size":"4G"}}`:                            {true, 0},
		`{"StorageOpt":{"size":"-1"}}`:                            {true, 0},
		`{"StorageOpt":{"other":"1"}}`:                            {true, 0},
		`{"ReadonlyRootfs":true,"StorageOpt":{"size":"1048576"}}`: {false, 0},
	} {
		c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(func(r *http.Request) (*http.Response, error) {
			body := `{"Id":"x","Config":{"Labels":{"halvo.task":"true"}},"State":{"Status":"running"},"HostConfig":` + host + `}`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})}))
		if err != nil {
			t.Fatal(err)
		}
		st, err := (&Runtime{client: c}).InspectTask(t.Context(), name)
		_ = c.Close()
		if err != nil || st == nil || st.Writable != want.writable || st.ScratchBytes != want.bytes {
			t.Errorf("%s: %+v, %v", host, st, err)
		}
	}
}
