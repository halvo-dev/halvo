package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/client"
)

// lookDocker is the part of the Docker API that a look at an image uses.
type lookDocker struct {
	mu         sync.Mutex
	containers map[string]string // name → value of the label halvo.role
	created    []map[string]any
	removed    []string
	gone       bool // the container disappears after its creation
	hang       bool // the create ends without an answer
	files      imageFiles
	archives   map[string]string // the archive of a path, instead of the right one
	deaf       map[string]bool   // a request for such a path ends without an answer
	kept       map[string]bool   // Docker cannot remove these containers
	onDelete   func()            // called when it cannot
	imageBody  string
}

func (d *lookDocker) roundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	status, body, header := http.StatusNotFound, `{"message":"no such thing"}`, http.Header{"Content-Type": {"application/json"}}
	path := r.URL.Path[strings.Index(r.URL.Path, "/v1.56")+len("/v1.56"):]
	name, op, _ := strings.Cut(strings.TrimPrefix(path, "/containers/"), "/")
	switch {
	case strings.HasPrefix(path, "/images/"):
		status, body = http.StatusOK, d.imageBody
	case path == "/containers/json":
		if !strings.Contains(r.URL.Query().Get("filters"), "halvo.role="+runtime.RoleLook) {
			return nil, errors.New("another filter")
		}
		list := []map[string]any{}
		for name, role := range d.containers {
			if role == runtime.RoleLook {
				list = append(list, map[string]any{"Id": name, "Names": []string{"/" + name}, "Labels": map[string]string{"halvo.role": role}})
			}
		}
		b, err := json.Marshal(list)
		if err != nil {
			return nil, err
		}
		status, body = http.StatusOK, string(b)
	case path == "/containers/create" && d.containers[r.URL.Query().Get("name")] != "":
		status, body = http.StatusConflict, `{"message":"the name is in use"}`
	case path == "/containers/create":
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		request["name"] = r.URL.Query().Get("name")
		d.created = append(d.created, request)
		if d.hang {
			return nil, context.DeadlineExceeded
		}
		status, body = http.StatusCreated, `{"Id":"look"}`
	case r.Method == http.MethodDelete && d.kept[name]:
		if status, body = http.StatusInternalServerError, `{"message":"unable to remove the filesystem"}`; d.onDelete != nil {
			d.onDelete()
		}
	case r.Method == http.MethodDelete:
		d.removed = append(d.removed, name+"?"+r.URL.RawQuery)
		delete(d.containers, name)
		status, body = http.StatusNoContent, ""
	case op == "archive" && d.deaf[r.URL.Query().Get("path")]:
		return nil, errors.New("connection reset")
	case op == "archive" && !d.gone:
		var stat string
		if status, body, stat = d.files.archive(r); stat != "" {
			header.Set("X-Docker-Container-Path-Stat", stat)
		}
		if other, ok := d.archives[r.URL.Query().Get("path")]; ok && r.Method == http.MethodGet {
			body = other
		}
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func lookRuntime(t *testing.T, d *lookDocker) *Runtime {
	t.Helper()
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(d.roundTrip)}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if d.imageBody == "" {
		d.imageBody = `{"Id":"sha256:abc","Config":{"Entrypoint":["/run.sh"],"Volumes":{"/data":{}}}}`
	}
	return &Runtime{client: c, config: Config{UID: 988, GID: 988, Policy: testPolicy(dockerSpec().GetImage()), LogMaxSize: "10m", LogMaxFile: 3}}
}

