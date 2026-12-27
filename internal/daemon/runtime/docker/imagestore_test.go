package docker

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
		"containerd of the system":            {`{"Driver":"overlayfs",` + containerd + `,"Containerd":{"Address":"/run/containerd/containerd.sock"}}`, ImageStore{Driver: "overlayfs", Containerd: true, Socket: "/run/containerd/containerd.sock"}},
		"containerd of dockerd":               {`{"Driver":"overlayfs",` + containerd + `,"Containerd":{"Address":"/var/run/docker/containerd/containerd.sock"}}`, ImageStore{Driver: "overlayfs", Containerd: true, Socket: "/var/run/docker/containerd/containerd.sock"}},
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

// hostProc is the /proc of a host with several containerd processes.
type hostProc struct {
	fs.FS
	dir string
	// moved: containerd sees another mount under the path of an open file.
	moved map[string]string
	// denied is a directory that only root may read.
	denied string
	// sockets is the content of net/unix.
	sockets string
}

func (p *hostProc) Open(name string) (fs.File, error) {
	if name == p.denied {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return p.FS.Open(name)
}

func (p *hostProc) Lstat(name string) (fs.FileInfo, error) { return fs.Lstat(p.FS, name) }

func (p *hostProc) ReadLink(name string) (string, error) {
	target, err := fs.ReadLink(p.FS, name)
	if to := p.moved[target]; to != "" {
		return to, err
	}
	return target, err
}

func (p *hostProc) write(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(p.dir, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o600)); err != nil {
		t.Fatal(err)
	}
}

