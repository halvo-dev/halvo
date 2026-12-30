package docker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// usualDirs are the directories that every image of the tests has, and the
// files that Docker puts into every container.
func usualDirs(entries map[string]string) map[string]string {
	all := map[string]string{"/etc/hosts": "file", "/etc/hostname": "file", "/etc/resolv.conf": "file", "/etc/passwd": "file", "/etc/group": "file"}
	for _, dir := range []string{"/dev", "/etc", "/home", "/home/container", "/mnt", "/opt", "/opt/maps", "/proc", "/run", "/srv", "/sys", "/tmp", "/usr", "/var"} {
		all[dir] = "dir"
	}
	maps.Copy(all, entries)
	return all
}

// volumesConfig is the configuration of an image with these volume paths.
func volumesConfig(t *testing.T, volumes ...string) string {
	t.Helper()
	config := map[string]any{"Entrypoint": []string{"/entrypoint.sh"}, "Volumes": map[string]any{}}
	for _, v := range volumes {
		config["Volumes"].(map[string]any)[v] = struct{}{}
	}
	b, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// logOf returns what do logs.
func logOf(t *testing.T, do func()) string {
	t.Helper()
	var log strings.Builder
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	do()
	return log.String()
}

// runc follows the symlinks of the image on the way to a volume path, so the
// rules hold for the place where the path ends up: nothing covers a mount of
// Halvo, and nothing of the image gets into one. A refusal names the path and
// the place.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestAttackImageLeadsAVolumeElsewhere(t *testing.T) {
	const plain, tmp = imageVolumeOptions, "noexec,nosuid,nodev,size=100m"
	for name, c := range map[string]struct {
		files   map[string]string
		volumes []string
		mount   string            // target of an admin mount
		tmpfs   map[string]string // besides /tmp
		again   map[string]string // volume path → target of the mount that it gets as well
		refused string
	}{
		"no symlink":          {volumes: []string{"/data", "/srv/x"}, tmpfs: map[string]string{"/data": plain, "/srv/x": plain}},
		"a harmless one":      {files: map[string]string{"/var/run": "> /run"}, volumes: []string{"/var/run/app"}, tmpfs: map[string]string{"/var/run/app": plain}},
		"to an admin mount":   {files: map[string]string{"/var/run": "> /run"}, volumes: []string{"/var/run/app"}, mount: "/run/app", again: map[string]string{"/var/run/app": "/run/app"}},
		"the admin mount":     {volumes: []string{"/run/app"}, mount: "/run/app"},
		"into an admin mount": {files: map[string]string{"/v": "> /opt/maps"}, volumes: []string{"/v/x/y"}, mount: "/opt/maps", refused: `its volume path "/v/x/y" leads to "/opt/maps/x/y", inside the mount at /opt/maps`},
		// What is below the mount in the image does not count.
		"a symlink below the mount": {files: map[string]string{"/v": "> /opt/maps", "/opt/maps/x": "> /srv"}, volumes: []string{"/v/x/y"}, mount: "/opt/maps", refused: `its volume path "/v/x/y" leads to "/opt/maps/x/y", inside the mount at /opt/maps`},
		"to the data directory":     {files: map[string]string{"/data": "> /home/container"}, volumes: []string{"/data"}, again: map[string]string{"/data": "/home/container"}},
		"into the data directory":   {files: map[string]string{"/data": "> /home/container"}, volumes: []string{"/data/b/c"}, refused: `its volume path "/data/b/c" leads to "/home/container/b/c", inside the mount at /home/container`},
		"through a file of the server": {files: map[string]string{"/data": "> /home/container", "/home/container/a": "> /etc"}, volumes: []string{"/data/a/apk"},
			refused: `its volume path "/data/a/apk" leads to "/home/container/a/apk", inside the mount at /home/container`},
		"a chain":               {files: map[string]string{"/a": "> /b/c", "/b": "> /srv", "/srv/c": "> /home"}, volumes: []string{"/a/container/x"}, refused: `its volume path "/a/container/x" leads to "/home/container/x", inside the mount at /home/container`},
		"the moved data dir":    {files: map[string]string{"/home": "> /usr/home", "/usr/home": "dir", "/usr/home/container": "dir"}, volumes: []string{"/usr/home/container/x"}, refused: `its volume path "/usr/home/container/x" leads to "/usr/home/container/x", inside the mount at /home/container`},
		"above the moved one":   {files: map[string]string{"/home": "> /usr/home", "/usr/home": "dir", "/usr/home/container": "dir"}, volumes: []string{"/usr/home"}, refused: `its volume path "/usr/home" leads to "/usr/home", where it would cover the mount at /home/container`},
		"to /proc":              {files: map[string]string{"/l": "> /proc/sys"}, volumes: []string{"/l/kernel"}, refused: `its volume path "/l/kernel" leads to "/proc/sys/kernel", which is no place for a volume`},
		"to /sys":               {files: map[string]string{"/l": "> /sys"}, volumes: []string{"/l"}, refused: `its volume path "/l" leads to "/sys", which is no place for a volume`},
		"to /dev":               {files: map[string]string{"/l": "> /dev"}, volumes: []string{"/l/shm"}, refused: `its volume path "/l/shm" leads to "/dev/shm", which is no place for a volume`},
		"to the root directory": {files: map[string]string{"/l": "> /"}, volumes: []string{"/l"}, refused: `its volume path "/l" leads to "/", which is no place for a volume`},
		"to a file":             {files: map[string]string{"/l": "> /etc/passwd"}, volumes: []string{"/l"}, refused: `its volume path "/l" leads to "/etc/passwd", which is no directory`},
		"over a file of Docker": {volumes: []string{"/etc/hosts"}, refused: `its volume path "/etc/hosts" leads to "/etc/hosts", which is no directory`},
		"through a file":        {files: map[string]string{"/srv/f": "file"}, volumes: []string{"/srv/f/x"}, refused: `its volume path "/srv/f/x" leads nowhere usable: the path has no usable place in the image: a file is on the way`},
		"a loop":                {files: map[string]string{"/l": "> /m", "/m": "> l"}, volumes: []string{"/l/x"}, refused: `its volume path "/l/x" leads nowhere usable: `},
		// Docker names the end of a chain only. runc goes through every symlink
		// of it, and follows the files of the server where a mount is.
		"through the data directory": {files: map[string]string{"/v": "> /home/container/esc", "/home/container/esc": "> /srv/x"}, volumes: []string{"/v/a/b"},
			refused: `its volume path "/v/a/b" leads to "/home/container/esc/a/b", inside the mount at /home/container`},
		"through an admin mount": {files: map[string]string{"/v": "> /opt/maps/esc", "/opt/maps/esc": "> /srv/x"}, volumes: []string{"/v/a/b"}, mount: "/opt/maps",
			refused: `its volume path "/v/a/b" leads to "/opt/maps/esc/a/b", inside the mount at /opt/maps`},
		"through the tmpfs, first": {files: map[string]string{"/v": "> /tmp/esc", "/tmp/esc": "> /srv/x"}, volumes: []string{"/v"}, refused: `its volume path "/v" leads to "/tmp/esc", inside the mount at /tmp`},
		"a relative symlink":       {files: map[string]string{"/srv/v": "> ../home/./container//esc", "/home/container/esc": "> ../../srv/x"}, volumes: []string{"/srv/v/a"}, refused: `its volume path "/srv/v/a" leads to "/home/container/esc/a", inside the mount at /home/container`},
		"up behind a symlink":      {files: map[string]string{"/v": "> /l/../container/x", "/l": "> /home/container", "/container": "dir"}, volumes: []string{"/v"}, refused: `its volume path "/v" leads nowhere usable: `},
		"up to a harmless place":   {files: map[string]string{"/var/run": "> ../run", "/run/a": "> ../../srv/../opt/b"}, volumes: []string{"/var/run/a/c"}, tmpfs: map[string]string{"/var/run/a/c": plain}},
		// A mount of Halvo that the image leads into another one: the file of the
		// daemon would appear in the directory of the admin.
		"a file of Docker in an admin mount": {files: map[string]string{"/etc/hostname": "> /maps/name", "/maps": "dir", "/maps/name": "> /srv/name", "/srv/name": "file"}, volumes: []string{"/x"}, mount: "/maps",
			refused: `its path /etc/hostname, where Halvo has a mount, leads to /maps/name, inside the mount at /maps`},
		"a file of Docker in the data directory": {files: map[string]string{"/etc/hostname": "> ../home/container/name"}, volumes: []string{"/x"},
			refused: `its path /etc/hostname, where Halvo has a mount, leads to /home/container/name, inside the mount at /home/container`},
		"a file of Docker in the tmpfs": {files: map[string]string{"/etc/hostname": "> /tmp/name"}, volumes: []string{"/x"}, tmpfs: map[string]string{"/x": plain}},
		"a file of Docker up from a mount": {files: map[string]string{"/etc/hostname": "> /opt/maps/../name"}, volumes: []string{"/x"}, mount: "/opt/maps",
			refused: `its path /etc/hostname, where Halvo has a mount, is unusable: `},
		"an admin mount in the data directory": {volumes: []string{"/x"}, mount: "/home/container/a/b", tmpfs: map[string]string{"/x": plain}},
		// /tmp has fewer segments, so the data directory covers it later.
		"the tmpfs in the data directory": {files: map[string]string{"/tmp": "> /home/container/tmp"}, volumes: []string{"/x"}, tmpfs: map[string]string{"/x": plain}},
		// Docker mounts paths with fewer segments first.
		"above an admin mount, first":  {files: map[string]string{"/a": "> /opt"}, volumes: []string{"/a"}, mount: "/opt/maps", tmpfs: map[string]string{"/a": plain}},
		"above an admin mount, later":  {files: map[string]string{"/srv/a": "> /opt"}, volumes: []string{"/srv/a"}, mount: "/opt/maps", refused: `its volume path "/srv/a" leads to "/opt", where it would cover the mount at /opt/maps`},
		"above the files of Docker":    {files: map[string]string{"/srv/e": "> /etc"}, volumes: []string{"/srv/e"}, refused: `its volume path "/srv/e" leads to "/etc", where it would cover the mount at /etc/`},
		"the same mount above another": {files: map[string]string{"/srv/a/b": "> /home/container", "/srv/a": "dir"}, volumes: []string{"/srv/a/b"}, mount: "/home/container/x", refused: `its volume path "/srv/a/b" leads to "/home/container", where it would cover the mount at /home/container/x`},
		"to the tmpfs":                 {files: map[string]string{"/var/tmp": "> /tmp"}, volumes: []string{"/var/tmp"}, tmpfs: map[string]string{"/var/tmp": tmp}},
		"into the tmpfs, later":        {files: map[string]string{"/var/tmp": "> /tmp"}, volumes: []string{"/var/tmp/x", "/tmp/y"}, tmpfs: map[string]string{"/var/tmp/x": plain, "/tmp/y": plain}},
		"into the tmpfs, first":        {files: map[string]string{"/l": "> /tmp/x"}, volumes: []string{"/l"}, refused: `its volume path "/l" leads to "/tmp/x", inside the mount at /tmp`},
		"the tmpfs is a loop":          {files: map[string]string{"/tmp": "loop"}, volumes: []string{"/x"}, refused: `its path /tmp, where Halvo has a mount, is unusable: `},
		"the tmpfs is the root":        {files: map[string]string{"/tmp": "> /"}, volumes: []string{"/x"}, refused: `its path /tmp, where Halvo has a mount, is unusable: `},
		// The tmpfs on /srv hides what the image has below it, unless Docker
		// can mount it later.
		"below another volume": {files: map[string]string{"/srv/x": "> /proc"}, volumes: []string{"/srv", "/srv/x"}, tmpfs: map[string]string{"/srv": plain, "/srv/x": plain}},
		"beside another volume": {files: map[string]string{"/srv/x": "> /home/container", "/z": "> /srv/x"}, volumes: []string{"/srv", "/z"},
			tmpfs: map[string]string{"/srv": plain}, again: map[string]string{"/z": "/home/container"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := dockerSpec()
			launch := runtime.Launch{Command: ids.New(ids.Command), Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, Volume: "/srv/v", HeapMiB: 32}
			if c.mount != "" {
				launch.Mounts = []runtime.Mount{{Source: "/var/lib/halvo/mounts/srv/mnt_a", Target: c.mount, ReadOnly: true}}
			}
			r, d := recorder(t, s)
			d.imageConfig, d.files = volumesConfig(t, c.volumes...), usualDirs(c.files)
			var err error
			log := logOf(t, func() { _, err = r.Create(t.Context(), s, launch) })
			if d.open != 0 {
				t.Errorf("%d containers of the lookup are left", d.open)
			}
			if c.refused != "" {
				if want := "image=" + s.GetImage() + " reason=\"" + strings.ReplaceAll(c.refused, `"`, `\"`); !errors.Is(err, runtime.Failure("image_not_allowed")) || !strings.Contains(log, want) || len(d.creates) != 0 {
					t.Errorf("%v, creates %d, log %s\nwant %s", err, len(d.creates), log, want)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v, log %s", err, log)
			}
			host := sentHost(t, d)
			tmpfs := maps.Clone(host.Tmpfs)
			if tmpfs["/tmp"] != tmp {
				t.Errorf("/tmp has %q", tmpfs["/tmp"])
			}
			if delete(tmpfs, "/tmp"); !maps.Equal(tmpfs, c.tmpfs) {
				t.Errorf("tmpfs %q, want %q", tmpfs, c.tmpfs)
			}
			checkAgain(t, host.Mounts, c.again)
		})
	}
}

func sentHost(t *testing.T, d *recordingDocker) container.HostConfig {
	t.Helper()
	_, body, _ := strings.Cut(d.raw[len(d.raw)-1], "\n")
	var request container.CreateRequest
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	return *request.HostConfig
}

// checkAgain compares the mounts of which there is a second one: by its target,
// with the target of the first. They do not differ otherwise.
func checkAgain(t *testing.T, mounts []mount.Mount, want map[string]string) {
	t.Helper()
	got, first := map[string]string{}, map[string]mount.Mount{}
	for _, m := range mounts {
		original, second := first[m.Source]
		if !second {
			first[m.Source] = m
			continue
		}
		got[m.Target] = original.Target
		same := m
		same.Target, same.BindOptions, original.BindOptions = original.Target, nil, nil
		if same != original || m.BindOptions == nil || *m.BindOptions != *first[m.Source].BindOptions {
			t.Errorf("%+v is not the mount %+v", m, first[m.Source])
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("mounted again %q, want %q", got, want)
	}
}

// An installer and a fixup have the server's files at /mnt/server. The same
// rules hold there.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestAttackImageLeadsAVolumeOfATaskElsewhere(t *testing.T) {
	s := dockerSpec()
	files := usualDirs(map[string]string{"/data": "> /mnt/server", "/mnt/server/a": "> /etc", "/srv/e": "> /etc", "/v": "> /mnt/server/esc", "/mnt/server/esc": "> /srv/x"})
	for kind, request := range map[string]func() runtime.TaskRequest{
		"installer": func() runtime.TaskRequest {
			return installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY)
		},
		"writable installer": func() runtime.TaskRequest {
			return installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE)
		},
		"fixup": func() runtime.TaskRequest {
			return server.FixupRequest(s, ids.New(ids.Command), 1, testInstaller, "/srv/v", 988, 988)
		},
	} {
		for volume, place := range map[string]string{"/data/b/c": "/mnt/server/b/c", "/data/a/apk": "/mnt/server/a/apk", "/srv/e": "/etc", "/data": "", "/v/a": "/mnt/server/esc/a"} {
			r, d := recorder(t, s)
			r.config.Policy, d.imageConfig, d.files = testPolicy(testInstaller), volumesConfig(t, volume), files
			var err error
			log := logOf(t, func() { _, err = r.CreateTask(t.Context(), request()) })
			if d.open != 0 || d.looks != 1 {
				t.Errorf("%s, %s: %d lookups, %d left", kind, volume, d.looks, d.open)
			}
			if place == "" {
				if err != nil {
					t.Errorf("%s, %s: %v", kind, volume, err)
					continue
				}
				checkAgain(t, sentHost(t, d).Mounts, map[string]string{volume: "/mnt/server"})
			} else if want := `its volume path \"` + volume + `\" leads to \"` + place + `\", ` + map[bool]string{true: "where it would cover the mount at /etc/hostname", false: "inside the mount at /mnt/server"}[place == "/etc"]; !errors.Is(err, runtime.Failure("image_not_allowed")) || len(d.creates) != 0 || !strings.Contains(log, want) {
				t.Errorf("%s, %s: %v, creates %d, log %s", kind, volume, err, len(d.creates), log)
			}
		}
	}
}

