package docker

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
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

// A Docker that is too slow for this question can answer the next one.
//
// Task: TASK-0759 AC-01
func TestImageStoreWithoutAnAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		info       reply
		unanswered bool
	}{
		"too slow": {reply{err: context.DeadlineExceeded}, true},
		"refused":  {reply{status: http.StatusInternalServerError, body: `{"message":"no"}`}, false},
	} {
		if _, err := answeringRuntime(t, &answers{steps: map[string][]reply{"info": {c.info}}}).ImageStore(t.Context()); err == nil || runtime.Unanswered(err) != c.unanswered {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// hostProc is the /proc of a host with several processes, and the unix sockets on
// which they listen.
type hostProc struct {
	fs.FS
	dir       string
	listeners map[string]int
	// moved: a process sees another mount under the path of an open file.
	moved map[string]string
	// denied is a directory that only root may read.
	denied string
	// opened are the directories that were read.
	opened []string
}

func (p *hostProc) Open(name string) (fs.File, error) {
	p.opened = append(p.opened, name)
	if name == p.denied {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return p.FS.Open(name)
}

func (p *hostProc) Stat(name string) (fs.FileInfo, error)  { return fs.Stat(p.FS, name) }
func (p *hostProc) Lstat(name string) (fs.FileInfo, error) { return fs.Lstat(p.FS, name) }

func (p *hostProc) ReadLink(name string) (string, error) {
	target, err := fs.ReadLink(p.FS, name)
	if to := p.moved[target]; to != "" {
		return to, err
	}
	return target, err
}

func (p *hostProc) listener(_ context.Context, socket string) (int, error) {
	if pid := p.listeners[socket]; pid != 0 {
		return pid, nil
	}
	return 0, errors.New("nobody listens")
}

// run starts a process that listens on socket, if it is not empty, and has files
// open.
func (p *hostProc) run(t *testing.T, pid int, comm, socket string, files ...string) {
	t.Helper()
	proc := filepath.Join(p.dir, strconv.Itoa(pid))
	if err := errors.Join(os.MkdirAll(filepath.Join(proc, "fd"), 0o700), os.WriteFile(filepath.Join(proc, "comm"), []byte(comm+"\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	for i, target := range append([]string{"socket:[7]", "/dev/null", "/gone/metadata.db (deleted)", "/gone/metadata.db"}, files...) {
		if err := os.Symlink(target, filepath.Join(proc, "fd", strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	if socket != "" {
		p.listeners[socket] = pid
	}
}

func newHostProc(t *testing.T) *hostProc {
	dir := t.TempDir()
	return &hostProc{FS: os.DirFS(dir), dir: dir, listeners: map[string]int{}}
}

// D33: the directories of the images are the ones that the containerd of Docker
// has open, whatever its configuration, its flags or an old directory say.
// Everything else is a guess and says so.
//
// Task: TASK-0642 AC-01
func TestImageStoreDirs(t *testing.T) {
	const (
		socket  = "/run/containerd/containerd.sock"
		name    = "io.containerd.snapshotter.v1.overlayfs"
		native  = "io.containerd.snapshotter.v1.native"
		content = "io.containerd.content.v1.content"
	)
	dataRoot := t.TempDir()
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
		// Dockerd from 29 on runs it in its own process, if the system has none.
		"in dockerd, next to the one of the system": func(t *testing.T, p *hostProc, s *ImageStore) (string, want) {
			system, own, volumes := tree(t, name+"!"), tree(t, name+"!"), dataRoot+"/volumes/metadata.db"
			write(t, volumes)
			p.run(t, 20, "containerd", socket, system+containerdMetadata, system+"/"+name+"/metadata.db")
			s.Socket = "/var/run/docker/containerd/containerd.sock"
			p.run(t, 21, "dockerd", s.Socket, volumes, own+containerdMetadata, own+"/"+name+"/metadata.db")
			return system, usual(own)
		},
		"in dockerd, not used since the start": func(t *testing.T, p *hostProc, s *ImageStore) (string, want) {
			system, own, volumes := tree(t, name+"!"), tree(t, name+"!"), dataRoot+"/volumes/metadata.db"
			write(t, volumes)
			s.Socket = "/var/run/docker/containerd/containerd.sock"
			p.run(t, 21, "dockerd", s.Socket, volumes, own+containerdMetadata)
			return system, usual(own)
		},
		// Anybody can take the name, also in a container.
		"next to others that call themselves containerd": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root, other := tree(t, name+"!"), tree(t, name+"!")
			for pid := range 10 {
				p.run(t, 10+pid, "containerd", "", other+containerdMetadata, other+"/"+name+"/metadata.db")
			}
			p.run(t, 20, "containerd", socket, root+containerdMetadata, root+"/"+name+"/metadata.db")
			return other, usual(root)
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
			return root, usual(root)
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
			return root, doubt(usual(root), "containerd on "+socket+": nobody listens")
		},
		"without root": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, name+"!")
			p.run(t, 20, "containerd", socket, root+containerdMetadata, root+"/"+name+"/metadata.db")
			p.denied = "20/fd"
			return root, doubt(usual(root), "permission denied")
		},
		"a process that has ended": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, name+"!")
			p.listeners[socket] = 20
			return root, doubt(usual(root), "process 20: open 20/fd: no such file")
		},
		"another process on the socket": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, name+"!")
			p.run(t, 19, "containerd", "", root+containerdMetadata, root+"/"+name+"/metadata.db")
			p.run(t, 20, "proxy", socket)
			return root, doubt(usual(root), "no directory that can be seen here")
		},
		"other mounts": func(t *testing.T, p *hostProc, _ *ImageStore) (string, want) {
			root, here := tree(t, name+"!"), tree(t, name+"!")
			p.run(t, 20, "containerd", socket, root+containerdMetadata, root+"/"+name+"/metadata.db")
			p.moved = map[string]string{root + containerdMetadata: here + containerdMetadata, root + "/" + name + "/metadata.db": here + "/" + name + "/metadata.db"}
			return here, doubt(usual(here), "no directory that can be seen here")
		},
		"no containerd and a configuration that is wrong": func(t *testing.T, _ *hostProc, _ *ImageStore) (string, want) {
			return tree(t, native), guess("nobody listens")
		},
		"no containerd and a directory only for root": func(t *testing.T, _ *hostProc, _ *ImageStore) (string, want) {
			root := tree(t, name)
			if err := os.Chmod(root, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(root, 0o700) }) //nolint:gosec // a directory the test removes
			w := doubt(usual(root), "nobody listens")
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
			got := s.Dirs(t.Context(), dataRoot, Host{Proc: p, ContainerdConfig: config, Listener: p.listener})
			if !slices.Equal(got.Pull, w.pull) || !slices.Equal(got.Layers, w.layers) {
				t.Errorf("pull %q, want %q\nlayers %q, want %q", got.Pull, w.pull, got.Layers, w.layers)
			}
			if (got.Doubt != nil) != (w.doubt != "") || got.Doubt != nil && !strings.Contains(got.Doubt.Error(), w.doubt) {
				t.Errorf("doubt %v, want %q", got.Doubt, w.doubt)
			}
			// S-07: no process counts but the one on the socket.
			if other := slices.DeleteFunc(p.opened, func(name string) bool { return name == strconv.Itoa(p.listeners[s.Socket])+"/fd" }); len(other) != 0 {
				t.Errorf("read %q as well", other)
			}
		})
	}
}