// run starts a process that listens on socket and has files open.
func (p *hostProc) run(t *testing.T, pid int, comm, socket string, files ...string) {
	t.Helper()
	proc, inode := strconv.Itoa(pid), strconv.Itoa(pid*1000)
	// A client's connection has the same path; only one of them listens.
	p.sockets += "ffff0000: 00000003 00000000 00000000 0001 03 7 " + socket + "\nffff0001: 00000002 00000000 00010000 0001 01 " + inode + " " + socket + "\n"
	p.write(t, "net/unix", p.sockets)
	p.write(t, proc+"/comm", comm+"\n")
	fd := filepath.Join(p.dir, proc, "fd")
	if err := os.Mkdir(fd, 0o700); err != nil {
		t.Fatal(err)
	}
	for i, target := range append([]string{"socket:[7]", "/dev/null", "/gone (deleted)", "socket:[" + inode + "]"}, files...) {
		if err := os.Symlink(target, filepath.Join(fd, strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
}

func newHostProc(t *testing.T) *hostProc {
	dir := t.TempDir()
	p := &hostProc{FS: os.DirFS(dir), dir: dir, sockets: "Num       RefCount Protocol Flags    Type St Inode Path\nffff: 00000002 00000000 00010000 0001 01 5\n"}
	p.write(t, "net/unix", p.sockets)
	p.write(t, "1/comm", "systemd\n")
	return p
}

// D33: the directories of the images are the ones that the containerd of Docker
// has open, whatever its configuration, its flags or an old directory say.
// Everything else is a guess and says so.
//
// Task: TASK-0642 AC-01
func TestImageStoreDirs(t *testing.T) {
	const (
		dataRoot = "/data-root"
		socket   = "/run/containerd/containerd.sock"
		name     = "io.containerd.snapshotter.v1.overlayfs"
		native   = "io.containerd.snapshotter.v1.native"
		content  = "io.containerd.content.v1.content"
	)
	store := ImageStore{Driver: "overlayfs", Containerd: true, Socket: socket}
	// tree is a root of containerd with these directories of plugins. The ones
	// with a ! have been used.
	tree := func(t *testing.T, plugins ...string) string {
		root := t.TempDir()
		for _, plugin := range append([]string{"io.containerd.metadata.v1.bolt", content}, plugins...) {
			dir, used := strings.CutSuffix(plugin, "!")
			if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if used {
				write(t, filepath.Join(root, dir, "metadata.db"))
			}
		}
		write(t, root+containerdMetadata)
		return root
	}
	type want struct {
		pull, layers []string
		doubt        string
	}
	usual := func(root string) want {
		return want{[]string{root, root + "/" + content, root + "/" + name}, []string{root + "/" + name}, ""}
	}
	doubt := func(w want, reason string) want { w.doubt = reason; return w }
	guess := func(reason string) want { return want{[]string{dataRoot}, []string{dataRoot}, reason} }
	for title, setup := range map[string]func(t *testing.T, p *hostProc, s *ImageStore) (configured string, w want){
		"overlay2": func(t *testing.T, p *hostProc, s *ImageStore) (string, want) {
			*s = ImageStore{Driver: "overlay2"}
			return tree(t, name), guess("")
		},
		"containerd": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, name+"!", native+"!")
			p.run(t, 20, "containerd", socket, root+containerdMetadata, root+"/"+name+"/metadata.db", root+"/"+native+"/metadata.db")
			return root, usual(root)
		},
		// By a flag, or by a file that the configuration imports.
		"a root that the configuration does not name": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, name)
			p.run(t, 20, "containerd", socket, root+containerdMetadata)
			return tree(t, name+"!"), usual(root)
		},
		"started by dockerd, next to the one of the system": func(t *testing.T, p *hostProc, s *ImageStore) (string, want) {
			system, own := tree(t, name+"!"), tree(t, name+"!")
			p.run(t, 20, "containerd", socket, system+containerdMetadata, system+"/"+name+"/metadata.db")
			s.Socket = "/srv/exec-root/containerd/containerd.sock"
			p.run(t, 21, "containerd", s.Socket, own+containerdMetadata, own+"/"+name+"/metadata.db")
			return system, usual(own)
		},
		"another way to write the socket": func(t *testing.T, p *hostProc, s *ImageStore) (string, want) {
			root := tree(t, name)
			s.Socket = "unix:///var/run/containerd/containerd.sock"
			p.run(t, 20, "containerd", socket, root+containerdMetadata)
			return "/none", usual(root)
		},
		"root_path": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root, snapshots := tree(t, native+"!"), filepath.Join(t.TempDir(), "snapshots")
			write(t, snapshots+"/metadata.db")
			p.run(t, 20, "containerd", socket, root+containerdMetadata, root+"/"+native+"/metadata.db", snapshots+"/metadata.db")
			return root, want{[]string{root, root + "/" + content, snapshots}, []string{snapshots}, ""}
		},
		"root_path, and the directory from before": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root, snapshots := tree(t, name+"!"), filepath.Join(t.TempDir(), "snapshots")
			write(t, snapshots+"/metadata.db")
			p.run(t, 20, "containerd", socket, root+containerdMetadata, snapshots+"/metadata.db")
			return root, want{[]string{root, root + "/" + content, snapshots, root + "/" + name}, []string{snapshots, root + "/" + name}, ""}
		},
		"not used since the start": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, name+"!")
			p.run(t, 20, "containerd", socket, root+containerdMetadata)
			return root, doubt(usual(root), "containerd has not used "+root+"/"+name)
		},
		"a snapshotter without a directory": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, native)
			p.run(t, 20, "containerd", socket, root+containerdMetadata)
			return root, want{[]string{root, root + "/" + content, root}, []string{root}, "no directory for the snapshotter overlayfs"}
		},

		"Docker does not name it": func(t *testing.T, p *hostProc, s *ImageStore) (string, want) {
			root := tree(t, name+"!")
			p.run(t, 20, "containerd", socket, root+containerdMetadata, root+"/"+name+"/metadata.db")
			s.Socket = ""
			return root, doubt(usual(root), "about which containerd it uses")
		},
		"nobody listens": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, name+"!")
			p.run(t, 20, "containerd", "/run/other.sock", root+containerdMetadata, root+"/"+name+"/metadata.db")
			return root, doubt(usual(root), "nothing listens on "+socket)
		},
		"without root": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, name+"!")
			p.run(t, 20, "containerd", socket, root+containerdMetadata, root+"/"+name+"/metadata.db")
			p.denied = "20/fd"
			return root, doubt(usual(root), "permission denied")
		},
		"another process on the socket": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, name+"!")
			p.run(t, 20, "proxy", socket, root+containerdMetadata, root+"/"+name+"/metadata.db")
			return root, doubt(usual(root), "its process cannot be seen")
		},
		"other mounts": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root, here := tree(t, name+"!"), tree(t, name+"!")
			p.run(t, 20, "containerd", socket, root+containerdMetadata, root+"/"+name+"/metadata.db")
			p.moved = map[string]string{root + containerdMetadata: here + containerdMetadata, root + "/" + name + "/metadata.db": here + "/" + name + "/metadata.db"}
			return here, doubt(usual(here), "no directory that can be seen here")
		},
		"no /proc and a configuration that is wrong": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			p.denied = "net/unix"
			return tree(t, native), guess("permission denied")
		},
		"no /proc and a directory only for root": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			p.denied = "net/unix"
			root := tree(t, name)
			if err := os.Chmod(root, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(root, 0o700) }) //nolint:gosec // a directory the test removes
			w := doubt(usual(root), "permission denied")
			if !exists(root + "/" + content) {
				w.pull = []string{root, root + "/" + name}
			}
			return root, w
		},
	} {
		t.Run(title, func(t *testing.T) {
			p, s := newHostProc(t), store
			configured, w := setup(t, p, &s)
			config := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(config, []byte("root = \""+configured+"\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			got := s.Dirs(dataRoot, p, config)
			if !slices.Equal(got.Pull, w.pull) || !slices.Equal(got.Layers, w.layers) {
				t.Errorf("pull %q, want %q\nlayers %q, want %q", got.Pull, w.pull, got.Layers, w.layers)
			}
			if (got.Doubt != nil) != (w.doubt != "") || got.Doubt != nil && !strings.Contains(got.Doubt.Error(), w.doubt) {
				t.Errorf("doubt %v, want %q", got.Doubt, w.doubt)
			}
		})
	}
}

func write(t *testing.T, path string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
}
