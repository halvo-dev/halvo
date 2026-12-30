package docker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/cgroup"
	"github.com/moby/moby/client"
)

// answers is a Docker that gives one answer after the other, by request: a
// status and a body, or an error of the client. The last one stays.
type answers struct {
	steps map[string][]reply
	calls []string
}

type reply struct {
	status int
	body   string
	err    error
}

func (a *answers) roundTrip(r *http.Request) (*http.Response, error) {
	_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/") // without the API version
	kind := path
	switch {
	case strings.HasPrefix(path, "images/"):
		kind = "image"
	case strings.HasSuffix(path, "/json"):
		kind = "inspect"
	case strings.HasSuffix(path, "/start"):
		kind = "start"
	}
	a.calls = append(a.calls, kind)
	steps := a.steps[kind]
	if len(steps) == 0 {
		return nil, errors.New("unexpected request " + r.Method + " " + path)
	}
	if len(steps) > 1 {
		a.steps[kind] = steps[1:]
	}
	if steps[0].err != nil {
		return nil, steps[0].err
	}
	return &http.Response{StatusCode: steps[0].status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(steps[0].body)), Request: r}, nil
}

func answeringRuntime(t *testing.T, a *answers) *Runtime {
	t.Helper()
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(a.roundTrip)}))
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{client: c, config: Config{Policy: testPolicy(testInstaller)}, sealCgroup: (&sealed{}).seal, sealLeft: make(chan struct{}, 1)}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// Docker takes the name of a container first and has the container only when it
// is done, so a second create is refused meanwhile. That refusal, and a state
// that Docker does not give, say that the caller has to look again. An answer to
// the create itself is final.
//
// Task: TASK-0759 AC-01, AC-02
func TestCreateTaskDuringAnEarlierCreate(t *testing.T) {
	missing := reply{status: http.StatusNotFound, body: `{"message":"No such container"}`}
	exists := reply{status: http.StatusOK, body: `{"Id":"first","Created":"2026-12-29T20:42:38Z","State":{"Status":"created"},"Config":{"Labels":{"halvo.task":"true"}}}`}
	image := []reply{{status: http.StatusOK, body: `{"Id":"sha256:abc","Config":{}}`}}
	inUse := []reply{{status: http.StatusConflict, body: `{"message":"Conflict. The container name is already in use"}`}}
	silent := reply{err: context.DeadlineExceeded}
	for name, c := range map[string]struct {
		steps      map[string][]reply
		id         string
		unanswered bool
		calls      []string
	}{
		"not done yet":           {map[string][]reply{"inspect": {missing}, "image": image, "containers/create": inUse}, "", true, []string{"inspect", "image", "containers/create", "inspect"}},
		"done meanwhile":         {map[string][]reply{"inspect": {missing, exists}, "image": image, "containers/create": inUse}, "first", false, []string{"inspect", "image", "containers/create", "inspect"}},
		"silent about it":        {map[string][]reply{"inspect": {silent}}, "", true, []string{"inspect"}},
		"silent after the clash": {map[string][]reply{"inspect": {missing, silent}, "image": image, "containers/create": inUse}, "", true, []string{"inspect", "image", "containers/create", "inspect"}},
		"silent about the image": {map[string][]reply{"inspect": {missing}, "image": {silent}}, "", true, []string{"inspect", "image"}},
		"no answer":              {map[string][]reply{"inspect": {missing}, "image": image, "containers/create": {silent}}, "", true, []string{"inspect", "image", "containers/create"}},
		"refused":                {map[string][]reply{"inspect": {missing}, "image": image, "containers/create": {{status: http.StatusInternalServerError, body: `{"message":"no space left"}`}}}, "", false, []string{"inspect", "image", "containers/create"}},
	} {
		t.Run(name, func(t *testing.T) {
			a := &answers{steps: c.steps}
			id, err := answeringRuntime(t, a).CreateTask(t.Context(), installerRequest(daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY))
			if id != c.id || (err == nil) != (c.id != "") || runtime.Unanswered(err) != c.unanswered {
				t.Fatalf("%q, %v", id, err)
			}
			if !slices.Equal(a.calls, c.calls) {
				t.Fatalf("calls %q", a.calls)
			}
		})
	}
}

// A state that Docker does not give in time is not the absence of the container,
// and not its presence either: it has no ID.
//
// Task: TASK-0759 AC-03
func TestInspectTaskWithoutAnAnswer(t *testing.T) {
	r := answeringRuntime(t, &answers{steps: map[string][]reply{"inspect": {{err: context.DeadlineExceeded}}}})
	if st, err := r.InspectTask(t.Context(), "halvo-x"); err != nil || st == nil || st.ID != "" || st.Status != runtime.TaskUnknown {
		t.Fatalf("%+v, %v", st, err)
	}
}

