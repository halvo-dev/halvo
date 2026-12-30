package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

// fakeRootless records what the runtime asks for.
type fakeRootless struct {
	calls []string
	used  []string // what the last Sweep left
	err   error
	// engine is the address of Docker; refused is the answer of Dial.
	engine  string
	refused error
}

func (f *fakeRootless) Dial(ctx context.Context) (net.Conn, error) {
	f.calls = append(f.calls, "dial")
	if f.refused != nil {
		return nil, f.refused
	}
	return new(net.Dialer).DialContext(ctx, "tcp", f.engine)
}

func (f *fakeRootless) Stage(sources []string) ([]string, func(), error) {
	f.calls = append(f.calls, "stage "+strings.Join(sources, " "))
	if f.err != nil {
		return nil, nil, f.err
	}
	var paths []string
	for _, s := range sources {
		paths = append(paths, "/staged"+s)
	}
	return paths, func() { f.calls = append(f.calls, "done") }, nil
}

func (f *fakeRootless) Restore(paths []string) (func(), error) {
	f.calls = append(f.calls, "restore "+strings.Join(paths, " "))
	return func() { f.calls = append(f.calls, "done") }, f.err
}

func (f *fakeRootless) Source(path string) (string, error) {
	if source, ok := strings.CutPrefix(path, "/staged"); ok {
		return source, nil
	}
	return "", errors.New("not staged")
}

func (f *fakeRootless) Sweep(inUse func() ([]string, error)) error {
	var err error
	f.used, err = inUse()
	f.calls = append(f.calls, "sweep")
	return err
}

func (f *fakeRootless) Lend(_ context.Context, pid int, id string, fn func() error) error {
	f.calls = append(f.calls, fmt.Sprintf("lend %d %s", pid, id))
	defer func() { f.calls = append(f.calls, "seal") }()
	return fn()
}