// An image without a volume path needs no lookup, and neither does one whose
// paths have a mount already. The other ones need it once.
//
// Task: TASK-0558 AC-02
func TestImageLookupOnlyWhenNeeded(t *testing.T) {
	s := dockerSpec()
	launch := runtime.Launch{Command: ids.New(ids.Command), Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, Volume: "/srv/v", HeapMiB: 32}
	ahead := func(r *Runtime) error {
		return r.LookAhead(t.Context(), s.GetServerId(), launch.Command, s.GetImage())
	}
	for _, c := range []struct {
		name          string
		volumes       []string
		ahead, create int // lookups after LookAhead and after two creations without it
	}{
		{"no volume", nil, 0, 0},
		{"mounted already", []string{"/home/container", "/tmp"}, 1, 0},
		{"a volume", []string{"/data", "/srv/x"}, 1, 1},
		{"a refused path", []string{"/proc"}, 0, 0},
	} {
		refused := slices.Contains(c.volumes, "/proc")
		r, d := recorder(t, s)
		d.imageConfig, d.files = volumesConfig(t, c.volumes...), usualDirs(nil)
		for range 2 {
			if _, err := r.Create(t.Context(), s, launch); (err != nil) != refused || d.looks != c.create || d.open != 0 {
				t.Errorf("%s: %v, %d lookups, %d left", c.name, err, d.looks, d.open)
			}
		}
		r, d = recorder(t, s)
		d.imageConfig, d.files = volumesConfig(t, c.volumes...), usualDirs(nil)
		if err := ahead(r); err != nil || d.looks != c.ahead || d.open != 0 {
			t.Errorf("%s: %v, %d lookups ahead, %d left", c.name, err, d.looks, d.open)
		}
		if _, err := r.Create(t.Context(), s, launch); (err != nil) != refused || d.looks != c.ahead {
			t.Errorf("%s: %v, %d lookups after one ahead", c.name, err, d.looks)
		}
	}
}