// A start that failed after Docker has started the container is no request
// without an answer, whatever time limit ended it: the container is removed, or
// has to be.
//
// Task: TASK-0759 AC-02
func TestStartThatFailedIsFinal(t *testing.T) {
	started := reply{status: http.StatusNoContent}
	running := reply{status: http.StatusOK, body: `{"Id":"a","State":{"Running":true,"Pid":41}}`}
	inUse := reply{status: http.StatusInternalServerError, body: `{"message":"driver failed: address already in use"}`}
	removed, silent := reply{status: http.StatusNoContent}, reply{err: context.DeadlineExceeded}
	for name, c := range map[string]struct {
		start, remove reply
		want          error
	}{
		"cgroup occupied":              {started, removed, cgroup.ErrOccupied},
		"cgroup occupied, not removed": {started, silent, cgroup.ErrOccupied},
		"port in use, not removed":     {inUse, silent, runtime.Failure("allocation_in_use")},
	} {
		t.Run(name, func(t *testing.T) {
			a := &answers{steps: map[string][]reply{"start": {c.start}, "inspect": {running}, "containers/a": {c.remove}}}
			r := answeringRuntime(t, a)
			// package cgroup gives up at its time limit like this
			r.sealCgroup = (&sealed{err: func(string) error { return errors.Join(cgroup.ErrOccupied, context.DeadlineExceeded) }}).seal
			err := r.StartTask(t.Context(), "a")
			if !errors.Is(err, c.want) || !errors.Is(err, context.DeadlineExceeded) || runtime.Unanswered(err) {
				t.Fatalf("%v", err)
			}
			if a.calls[len(a.calls)-1] != "containers/a" {
				t.Fatalf("calls %q", a.calls)
			}
		})
	}
}

// A container that Docker started without an answer gets what a start does for
// its cgroup, at once. Only if Docker does not say enough about the container,
// this is left to the next round.
//
// Task: TASK-0759 AC-01, AC-02
func TestSealTask(t *testing.T) {
	running := reply{status: http.StatusOK, body: `{"Id":"a","State":{"Running":true,"Pid":41}}`}
	occupied := errors.Join(cgroup.ErrOccupied, context.DeadlineExceeded)
	for name, c := range map[string]struct {
		inspect    reply
		seal, want error
		calls      []string
		sealed     []string
		left       bool
	}{
		"sealed":    {running, nil, nil, []string{"inspect"}, []string{"a:41"}, false},
		"occupied":  {running, occupied, cgroup.ErrOccupied, []string{"inspect", "containers/a"}, []string{"a:41"}, false},
		"no answer": {reply{err: context.DeadlineExceeded}, nil, nil, []string{"inspect"}, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			captureLog(t)
			a := &answers{steps: map[string][]reply{"inspect": {c.inspect}, "containers/a": {{status: http.StatusNoContent}}}}
			r, seal := answeringRuntime(t, a), &sealed{err: func(string) error { return c.seal }}
			r.sealCgroup = seal.seal
			if err := r.SealTask(t.Context(), "a"); !errors.Is(err, c.want) || runtime.Unanswered(err) {
				t.Fatal(err)
			}
			if !slices.Equal(a.calls, c.calls) || !slices.Equal(seal.calls, c.sealed) || sealLeft(r) != c.left {
				t.Fatalf("calls %q, sealed %q", a.calls, seal.calls)
			}
		})
	}
}

// A container that Docker starts after the caller has gone has its cgroup as
// Docker made it, so the start asks for another round.
//
// Task: TASK-0759 AC-01
func TestUnansweredStartAsksForTheCgroup(t *testing.T) {
	for name, c := range map[string]struct {
		start reply
		left  bool
	}{
		"no answer": {reply{err: context.DeadlineExceeded}, true},
		"refused":   {reply{status: http.StatusInternalServerError, body: `{"message":"OCI runtime create failed"}`}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := answeringRuntime(t, &answers{steps: map[string][]reply{"start": {c.start}}})
			if err := r.StartTask(t.Context(), "a"); err == nil || runtime.Unanswered(err) != c.left {
				t.Fatal(err)
			}
			if sealLeft(r) != c.left {
				t.Fatalf("another round: %v", !c.left)
			}
		})
	}
}