// A rootless Docker gets the staged paths instead of the private ones, again
// before every start; what no container mounts any more goes away, and a change
// of the limits happens while the cgroup is lent.
//
// Task: TASK-0585 AC-01
func TestRootlessRuntime(t *testing.T) {
	const image = "ghcr.io/halvo/test:1"
	id := strings.Repeat("c", 64)
	rootless := &fakeRootless{}
	var mounts []string
	pid := 0
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Api-Version", "1.52")
		switch path := req.URL.Path; {
		case strings.HasSuffix(path, "/_ping"):
		case strings.HasSuffix(path, "/info"):
			_, _ = fmt.Fprint(w, `{"CgroupVersion":"2"}`)
		case strings.Contains(path, "/images/"):
			_, _ = fmt.Fprint(w, `{"Id":"sha256:abc"}`)
		case strings.HasSuffix(path, "/containers/create"):
			var body struct {
				HostConfig struct{ Mounts []struct{ Source string } }
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			rootless.calls = append(rootless.calls, "create")
			for _, m := range body.HostConfig.Mounts {
				mounts = append(mounts, m.Source)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"Id":%q}`, id)
		case strings.HasSuffix(path, "/containers/"+id+"/json"):
			_, _ = fmt.Fprintf(w, `{"Id":%q,"Config":{"Labels":{"halvo.task":"true"}},"State":{"Pid":%d,"Running":%t},"HostConfig":{"Mounts":[{"Type":"bind","Source":"/staged/srv/a","Target":"/mnt/server"},{"Type":"tmpfs","Target":"/tmp"}]}}`, id, pid, pid != 0)
		case strings.HasSuffix(path, "/containers/json"):
			_, _ = fmt.Fprint(w, `[{"Id":"x","Mounts":[{"Type":"bind","Source":"/staged/srv/b"}]}]`)
		case strings.HasSuffix(path, "/start"), strings.HasSuffix(path, "/update"):
			rootless.calls = append(rootless.calls, path[strings.LastIndex(path, "/")+1:])
			if strings.HasSuffix(path, "/update") {
				_, _ = fmt.Fprint(w, `{}`)
			} else {
				w.WriteHeader(http.StatusNoContent)
			}
		case req.Method == http.MethodDelete:
			rootless.calls = append(rootless.calls, "remove")
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(path, "/version"):
			_, _ = fmt.Fprint(w, `{"Components":[{"Name":"Engine","Version":"29.8.2"},{"Name":"rootlesskit","Version":"3.0.2"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"not found"}`)
		}
	}))
	t.Cleanup(engine.Close)
	rootless.engine = engine.Listener.Addr().String()
	t.Setenv("DOCKER_HOST", "tcp://192.0.2.1:1") // Config.Host goes first
	r, err := New(t.Context(), Config{Host: "tcp://" + engine.Listener.Addr().String(), Rootless: rootless, UID: 988, GID: 988, Policy: testPolicy(image), LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	calls := func(name string, want ...string) {
		t.Helper()
		if !slices.Equal(rootless.calls, want) {
			t.Errorf("%s: %q, want %q", name, rootless.calls, want)
		}
		rootless.calls = nil
	}

	task := runtime.TaskRequest{Name: "halvo-" + ids.New(ids.Server) + "-install-" + ids.New(ids.Command), Image: image, Cmd: []string{"true"}, User: "988:988", ReadonlyRootfs: true, MemoryBytes: 1 << 20, Pids: 1, CPUPercent: 100, Mounts: []runtime.Mount{{Source: "/srv/a", Target: "/mnt/server"}, {Source: "/srv/s", Target: "/mnt/install/script", ReadOnly: true}}}
	if got, err := r.CreateTask(t.Context(), task); err != nil || got != id || !slices.Equal(mounts, []string{"/staged/srv/a", "/staged/srv/s"}) {
		t.Fatalf("%q, %v, %q", got, err, mounts)
	}
	calls("create", "stage /srv/a /srv/s", "create", "done")

	if done, err := r.restage(t.Context(), id); err != nil {
		t.Fatal(err)
	} else {
		done()
	}
	calls("restage", "restore /staged/srv/a", "done")

	// S-15: every start has a connection of its own to a Docker whose firewall
	// was checked, and without one Docker is not asked.
	r.sealCgroup = func(context.Context, int, string) error { return nil }
	for range 2 {
		if err := r.StartTask(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		calls("start", "restore /staged/srv/a", "dial", "start", "done")
	}
	rootless.refused = runtime.Failure("network_unavailable")
	if err := r.StartTask(t.Context(), id); runtime.Code(err) != "network_unavailable" {
		t.Errorf("a start without the firewall: %v", err)
	}
	calls("start without the firewall", "restore /staged/srv/a", "dial", "done")

	if err := r.RemoveTask(t.Context(), id); err != nil || !slices.Equal(rootless.used, []string{"/staged/srv/b"}) {
		t.Errorf("%v, %q", err, rootless.used)
	}
	calls("remove", "remove", "sweep")

	if err := r.Update(t.Context(), id, runtime.Resources{MemoryBytes: 1 << 20}, false); err != nil {
		t.Fatal(err)
	}
	calls("update of a stopped container", "update")
	pid = 4711
	if err := r.Update(t.Context(), id, runtime.Resources{MemoryBytes: 1 << 20}, false); err != nil {
		t.Fatal(err)
	}
	calls("update", "lend 4711 "+id, "update", "seal")

	if version, err := r.Component(t.Context(), "rootlesskit"); err != nil || version != "3.0.2" {
		t.Errorf("%q, %v", version, err)
	}
	if version, err := r.Component(t.Context(), "pasta"); err != nil || version != "" {
		t.Errorf("%q, %v", version, err)
	}

	// Without the mounts there is no container and no start.
	rootless.err = errors.New("no mount")
	if _, err := r.CreateTask(t.Context(), task); !errors.Is(err, rootless.err) {
		t.Errorf("CreateTask = %v", err)
	}
	if err := r.Start(t.Context(), id); !errors.Is(err, rootless.err) {
		t.Errorf("Start = %v", err)
	}
	calls("failure", "stage /srv/a /srv/s", "restore /staged/srv/a")
}