// An image that cannot be looked at is no refused image: Docker has a problem.
// The container is not created without the answer.
//
// Task: TASK-0558 AC-02
func TestImageLookupFails(t *testing.T) {
	s := dockerSpec()
	r, d := recorder(t, s)
	d.imageConfig, d.deaf = volumesConfig(t, "/data"), true
	_, err := r.Create(t.Context(), s, runtime.Launch{Command: ids.New(ids.Command), Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, Volume: "/srv/v", HeapMiB: 32})
	if runtime.Code(err) != "runtime_failed" || len(d.creates) != 0 || d.looks != 1 || d.open != 0 {
		t.Errorf("%v, creates %d, lookups %d, %d left", err, len(d.creates), d.looks, d.open)
	}
	if err = r.LookAhead(t.Context(), s.GetServerId(), ids.New(ids.Command), s.GetImage()); err == nil || d.open != 0 {
		t.Errorf("looked ahead: %v, %d left", err, d.open)
	}
}

// The second mount on a volume path is no mount of its own: what looks at the
// mounts of a container sees each source once, at the target that Halvo chose.
//
// Task: TASK-0558 AC-02
func TestInspectShowsAMountOnce(t *testing.T) {
	id := ids.New(ids.Server)
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(func(r *http.Request) (*http.Response, error) {
		body := fmt.Sprintf(`{"Id":"c","State":{"Running":true},"Config":{"Labels":{"halvo.server_id":%q,"halvo.generation":"1"}},"HostConfig":{"Mounts":[
			{"Type":"bind","Source":"/srv/v","Target":"/home/container"},
			{"Type":"bind","Source":"/srv/a","Target":"/run/app","ReadOnly":true},
			{"Type":"bind","Source":"/srv/a","Target":"/var/run/app","ReadOnly":true}]}}`, id)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	got, err := (&Runtime{client: c}).Find(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if want := []runtime.Mount{{Source: "/srv/v", Target: "/home/container"}, {Source: "/srv/a", Target: "/run/app", ReadOnly: true}}; !slices.Equal(got.Mounts, want) {
		t.Errorf("mounts %+v", got.Mounts)
	}
}