// endlessProc is a /proc whose processes have more open files than anybody can
// read.
type endlessProc struct {
	// reads are the files that were looked at; the last one calls end.
	reads, last int
	end         func()
}

type endlessDir struct {
	fs.File
	next int
}

func (d *endlessDir) Close() error { return nil }

func (d *endlessDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 {
		return nil, errors.New("reads the whole directory at once")
	}
	out := make([]fs.DirEntry, n)
	for i := range out {
		out[i] = endlessEntry(d.next)
		d.next++
	}
	return out, nil
}

type endlessEntry int

func (e endlessEntry) Name() string               { return strconv.Itoa(int(e)) }
func (e endlessEntry) IsDir() bool                { return false }
func (e endlessEntry) Type() fs.FileMode          { return fs.ModeSymlink }
func (e endlessEntry) Info() (fs.FileInfo, error) { return nil, fs.ErrInvalid }

func (p *endlessProc) Open(string) (fs.File, error)      { return &endlessDir{}, nil }
func (p *endlessProc) Lstat(string) (fs.FileInfo, error) { return nil, fs.ErrInvalid }
func (p *endlessProc) Stat(string) (fs.FileInfo, error)  { return nil, fs.ErrInvalid }
func (p *endlessProc) ReadLink(string) (string, error) {
	if p.reads++; p.reads == p.last {
		p.end()
	}
	return "/dev/null", nil
}

// S-07: however many files a process has open, the daemon looks at a bounded
// number of them, and at none any more when nobody waits for the answer.
//
// Task: TASK-0642 AC-01
func TestAttackImageStoreWithEndlessFiles(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled, cancelNow := context.WithCancel(t.Context())
	cancelNow()
	store := ImageStore{Driver: "halvo-test-none", Containerd: true, Socket: "/s"}
	// The guess depends on the host: its /var/lib/containerd, if there is one.
	guess := store.Dirs(t.Context(), "/data-root", Host{ContainerdConfig: "/none", Listener: func(context.Context, string) (int, error) { return 0, errors.New("nobody listens") }})
	for name, c := range map[string]struct {
		ctx         context.Context
		last, reads int
		doubt       string
	}{
		"all":       {t.Context(), 0, maxOpenFiles, "more than 65536 open files"},
		"ends":      {ctx, 1000, 1000, "context canceled"},
		"has ended": {canceled, 0, 0, "context canceled"},
	} {
		proc := &endlessProc{last: c.last, end: cancel}
		host := Host{Proc: proc, ContainerdConfig: "/none", Listener: func(context.Context, string) (int, error) { return 20, nil }}
		got := store.Dirs(c.ctx, "/data-root", host)
		if proc.reads != c.reads || got.Doubt == nil || !strings.Contains(got.Doubt.Error(), c.doubt) || len(got.Pull) == 0 || !slices.Equal(got.Pull, guess.Pull) {
			t.Errorf("%s: %d files read, %+v", name, proc.reads, got)
		}
	}
}

func write(t *testing.T, path string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
}