// The container through which a start looks at an image has no mount, no
// network, no volume of the image and nothing that could run, and it is no
// container of a server. It is removed when the look is over.
//
// Task: TASK-0558 AC-02
func TestAttackLookContainerTouchesNothing(t *testing.T) {
	d := &lookDocker{}
	r := lookRuntime(t, d)
	server, command := ids.New(ids.Server), ids.New(ids.Command)
	view, err := r.OpenImage(t.Context(), server, command, dockerSpec().GetImage())
	if err != nil || view.ID() != "sha256:abc" || len(d.created) != 0 {
		t.Fatalf("view %v, %v, created %d", view, err, len(d.created))
	}
	for range 2 {
		if _, err = view.Lstat(t.Context(), "/srv"); !errors.Is(err, fs.ErrNotExist) || len(d.created) != 1 {
			t.Fatalf("%v, created %d", err, len(d.created))
		}
	}
	got := d.created[0]
	host := got["HostConfig"].(map[string]any)
	if got["name"] != "halvo-"+server+"-look-"+command || got["Image"] != "sha256:abc" || fmt.Sprint(got["Entrypoint"]) != "[/halvo-never-started]" || got["User"] != "988:988" {
		t.Errorf("container %v", got)
	}
	if host["Mounts"] != nil || host["Binds"] != nil || host["NetworkMode"] != "none" || host["ReadonlyRootfs"] != true || fmt.Sprint(host["CapDrop"]) != "[ALL]" || !strings.Contains(fmt.Sprint(host["SecurityOpt"]), "no-new-privileges") {
		t.Errorf("host config %v", host)
	}
	// Without the tmpfs Docker would create a volume for the image's path.
	if tmpfs, _ := host["Tmpfs"].(map[string]any); len(tmpfs) != 1 || tmpfs["/data"] == nil {
		t.Errorf("tmpfs %v", host["Tmpfs"])
	}
	labels := got["Labels"].(map[string]any)
	if labels["halvo.server_id"] != nil || labels["halvo.task"] != "true" || labels["halvo.role"] != runtime.RoleLook || labels["halvo.command_id"] != command {
		t.Errorf("labels %v", labels)
	}
	if len(d.removed) != 0 {
		t.Fatalf("removed %v", d.removed)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	view.Close(ended) // also when the start was canceled
	if len(d.removed) != 1 || !strings.HasPrefix(d.removed[0], "look?") || !strings.Contains(d.removed[0], "force=1") || !strings.Contains(d.removed[0], "v=1") {
		t.Fatalf("removed %v", d.removed)
	}
}

// A symlink is what the image has: Docker names the end of the whole chain, and
// a mount can be in the middle of it. Of the archive with the target only the
// first header is read.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestLookAtImagePaths(t *testing.T) {
	d := &lookDocker{files: imageFiles{
		"/srv": "dir", "/file": "file", "/data": "> /home/container", "/rel": "> ../x//y/.", "/v": "> /home/container/esc", "/home/container/esc": "> /srv/x",
		"/long": "> /" + strings.Repeat("a", 4000), "/loop": "loop", "/self": "> self", "/empty": "> x", "/huge": "> x", "/cut": "> x", "/none": "> x", "/other": "> x",
	}, archives: map[string]string{
		"/empty": linkArchive("empty", ""),
		"/huge":  linkArchive("huge", "/"+strings.Repeat("a", maxLinkArchive)),
		"/cut":   linkArchive("cut", "/x")[:100],
		"/none":  "",
		"/other": "something else" + strings.Repeat("\x00", 2048),
	}}
	r := lookRuntime(t, d)
	view, err := r.OpenImage(t.Context(), ids.New(ids.Server), ids.New(ids.Command), dockerSpec().GetImage())
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]runtime.ImageEntry{
		"/srv": {Dir: true}, "/file": {}, "/data": {Link: "/home/container"}, "/rel": {Link: "../x//y/."}, "/v": {Link: "/home/container/esc"}, "/long": {Link: "/" + strings.Repeat("a", 4000)},
	} {
		if got, err := view.Lstat(t.Context(), path); err != nil || got != want {
			t.Errorf("%s: %+v %v", path, got, err)
		}
	}
	for path, want := range map[string]error{"/missing": fs.ErrNotExist, "/loop": runtime.ErrImagePath, "/self": runtime.ErrImagePath, "/empty": runtime.ErrImagePath} {
		if got, err := view.Lstat(t.Context(), path); !errors.Is(err, want) {
			t.Errorf("%s: %+v %v", path, got, err)
		}
	}
	// An archive that cannot be read says nothing about the path.
	for _, path := range []string{"/huge", "/cut", "/none", "/other"} {
		if got, err := view.Lstat(t.Context(), path); err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, runtime.ErrImagePath) {
			t.Errorf("%s: %+v %v", path, got, err)
		}
	}
	// Docker answers "not found" for a container that somebody removed as well.
	// That is no answer about the path.
	d.gone = true
	if _, err = view.Lstat(t.Context(), "/later"); err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, runtime.ErrImagePath) {
		t.Errorf("without the container: %v", err)
	}
}

