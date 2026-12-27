package docker

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// D33: Docker says which store it uses; its answer is read again every time.
//
// Task: TASK-0642 AC-01
func TestImageStore(t *testing.T) {
	const containerd = `"DriverStatus":[["driver-type","io.containerd.snapshotter.v1"]]`
	for name, c := range map[string]struct {
		info string
		want ImageStore
	}{
		"overlay2":                            {`{"Driver":"overlay2","DriverStatus":[["Backing Filesystem","extfs"]],"Containerd":{"Address":"/run/containerd/containerd.sock"}}`, ImageStore{Driver: "overlay2"}},
		"overlay2, containerd of dockerd":     {`{"Driver":"overlay2","Containerd":{"Address":"/var/run/docker/containerd/containerd.sock"}}`, ImageStore{Driver: "overlay2"}},
		"containerd of the system":            {`{"Driver":"overlayfs",` + containerd + `,"Containerd":{"Address":"/run/containerd/containerd.sock"}}`, ImageStore{Driver: "overlayfs", Containerd: true}},
		"containerd of dockerd":               {`{"Driver":"overlayfs",` + containerd + `,"Containerd":{"Address":"/var/run/docker/containerd/containerd.sock"}}`, ImageStore{Driver: "overlayfs", Containerd: true, Embedded: true}},
		"containerd that Docker does not say": {`{"Driver":"overlayfs",` + containerd + `}`, ImageStore{Driver: "overlayfs", Containerd: true}},
	} {
		d := &scratchDocker{info: c.info}
		r := scratchRuntime(t, d)
		if got, err := r.ImageStore(t.Context()); err != nil || got != c.want {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		d.info = `{"Driver":"btrfs"}`
		if got, err := r.ImageStore(t.Context()); err != nil || got != (ImageStore{Driver: "btrfs"}) || !slices.Equal(d.calls, []string{"GET info", "GET info"}) {
			t.Errorf("%s: after a change %+v, %v, calls %q", name, got, err, d.calls)
		}
	}
	if got, err := scratchRuntime(t, &scratchDocker{info: "x"}).ImageStore(t.Context()); err == nil {
		t.Errorf("no answer: %+v", got)
	}
}

// D33: containerd's directory counts only if the images are really in it. A
// directory that nobody uses would make the admission look at the wrong
// filesystem.
//
// Task: TASK-0642 AC-01
func TestImageStoreDir(t *testing.T) {
	const dataRoot = "/data-root"
	dir := t.TempDir()
	root := func(name string, sub ...string) string {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Join(append([]string{path}, sub...)...), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	used, unused := root("used", "io.containerd.snapshotter.v1.overlayfs"), root("unused", "io.containerd.content.v1.content")
	private := root("private", "io.containerd.snapshotter.v1.overlayfs")
	if err := os.Chmod(private, 0); err != nil { // halvod doctor without root
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(private, 0o700) }) //nolint:gosec // a directory the test removes
	containerd := ImageStore{Driver: "overlayfs", Containerd: true}
	for name, c := range map[string]struct {
		store ImageStore
		root  string
		want  string
		known bool
	}{
		"overlay2":                  {ImageStore{Driver: "overlay2"}, used, dataRoot, true},
		"containerd":                {containerd, used, used, true},
		"containerd, only for root": {containerd, private, private, true},
		"containerd of dockerd":     {ImageStore{Driver: "overlayfs", Containerd: true, Embedded: true}, used, dataRoot, true},
		"another snapshotter":       {ImageStore{Driver: "native", Containerd: true}, used, dataRoot, false},
		"a directory without it":    {containerd, unused, dataRoot, false},
		"no directory":              {containerd, filepath.Join(dir, "missing"), dataRoot, false},
	} {
		config := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(config, []byte("root = \""+c.root+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, known := c.store.Dir(dataRoot, config); got != c.want || known != c.known {
			t.Errorf("%s: %q, %v", name, got, known)
		}
	}
}