// Every look removes the containers of earlier looks for the same server,
// whatever their command: a killed daemon leaves one behind, and Docker can
// complete a creation after it was canceled. One that Docker creates without an
// answer is removed at once.
//
// Task: TASK-0558 AC-02
func TestLookContainerLeftBehind(t *testing.T) {
	server, command := ids.New(ids.Server), ids.New(ids.Command)
	name := func(server, command string) string { return "halvo-" + server + "-look-" + command }
	d := &lookDocker{containers: map[string]string{
		name(server, command):                   runtime.RoleLook,
		name(server, ids.New(ids.Command)):      runtime.RoleLook,
		name(ids.New(ids.Server), command):      runtime.RoleLook,
		"halvo-" + server + "-look-by-somebody": runtime.RoleLook,
	}}
	r := lookRuntime(t, d)
	view, err := r.OpenImage(t.Context(), server, command, dockerSpec().GetImage())
	if err != nil || len(d.removed) != 2 || len(d.containers) != 2 {
		t.Fatalf("%v, removed %v, left %v", err, d.removed, d.containers)
	}
	for left := range d.containers {
		if strings.HasPrefix(left, "halvo-"+server) && lookName(left) {
			t.Errorf("%s is left", left)
		}
	}
	d.hang, d.removed = true, nil
	if _, err = view.Lstat(t.Context(), "/srv"); err == nil || errors.Is(err, fs.ErrNotExist) || len(d.removed) != 1 || !strings.HasPrefix(d.removed[0], name(server, command)) {
		t.Fatalf("%v, removed %v", err, d.removed)
	}
	// Somebody else's container under the name is not touched.
	d = &lookDocker{containers: map[string]string{name(server, command): "other"}}
	if view, err = lookRuntime(t, d).OpenImage(t.Context(), server, command, dockerSpec().GetImage()); err != nil {
		t.Fatal(err)
	}
	if _, err = view.Lstat(t.Context(), "/srv"); err == nil || errors.Is(err, fs.ErrNotExist) || len(d.removed) != 0 || len(d.created) != 0 {
		t.Fatalf("%v, removed %v, created %d", err, d.removed, len(d.created))
	}
}

// A container of an earlier look that Docker cannot remove does not keep the
// server from starting: its name belongs to another command. One with the name
// of this look is in its way.
//
// Task: TASK-0558 AC-02
func TestLookContainerThatStays(t *testing.T) {
	server, command := ids.New(ids.Server), ids.New(ids.Command)
	name := func(command string) string { return "halvo-" + server + "-look-" + command }
	stays, goes := name(ids.New(ids.Command)), name(ids.New(ids.Command))
	d := &lookDocker{containers: map[string]string{stays: runtime.RoleLook, goes: runtime.RoleLook}, kept: map[string]bool{stays: true}, files: imageFiles{"/srv": "dir"}}
	var view runtime.ImageView
	log := logOf(t, func() {
		var err error
		if view, err = lookRuntime(t, d).OpenImage(t.Context(), server, command, dockerSpec().GetImage()); err != nil {
			t.Fatal(err)
		}
	})
	if got, err := view.Lstat(t.Context(), "/srv"); err != nil || !got.Dir {
		t.Errorf("%+v %v", got, err)
	}
	if d.containers[goes] != "" || d.containers[stays] == "" || !strings.Contains(log, "container_id="+stays) || !strings.Contains(log, "unable to remove") || strings.Contains(log, goes) {
		t.Errorf("left %v, log %s", d.containers, log)
	}
	d = &lookDocker{containers: map[string]string{name(command): runtime.RoleLook}, kept: map[string]bool{name(command): true}}
	view, err := lookRuntime(t, d).OpenImage(t.Context(), server, command, dockerSpec().GetImage())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := view.Lstat(t.Context(), "/srv"); err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, runtime.ErrImagePath) {
		t.Errorf("the name is taken: %+v %v", got, err)
	}
	ended, cancel := context.WithCancel(t.Context())
	d = &lookDocker{containers: map[string]string{stays: runtime.RoleLook}, kept: map[string]bool{stays: true}, onDelete: cancel}
	if view, err := lookRuntime(t, d).OpenImage(ended, server, command, dockerSpec().GetImage()); !errors.Is(err, context.Canceled) {
		t.Errorf("opened %v after the end of the command: %v", view, err)
	}
}

// What was found in an image is known until the daemon ends, also that a path
// cannot be looked up: a symlink that leads to itself costs one container, not
// one at every start. An error that is no answer about the path is asked again,
// and the memory has a bound.
//
// Task: TASK-0558 AC-02
func TestLookedUpPathsAreKept(t *testing.T) {
	d := &lookDocker{files: imageFiles{"/srv": "dir", "/loop": "loop"}, deaf: map[string]bool{"/later": true}}
	r := lookRuntime(t, d)
	look := func(want int, paths ...string) {
		t.Helper()
		view, err := r.OpenImage(t.Context(), ids.New(ids.Server), ids.New(ids.Command), dockerSpec().GetImage())
		if err != nil {
			t.Fatal(err)
		}
		defer view.Close(t.Context())
		for _, path := range paths {
			entry, err := view.Lstat(t.Context(), path)
			if entry.Dir != (path == "/srv") || errors.Is(err, fs.ErrNotExist) != (path == "/none") || errors.Is(err, runtime.ErrImagePath) != (path == "/loop") || (err == nil) != (path == "/srv") {
				t.Errorf("%s: %+v %v", path, entry, err)
			}
		}
		if len(d.created) != want {
			t.Errorf("after %q: %d containers, want %d", paths, len(d.created), want)
		}
	}
	look(1, "/srv", "/none")
	look(1, "/none", "/srv")
	look(2, "/srv", "/loop")
	look(2, "/loop")
	look(3, "/loop", "/later")
	look(4, "/later")
	d.imageBody = strings.Replace(d.imageBody, "sha256:abc", "sha256:def", 1)
	look(5, "/srv")

	var l lookedUp
	for i := range 3 * maxLookedPaths {
		l.add("a", fmt.Sprint("/", i), runtime.ImageEntry{Dir: true}, nil)
		l.add(fmt.Sprint(i), "/", runtime.ImageEntry{}, fs.ErrNotExist)
		if _, known, err := l.entry(fmt.Sprint(i), "/"); !known || !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%d: known %v, %v", i, known, err)
		}
		if len(l.images) > maxLookedImages || len(l.images["a"]) > maxLookedPaths {
			t.Fatalf("%d images, %d paths", len(l.images), len(l.images["a"]))
		}
	}
	for i := range 3 * maxLookedPaths {
		if l.add("a", fmt.Sprint("/", i), runtime.ImageEntry{Dir: true}, nil); len(l.images["a"]) > maxLookedPaths {
			t.Fatalf("%d paths", len(l.images["a"]))
		}
	}
}

// Task: TASK-0558 AC-02
func TestLookRefusals(t *testing.T) {
	server, command := ids.New(ids.Server), ids.New(ids.Command)
	d := &lookDocker{}
	r := lookRuntime(t, d)
	for _, call := range [][3]string{{"../x", command, dockerSpec().GetImage()}, {server, "x", dockerSpec().GetImage()}, {server, command, "docker.io/library/other:1"}} {
		if _, err := r.OpenImage(t.Context(), call[0], call[1], call[2]); err == nil {
			t.Errorf("%v opened", call)
		}
	}
	d.imageBody = `{"Id":"sha256:abc","Config":{"Labels":{"halvo.server_id":"x"}}}`
	if _, err := r.OpenImage(t.Context(), server, command, dockerSpec().GetImage()); runtime.Code(err) != "image_not_allowed" {
		t.Errorf("reserved label: %v", err)
	}
	if len(d.created) != 0 {
		t.Errorf("created %v", d.created)
	}
	for name, want := range map[string]bool{"halvo-" + server + "-look-" + command: true, "halvo-" + server + "-look-": false, "halvo-" + server: false, "halvo-" + server + "-install-" + command: false, server + "-look-" + command: false} {
		if lookName(name) != want {
			t.Errorf("lookName(%q) = %v", name, !want)
		}
	}
}

// The container is created only from the image in which the targets were looked
// up. A reference can name another one by then.
//
// Task: TASK-0558 AC-02
func TestAttackCreateRefusesAnotherImage(t *testing.T) {
	s := dockerSpec()
	launch := runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32}
	r, d := recorder(t, s)
	launch.ImageID = "sha256:other"
	if _, err := r.Create(t.Context(), s, launch); runtime.Code(err) != "runtime_failed" || len(d.creates) != 0 {
		t.Fatalf("%v, creates %d", err, len(d.creates))
	}
	launch.ImageID = "sha256:abc"
	if _, err := r.Create(t.Context(), s, launch); err != nil || len(d.creates) != 1 {
		t.Fatalf("%v, creates %d", err, len(d.creates))
	}
}

// Task: TASK-0558 AC-02
func TestListTasksHasTheLookContainers(t *testing.T) {
	name := "halvo-" + ids.New(ids.Server) + "-look-" + ids.New(ids.Command)
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(func(r *http.Request) (*http.Response, error) {
		body := fmt.Sprintf(`[{"Id":"a","Names":["/%s"],"Labels":{"halvo.task":"true","halvo.role":"look"}},{"Id":"b","Names":["/other"],"Labels":{"halvo.task":"true"}}]`, name)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	tasks, err := (&Runtime{client: c}).ListTasks(t.Context())
	if err != nil || !slices.ContainsFunc(tasks, func(s runtime.TaskState) bool { return s.Name == name }) || len(tasks) != 1 {
		t.Fatalf("%+v %v", tasks, err)
	}
}
