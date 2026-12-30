package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/cgroup"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

// dockerCall is what Docker does with one create or start.
type dockerCall struct {
	takes time.Duration // how long Docker holds the container
	err   error         // the answer
	lost  bool          // Docker does not do it, and gives no answer
	gone  bool          // the container is gone afterwards, and there is no answer
}

// slowTasks is a Docker that takes its time. A caller that does not wait gets
// what the client reports then, and Docker goes on without it. As long as Docker
// holds a container, nobody gets an answer about it.
type slowTasks struct {
	*fakeTasks
	mu    sync.Mutex
	calls map[string][]dockerCall // the next ones, by "create installer", "start fixup" and so on
	asked map[string]int          // the calls that reached Docker
	held  map[string]chan struct{}
	end   chan struct{} // the end of Docker itself
	// refused are the containers that Docker does not remove.
	refused []string
	// removals and creates count the requests, also those without an effect.
	removals, creates int
	silence           chan struct{} // while it is open, Docker answers nothing
}

// silent has Docker answer nothing until end is called.
func (s *slowTasks) silent() (end func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	silence := make(chan struct{})
	s.silence = silence
	return func() { close(silence) }
}

func (s *slowTasks) heard(ctx context.Context) error {
	s.mu.Lock()
	silence := s.silence
	s.mu.Unlock()
	if silence == nil {
		return nil
	}
	select {
	case <-silence:
		return nil
	case <-ctx.Done():
		return noAnswer(ctx)
	}
}

func roleOf(name string) string {
	if strings.Contains(name, "-install-") {
		return "installer"
	}
	return "fixup"
}

func noAnswer(ctx context.Context) error {
	err := fmt.Errorf("Post \"http://docker/containers\": %w", ctx.Err())
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", runtime.ErrUnanswered, err)
	}
	return err
}

// take lets Docker work on a container, and waits for it as long as ctx does.
func (s *slowTasks) take(ctx context.Context, verb, name string, do func() error) error {
	s.mu.Lock()
	key := verb + " " + roleOf(name)
	s.asked[key]++
	var call dockerCall
	if next := s.calls[key]; len(next) > 0 {
		call, s.calls[key] = next[0], next[1:]
	}
	held := make(chan struct{})
	s.held[name] = held
	s.mu.Unlock()
	answer := make(chan error, 1)
	docker := context.WithoutCancel(ctx)
	go func() {
		if call.takes > 0 {
			select {
			case <-time.After(call.takes):
			case <-s.end:
				return
			}
		}
		err := call.err
		if err == nil && !call.lost && !call.gone {
			err = do()
		}
		if call.gone {
			_ = s.fakeTasks.RemoveTask(docker, name)
		}
		s.mu.Lock()
		delete(s.held, name)
		s.mu.Unlock()
		close(held)
		if !call.lost && !call.gone {
			answer <- err
		}
	}()
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		return noAnswer(ctx)
	}
}

func (s *slowTasks) holding(name string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[strings.TrimPrefix(name, "task-")]
}

// free waits until Docker lets go of the container.
func (s *slowTasks) free(ctx context.Context, name string) error {
	if ctx.Err() != nil {
		return noAnswer(ctx)
	}
	for held := s.holding(name); held != nil; held = s.holding(name) {
		select {
		case <-held:
		case <-ctx.Done():
			return noAnswer(ctx)
		}
	}
	return nil
}

func (s *slowTasks) CreateTask(ctx context.Context, r runtime.TaskRequest) (string, error) {
	s.mu.Lock()
	s.creates++
	s.mu.Unlock()
	if err := s.heard(ctx); err != nil {
		return "", err
	}
	if s.holding(r.Name) != nil { // the name is taken, but nothing has it yet
		return "", fmt.Errorf("%w: the container name is already in use", runtime.ErrUnanswered)
	}
	if st, _ := s.fakeTasks.InspectTask(ctx, r.Name); st != nil {
		return st.ID, nil
	}
	err := s.take(ctx, "create", r.Name, func() error { _, err := s.fakeTasks.CreateTask(context.WithoutCancel(ctx), r); return err })
	return "task-" + r.Name, err
}

func (s *slowTasks) StartTask(ctx context.Context, id string) error {
	name := strings.TrimPrefix(id, "task-")
	if err := s.free(ctx, name); err != nil {
		return err
	}
	if st, _ := s.fakeTasks.InspectTask(ctx, name); st != nil && st.Status == runtime.TaskRunning {
		return nil
	}
	return s.take(ctx, "start", name, func() error { return s.fakeTasks.StartTask(context.WithoutCancel(ctx), id) })
}

func (s *slowTasks) InspectTask(ctx context.Context, name string) (*runtime.TaskState, error) {
	if s.heard(ctx) == nil {
		if st, err := s.fakeTasks.InspectTask(ctx, name); st == nil && ctx.Err() == nil {
			return nil, err // also while Docker creates it
		}
		if s.free(ctx, name) == nil {
			return s.fakeTasks.InspectTask(ctx, name)
		}
	}
	return &runtime.TaskState{Name: name, Status: runtime.TaskUnknown}, nil
}

// RemoveTask has nothing to remove while Docker creates the container: it answers
// that there is none.
func (s *slowTasks) RemoveTask(ctx context.Context, id string) error {
	s.mu.Lock()
	s.removals++
	s.mu.Unlock()
	if err := s.heard(ctx); err != nil {
		return err
	}
	if st, _ := s.fakeTasks.InspectTask(ctx, strings.TrimPrefix(id, "task-")); st == nil && ctx.Err() == nil {
		return nil
	}
	if err := s.free(ctx, id); err != nil {
		return err
	}
	if s.refuses(id) {
		return errRefused
	}
	return s.fakeTasks.RemoveTask(ctx, id)
}

func (s *slowTasks) refuse(names ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused = names
}

func (s *slowTasks) refuses(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.refused, strings.TrimPrefix(id, "task-"))
}

// ListTasks has the containers first that Docker does not remove.
func (s *slowTasks) ListTasks(ctx context.Context) ([]runtime.TaskState, error) {
	list, err := s.fakeTasks.ListTasks(ctx)
	slices.SortFunc(list, func(a, b runtime.TaskState) int {
		if s.refuses(a.Name) != s.refuses(b.Name) {
			return map[bool]int{true: -1, false: 1}[s.refuses(a.Name)]
		}
		return strings.Compare(a.Name, b.Name)
	})
	return list, err
}

func (s *slowTasks) KillTask(ctx context.Context, id string) error {
	if st, _ := s.fakeTasks.InspectTask(ctx, strings.TrimPrefix(id, "task-")); st == nil && ctx.Err() == nil {
		return nil
	}
	if err := s.free(ctx, id); err != nil {
		return err
	}
	return s.fakeTasks.KillTask(ctx, id)
}

// count is how many calls reached Docker.
func (s *slowTasks) count(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked[key]
}

func (s *slowTasks) removed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.removals
}

// left are the containers that exist.
func (s *slowTasks) left() []string {
	s.fakeTasks.mu.Lock()
	defer s.fakeTasks.mu.Unlock()
	var names []string
	for name, task := range s.tasks {
		names = append(names, name+" "+task.status)
	}
	return names
}

// ran says whether the container ever ran.
func (s *slowTasks) ran(name string) bool {
	s.fakeTasks.mu.Lock()
	defer s.fakeTasks.mu.Unlock()
	return slices.Contains(s.starts, name)
}

type slowHarness struct {
	*eggHarness
	docker *slowTasks
}

func newSlowTasks(f *fakeTasks, calls map[string][]dockerCall) *slowTasks {
	return &slowTasks{fakeTasks: f, calls: calls, asked: map[string]int{}, held: map[string]chan struct{}{}, end: make(chan struct{})}
}

// newSlowHarness has a server whose installers may run for ten minutes.
func newSlowHarness(t *testing.T, calls map[string][]dockerCall) *slowHarness {
	t.Helper()
	e := newEggHarness(t, true)
	e.spec.Install.TimeoutSeconds = 600
	s := &slowHarness{eggHarness: e, docker: newSlowTasks(e.tasks, calls)}
	e.o.Egg.Tasks = s.docker
	e.restart(t)
	e.installed(t)
	return s
}

func (s *slowHarness) close() {
	s.eggHarness.close()
	close(s.docker.end)
}

// install accepts an installation.
func (s *slowHarness) install(t *testing.T) *daemonv1.Command {
	t.Helper()
	c := installCommand(s.spec.GetServerId(), false)
	s.submit(t, c)
	synctest.Wait()
	return c
}

func endAtOnce(*fakeTask) (int32, string, bool) { return 0, "", true }

const slow = 25 * time.Second

var errRefused = errors.New("OCI runtime create failed")

// A create or a start without an answer in time is no result: the installation
// goes on from what Docker did with the container.
//
// Task: TASK-0759 AC-01
func TestInstallWithSlowDocker(t *testing.T) {
	for name, c := range map[string]struct {
		create, start []dockerCall
		// how often Docker creates and starts the container
		creates, starts int
	}{
		"running: followed":              {nil, []dockerCall{{takes: slow}}, 1, 1},
		"created late: started":          {[]dockerCall{{takes: slow}}, nil, 1, 1},
		"both late":                      {[]dockerCall{{takes: slow}}, []dockerCall{{takes: slow}}, 1, 1},
		"still created: started again":   {nil, []dockerCall{{takes: slow, lost: true}}, 1, 2},
		"never created: created again":   {[]dockerCall{{takes: slow, lost: true}}, nil, 2, 1},
		"gone: created again":            {nil, []dockerCall{{takes: slow, gone: true}}, 2, 2},
		"an answer after nine seconds":   {[]dockerCall{{takes: 9 * time.Second}}, []dockerCall{{takes: 9 * time.Second}}, 1, 1},
		"an answer after ninety seconds": {nil, []dockerCall{{takes: 90 * time.Second}}, 1, 1},
	} {
		for _, role := range []string{"installer", "fixup"} {
			t.Run(role+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := newSlowHarness(t, map[string][]dockerCall{"create " + role: slices.Clone(c.create), "start " + role: slices.Clone(c.start)})
					defer s.close()
					s.tasks.onStart = endAtOnce
					cmd := s.install(t)
					synctest.Sleep(ContainerBudget)
					if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != "" || got.FixupAttempt != 1 {
						t.Fatalf("%+v", got)
					}
					if creates, starts := s.docker.count("create "+role), s.docker.count("start "+role); creates != c.creates || starts != c.starts {
						t.Fatalf("%d creates and %d starts, want %d and %d", creates, starts, c.creates, c.starts)
					}
					if left := s.docker.left(); len(left) != 0 {
						t.Fatalf("left: %q", left)
					}
				})
			})
		}
	}
}

// An installer that Docker started late is followed like any other: its output
// is in the log, and the exit code counts.
//
// Task: TASK-0759 AC-01
func TestInstallerStartedLateIsFollowed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSlowHarness(t, map[string][]dockerCall{"start installer": {{takes: slow}}})
		defer s.close()
		var log bytes.Buffer
		s.m.Close()
		s.o.Logger = slog.New(slog.NewTextHandler(&log, nil))
		started := 0 // on the actor; read after its end
		s.o.Hook = func(point string, _ *store.Command) error {
			if point == "after:start_installer" {
				started++
			}
			return nil
		}
		s.restart(t)
		s.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "Loading\n", false }
		cmd := s.install(t)
		synctest.Sleep(slow - time.Second)
		if got := s.result(t, cmd); got.Phase != "applying_install" {
			t.Fatalf("before Docker started it: %+v", got)
		}
		synctest.Sleep(5 * time.Second)
		if got := s.result(t, cmd); got.Phase != "installing" || got.InstallerContainerID == "" {
			t.Fatalf("after Docker started it: %+v", got)
		}
		s.tasks.finish(InstallerName(s.spec.GetServerId(), cmd.GetCommandId()), 3)
		synctest.Wait()
		got := s.result(t, cmd)
		if got.ErrorCode != "install_failed" || got.Install.ExitCode == nil || *got.Install.ExitCode != 3 || !strings.Contains(strings.Join(got.Install.LogTail, "\n"), "Loading") {
			t.Fatalf("%+v", got)
		}
		s.m.Close()
		if said := log.String(); strings.Count(said, "Docker is slow") != 1 || !strings.Contains(said, "context deadline exceeded") || !strings.Contains(said, cmd.GetCommandId()) {
			t.Fatalf("the operator is told: %q", said)
		}
		if started != 1 {
			t.Fatalf("%d starts for the hook", started)
		}
	})
}

// The wait has one limit for all attempts together. After it the installation
// fails like before, also in the fix-up: that has no further attempt then.
//
// Task: TASK-0759 AC-01
func TestInstallGivesUpOnDocker(t *testing.T) {
	const never = 24 * time.Hour
	lost := slices.Repeat([]dockerCall{{takes: slow, lost: true}}, 100)
	for name, calls := range map[string][]dockerCall{"start": {{takes: never}}, "create": {{takes: never}}, "start, again and again": lost, "create, again and again": lost} {
		for _, role := range []string{"installer", "fixup"} {
			t.Run(role+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					verb, _, _ := strings.Cut(name, ",")
					s := newSlowHarness(t, map[string][]dockerCall{verb + " " + role: slices.Clone(calls)})
					defer s.close()
					s.tasks.onStart = endAtOnce
					cmd := s.install(t)
					synctest.Sleep(ContainerBudget - time.Second)
					if got := s.result(t, cmd); got.Phase == "done" {
						t.Fatalf("gave up early: %+v", got)
					}
					synctest.Sleep(time.Second)
					if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != "runtime_failed" || role == "fixup" && got.FixupAttempt != 1 {
						t.Fatalf("%+v", got)
					}
				})
			})
		}
	}
	t.Run("the time of the installer ends first", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newSlowHarness(t, map[string][]dockerCall{"start installer": {{takes: never}}})
			defer s.close()
			s.spec.Install.TimeoutSeconds = 60
			s.spec.Generation = 2
			cmd := installCommand(s.spec.GetServerId(), false)
			cmd.GetInstallServer().Generation = 2
			s.submit(t, cmd)
			synctest.Sleep(59 * time.Second)
			if got := s.result(t, cmd); got.Phase != "applying_install" {
				t.Fatalf("%+v", got)
			}
			synctest.Sleep(time.Second)
			if got := s.result(t, cmd); got.ErrorCode != "install_timeout" {
				t.Fatalf("%+v", got)
			}
		})
	})
}

// A container that runs in time counts, also if its server is busy just then.
//
// Task: TASK-0759 AC-01
func TestStartJustBeforeTheLimit(t *testing.T) {
	const almost = ContainerBudget - 8*time.Second
	for name, call := range map[string]dockerCall{"found running": {takes: almost}, "started again": {takes: almost, lost: true}} {
		for _, role := range []string{"installer", "fixup"} {
			t.Run(role+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := newSlowHarness(t, map[string][]dockerCall{"start " + role: {call}})
					defer s.close()
					s.tasks.onStart = endAtOnce
					cmd := s.install(t)
					synctest.Sleep(almost - time.Second)
					busy := make(chan error, 1)
					a := s.m.actors[s.spec.GetServerId()]
					go func() {
						busy <- a.call(t.Context(), func() error { <-time.After(20 * time.Second); return nil })
					}()
					synctest.Sleep(9 * time.Second)
					if !s.docker.ran(s.container(cmd, role)) {
						t.Fatal("it does not run in time")
					}
					if err := <-busy; err != nil {
						t.Fatal(err)
					}
					synctest.Sleep(time.Second)
					if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != "" || got.FixupAttempt != 1 {
						t.Fatalf("%+v", got)
					}
				})
			})
		}
	}
}

// An answer that is an error is a result, and nobody waits for another one.
//
// Task: TASK-0759 AC-02
func TestInstallRefusedByDockerEndsAtOnce(t *testing.T) {
	for name, c := range map[string]struct {
		verb string
		err  error
		code string
	}{
		"image missing":     {"create", runtime.Failure("image_unavailable"), "image_unavailable"},
		"create refused":    {"create", errRefused, "runtime_failed"},
		"port":              {"start", runtime.Failure("allocation_in_use"), "allocation_in_use"},
		"start refused":     {"start", errRefused, "runtime_failed"},
		"Docker is away":    {"start", errors.New("connection refused"), "runtime_failed"},
		"refused, but late": {"start", errRefused, "runtime_failed"},
	} {
		for _, role := range []string{"installer", "fixup"} {
			t.Run(role+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					takes := time.Duration(0)
					if strings.HasSuffix(name, "late") {
						takes = 9 * time.Second
					}
					key := c.verb + " " + role
					s := newSlowHarness(t, map[string][]dockerCall{key: slices.Repeat([]dockerCall{{takes: takes, err: c.err}}, FixupAttempts)})
					defer s.close()
					s.tasks.onStart = endAtOnce
					// A fix-up has three attempts, one right after the other.
					attempts, code := 1, c.code
					if role == "fixup" {
						attempts, code = FixupAttempts, "install_failed"
					}
					cmd := s.install(t)
					if takes > 0 {
						synctest.Sleep(time.Duration(attempts) * takes)
					}
					if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != code || s.docker.count(key) != attempts {
						t.Fatalf("%d calls, %+v", s.docker.count(key), got)
					}
				})
			})
		}
	}
}

// A start fails because of the container's cgroup when the time for clearing it
// is over. The runtime has removed the container then, or tried to. This time
// limit is no missing answer of Docker: nothing is started again, and a container
// that is still there is removed and never followed.
//
// Task: TASK-0759 AC-02, AC-03
func TestInstallEndsAtAnOccupiedCgroup(t *testing.T) {
	for _, role := range []string{"installer", "fixup"} {
		for name, c := range map[string]struct {
			stays bool          // the runtime cannot remove it
			late  time.Duration // Docker starts it without an answer
		}{"removed": {}, "stays": {stays: true}, "late": {late: slow}, "late, stays": {true, slow}} {
			t.Run(role+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := newSlowHarness(t, map[string][]dockerCall{"start " + role: {{takes: c.late}}})
					defer s.close()
					s.o.Egg.Tasks = &occupiedTasks{slowTasks: s.docker, role: role, stays: c.stays}
					s.restart(t)
					s.tasks.onStart = func(task *fakeTask) (int32, string, bool) { return 0, "", task.req.Labels["halvo.role"] != role }
					cmd := s.install(t)
					// The fix-up has three attempts.
					runs, code := 1, "runtime_failed"
					if role == "fixup" {
						runs, code = FixupAttempts, "install_failed"
					}
					synctest.Sleep(time.Duration(runs)*occupiedFor + 2*c.late)
					if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != code || s.docker.count("start "+role) != runs {
						t.Fatalf("%d runs, %+v", s.docker.count("start "+role), got)
					}
					if left := s.docker.left(); len(left) != 0 {
						t.Fatalf("left: %q", left)
					}
				})
			})
		}
	}
}

// A start that has its answer takes the cgroup of the container. For one that
// Docker started late this is done when the daemon finds it running, no matter how
// late that is and which daemon asked for the start.
//
// Task: TASK-0759 AC-01
func TestLateContainerIsSealed(t *testing.T) {
	for _, role := range []string{"installer", "fixup"} {
		for _, late := range []time.Duration{slow, 90 * time.Second} {
			for _, restarted := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%v/restarted %v", role, late, restarted), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						s := newSlowHarness(t, map[string][]dockerCall{"start " + role: {{takes: late}}})
						defer s.close()
						s.tasks.onStart = func(task *fakeTask) (int32, string, bool) { return 0, "", task.req.Labels["halvo.role"] != role }
						cmd := s.install(t)
						synctest.Sleep(5 * time.Second)
						if restarted {
							s.restart(t)
						}
						synctest.Sleep(ContainerBudget)
						s.tasks.mu.Lock()
						defer s.tasks.mu.Unlock()
						if want := []string{s.container(cmd, role)}; !slices.Equal(s.tasks.sealed, want) {
							t.Fatalf("sealed %q, want %q", s.tasks.sealed, want)
						}
					})
				})
			}
		}
	}
}

// occupiedFor is how long the runtime works on a cgroup before it gives up.
const occupiedFor = 5 * time.Second

// occupiedTasks is a runtime that cannot clear the cgroup of any container of
// role. Such a container stays if Docker does not answer to its removal either.
type occupiedTasks struct {
	*slowTasks
	role  string
	stays bool
}

func (o *occupiedTasks) StartTask(ctx context.Context, id string) error {
	if err := o.slowTasks.StartTask(ctx, id); err != nil {
		return err
	}
	return o.SealTask(ctx, id)
}

func (o *occupiedTasks) SealTask(ctx context.Context, id string) error {
	if roleOf(id) != o.role {
		return nil
	}
	<-time.After(occupiedFor)
	err := errors.Join(cgroup.ErrOccupied, context.DeadlineExceeded)
	if o.stays {
		return errors.Join(err, fmt.Errorf("Delete \"http://docker/containers\": %w", context.DeadlineExceeded))
	}
	return errors.Join(err, o.RemoveTask(ctx, id))
}

// An installer that Docker starts after the installation has failed is removed
// as soon as Docker lets go of it. Its script is gone at once.
//
// Task: TASK-0759 AC-03
func TestLateInstallerIsRemoved(t *testing.T) {
	const late = 10 * time.Minute
	for _, role := range []string{"installer", "fixup"} {
		t.Run(role, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newSlowHarness(t, map[string][]dockerCall{"start " + role: {{takes: late}}})
				defer s.close()
				name := s.failLate(t, role)
				synctest.Sleep(late - ContainerBudget - time.Second)
				if s.docker.ran(name) || len(s.docker.left()) == 0 {
					t.Fatalf("Docker let go of it early: %q", s.docker.left())
				}
				synctest.Sleep(time.Second + removeIntervalMax)
				if left := s.docker.left(); !s.docker.ran(name) || len(left) != 0 {
					t.Fatalf("it ran: %v, left: %q", s.docker.ran(name), left)
				}
			})
		})
		t.Run(role+" across a restart of the daemon", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newSlowHarness(t, map[string][]dockerCall{"start " + role: {{takes: late}}})
				defer s.close()
				name := s.failLate(t, role)
				s.restartsSoon(t)
				synctest.Sleep(late - ContainerBudget)
				synctest.Sleep(removeIntervalMax)
				if left := s.docker.left(); !s.docker.ran(name) || len(left) != 0 {
					t.Fatalf("it ran: %v, left: %q", s.docker.ran(name), left)
				}
			})
		})
	}
	t.Run("several across a restart", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newSlowHarness(t, map[string][]dockerCall{"start installer": {{takes: late}, {takes: late}}})
			defer s.close()
			s.failLate(t, "installer")
			s.failLate(t, "installer")
			s.restartsSoon(t)
			synctest.Sleep(late)
			if left := s.docker.left(); len(left) != 0 {
				t.Fatalf("left: %q", left)
			}
		})
	})
	// One container that Docker does not remove keeps neither the others nor a
	// later attempt.
	t.Run("the first removal after a restart fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newSlowHarness(t, nil)
			defer s.close()
			s.tasks.onStart = endAtOnce
			var names []string
			for range 2 {
				cmd := installCommand(s.spec.GetServerId(), false)
				names = append(names, s.container(cmd, "installer"))
				s.docker.refuse(names...)
				s.submit(t, cmd)
				synctest.Wait()
				if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != "" {
					t.Fatalf("%+v", got)
				}
			}
			s.m.Close()
			if left := s.docker.left(); len(left) != 2 {
				t.Fatalf("left: %q", left)
			}
			s.docker.refuse(names[0])
			s.restart(t)
			if left := s.docker.left(); !slices.Equal(left, []string{names[0] + " " + runtime.TaskExited}) {
				t.Fatalf("left: %q", left)
			}
			s.docker.refuse()
			synctest.Sleep(ScratchInterval)
			if left := s.docker.left(); len(left) != 0 {
				t.Fatalf("left: %q", left)
			}
		})
	})
}

// Docker says that there is no container while it still creates it, so the
// removal goes on for a while after a create without an answer. The container has
// the environment of the server, also when it never runs. A Docker that is silent
// about it before the end does not say that it is there.
//
// Task: TASK-0759 AC-03
func TestLateCreateIsRemoved(t *testing.T) {
	for _, c := range []struct {
		end    string
		silent time.Duration // Docker answers nothing from the eighth second to then
	}{
		{"limit", 0}, {"quarantine", 0}, {"delete", 0},
		{"limit", ContainerBudget + 5*time.Second}, {"quarantine", 20 * time.Second}, {"delete", 20 * time.Second},
	} {
		for _, role := range []string{"installer", "fixup"} {
			t.Run(fmt.Sprintf("%s/%s/silent to %v", role, c.end, c.silent), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					const takes = 5 * time.Minute
					s := newSlowHarness(t, map[string][]dockerCall{"create " + role: {{takes: takes}}})
					defer s.close()
					s.tasks.onStart = endAtOnce
					cmd := s.install(t)
					begin := time.Now()
					synctest.Sleep(8 * time.Second)
					if c.silent != 0 {
						time.AfterFunc(c.silent-time.Since(begin), s.docker.silent())
					}
					synctest.Sleep(6 * time.Second)
					switch c.end {
					case "quarantine":
						s.m.Quarantine(t.Context())
					case "delete":
						s.submit(t, lifecycleCommand(s.spec.GetServerId(), "delete", 0))
					}
					synctest.Sleep(takes - time.Since(begin))
					if got := s.result(t, cmd); got.Phase != "done" || len(s.docker.left()) == 0 {
						t.Fatalf("Docker has not created %q yet: %+v", s.docker.left(), got)
					}
					synctest.Sleep(removeIntervalMax)
					if left := s.docker.left(); len(left) != 0 || s.docker.ran(s.container(cmd, role)) {
						t.Fatalf("left after %v: %q", time.Since(begin), left)
					}
					// Nobody looks for it for ever.
					synctest.Sleep(lateCreateLimit)
					before := s.docker.removed()
					synctest.Sleep(24 * time.Hour)
					if n := s.docker.removed() - before; n != 0 {
						t.Fatalf("%d more removals", n)
					}
				})
			})
		}
	}
}

// The removal of an installer that Docker creates late does not touch the one of
// a later installation.
//
// Task: TASK-0759 AC-03
func TestLateRemovalLeavesALaterInstaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSlowHarness(t, map[string][]dockerCall{"create installer": {{takes: 8 * time.Minute}}})
		defer s.close()
		s.tasks.onStart = func(task *fakeTask) (int32, string, bool) { return 0, "", task.req.Labels["halvo.role"] == "fixup" }
		first := s.install(t)
		synctest.Sleep(ContainerBudget)
		if got := s.result(t, first); got.Phase != "done" {
			t.Fatalf("%+v", got)
		}
		second, before := s.install(t), s.docker.removed()
		synctest.Sleep(6 * time.Minute)
		if left := s.docker.left(); !slices.Contains(left, s.container(first, "installer")+" "+runtime.TaskCreated) {
			t.Fatalf("Docker has not created the first one yet: %q", left)
		}
		synctest.Sleep(removeIntervalMax)
		if n := s.docker.removed() - before; n < 5 {
			t.Errorf("only %d removals", n)
		}
		if got, left := s.result(t, second), s.docker.left(); got.Phase != "installing" || !slices.Equal(left, []string{s.container(second, "installer") + " " + runtime.TaskRunning}) {
			t.Fatalf("%+v, %q", got, left)
		}
	})
}

// createAnswers is a Docker that answers the creates one after the other, and
// what happens just before each answer.
type createAnswers struct {
	runtime.Tasks
	answers []error
	before  func()
}

func (c *createAnswers) CreateTask(context.Context, runtime.TaskRequest) (string, error) {
	c.before()
	err := c.answers[0]
	c.answers = c.answers[1:]
	return "id", err
}

// Only an answer to every request says that Docker creates nothing any more, and
// one after the end of the installation can be too late for the removal.
//
// Task: TASK-0759 AC-03
func TestLateCreateIsRemembered(t *testing.T) {
	for name, c := range map[string]struct {
		answers []error
		ended   bool // meanwhile
		late    bool
	}{
		"created":                          {answers: []error{nil}},
		"refused":                          {answers: []error{errRefused}},
		"no answer":                        {answers: []error{runtime.ErrUnanswered}, late: true},
		"no answer, then refused":          {answers: []error{runtime.ErrUnanswered, errRefused}, late: true},
		"no answer, then created":          {answers: []error{runtime.ErrUnanswered, nil}},
		"created while the install ended":  {answers: []error{nil}, ended: true, late: true},
		"refused while the install ended":  {answers: []error{errRefused}, ended: true, late: true},
		"canceled while the install ended": {answers: []error{context.Canceled}, ended: true, late: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, end := context.WithCancel(t.Context())
			defer end()
			docker := &createAnswers{answers: c.answers, before: func() {
				if c.ended {
					end()
				}
			}}
			var a actor
			for range len(c.answers) {
				_, _ = a.createOnce(ctx, docker, runtime.TaskRequest{Name: "installer"})
			}
			if _, late := a.lateCreates.Load("installer"); late != c.late {
				t.Fatalf("Docker may still create it: %v, want %v", late, c.late)
			}
		})
	}
}

// A Docker that has too much to do is not asked at the same pace all the time.
//
// Task: TASK-0759 AC-01, AC-03
func TestRetriesSlowDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSlowHarness(t, map[string][]dockerCall{"create installer": {{takes: 100 * time.Second}}})
		defer s.close()
		s.tasks.onStart = endAtOnce
		cmd := installCommand(s.spec.GetServerId(), false)
		s.docker.refuse(s.container(cmd, "installer"))
		s.submit(t, cmd)
		synctest.Sleep(ContainerBudget)
		if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("%+v", got)
		}
		synctest.Sleep(24 * time.Hour)
		if n := s.docker.removed(); n < 24*60 || n > 24*60+15 {
			t.Errorf("%d removals in a day", n)
		}
		s.docker.mu.Lock()
		creates := s.docker.creates
		s.docker.mu.Unlock()
		if creates < 10 || creates > 30 {
			t.Errorf("%d creates in 100 s", creates)
		}
		s.docker.refuse()
		synctest.Sleep(removeIntervalMax)
		if left := s.docker.left(); len(left) != 0 {
			t.Errorf("left: %q", left)
		}
		// The next daemon does the same.
		cmd = installCommand(s.spec.GetServerId(), false)
		s.docker.refuse(s.container(cmd, "installer"))
		s.submit(t, cmd)
		synctest.Wait()
		s.restart(t)
		before := s.docker.removed()
		synctest.Sleep(24 * time.Hour)
		if n := s.docker.removed() - before; n < 24*60 || n > 24*60+15 {
			t.Errorf("%d removals in a day after a restart", n)
		}
	})
}

// restartsSoon restarts the daemon, which does not wait for Docker long.
func (s *slowHarness) restartsSoon(t *testing.T) {
	t.Helper()
	before := time.Now()
	s.restart(t)
	if d := time.Since(before); d > 15*time.Second {
		t.Fatalf("the daemon started after %v", d)
	}
}

// container is the first one of an installation with the role.
func (s *slowHarness) container(cmd *daemonv1.Command, role string) string {
	if role == "installer" {
		return InstallerName(s.spec.GetServerId(), cmd.GetCommandId())
	}
	return FixupName(s.spec.GetServerId(), cmd.GetCommandId(), 1)
}

// failLate has an installation fail while Docker still starts the container of
// role, which writes for as long as it runs, and returns its name.
func (s *slowHarness) failLate(t *testing.T, role string) string {
	t.Helper()
	s.tasks.onStart = func(task *fakeTask) (int32, string, bool) { return 0, "", task.req.Labels["halvo.role"] != role }
	cmd := s.install(t)
	synctest.Sleep(ContainerBudget)
	if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != "runtime_failed" {
		t.Fatalf("%+v", got)
	}
	return s.container(cmd, role)
}

// The wait for Docker holds up neither a deletion nor the quarantine nor the end
// of the daemon, and none of them leaves a container that Docker starts late.
//
// Task: TASK-0759 AC-04
func TestWaitForDockerEndsAtOnce(t *testing.T) {
	const late = time.Minute
	for _, verb := range []string{"create", "start"} {
		for _, role := range []string{"installer", "fixup"} {
			phase := map[string]string{"installer": "applying_install", "fixup": "applying_fixup"}[role]
			waiting := func(t *testing.T) (*slowHarness, *daemonv1.Command, time.Time) {
				s := newSlowHarness(t, map[string][]dockerCall{verb + " " + role: {{takes: late}}})
				s.tasks.onStart = endAtOnce
				cmd := s.install(t)
				synctest.Sleep(5 * time.Second)
				if got := s.result(t, cmd); got.Phase != phase {
					t.Fatalf("not waiting: %+v", got)
				}
				return s, cmd, time.Now()
			}
			t.Run(verb+" "+role+"/delete", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, cmd, before := waiting(t)
					defer s.close()
					del := lifecycleCommand(s.spec.GetServerId(), "delete", 0)
					s.submit(t, del)
					synctest.Wait()
					if got := s.result(t, cmd); got.ErrorCode != "server_deleting" || time.Since(before) != 0 {
						t.Fatalf("after %v: %+v", time.Since(before), got)
					}
					synctest.Sleep(2 * late)
					if got := s.result(t, del); got.Phase != "done" || got.ErrorCode != "" {
						t.Fatalf("%+v", got)
					}
					if left := s.docker.left(); len(left) != 0 {
						t.Fatalf("left: %q", left)
					}
				})
			})
			t.Run(verb+" "+role+"/quarantine", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, cmd, before := waiting(t)
					defer s.close()
					s.m.Quarantine(t.Context())
					synctest.Wait()
					if got := s.result(t, cmd); got.ErrorCode != "network_unavailable" || time.Since(before) != 0 {
						t.Fatalf("after %v: %+v", time.Since(before), got)
					}
					synctest.Sleep(2 * late)
					if left := s.docker.left(); len(left) != 0 {
						t.Fatalf("left: %q", left)
					}
				})
			})
			t.Run(verb+" "+role+"/stop of the daemon", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, cmd, before := waiting(t)
					defer s.close()
					s.m.Close()
					if got := s.result(t, cmd); got.Phase != phase || time.Since(before) != 0 {
						t.Fatalf("after %v: %+v", time.Since(before), got)
					}
					// The next daemon goes on with the same container.
					m, err := New(context.Background(), s.o)
					if err != nil {
						t.Fatal(err)
					}
					s.m = m
					synctest.Sleep(2 * late)
					if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != "" || s.docker.count(verb+" "+role) != 1 {
						t.Fatalf("%d calls, %+v", s.docker.count(verb+" "+role), got)
					}
				})
			})
		}
	}
}

// The bridge can be recreated as soon as no start is under way: a start holds it
// for as long as the daemon waits for the answer, not until the installer runs.
//
// Task: TASK-0759 AC-04
func TestSlowInstallerReleasesTheStartGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSlowHarness(t, map[string][]dockerCall{"start installer": {{takes: slow, lost: true}, {takes: slow}}})
		defer s.close()
		s.tasks.onStart = endAtOnce
		cmd := s.install(t)
		synctest.Sleep(containerWriteTimeout - time.Second)
		if release, ok := s.net.gate.Hold(); ok {
			release()
			t.Fatal("the bridge can be recreated during the start")
		}
		synctest.Sleep(2 * time.Second)
		release, ok := s.net.gate.Hold()
		if !ok {
			t.Fatal("the bridge is held although no start is under way")
		}
		synctest.Sleep(slow)
		if n := s.docker.count("start installer"); n != 1 {
			t.Fatalf("%d starts while the bridge is recreated", n)
		}
		release()
		synctest.Sleep(time.Minute)
		if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("%+v", got)
		}
	})
}

// However the installation ends, the starts of the node are free soon, and the
// server can be installed again.
//
// Task: TASK-0759 AC-04
func TestStartGateAfterTheEnd(t *testing.T) {
	for _, end := range []string{"limit", "quarantine", "restart"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newSlowHarness(t, map[string][]dockerCall{"start installer": {{takes: 4 * time.Minute}}})
				defer s.close()
				s.tasks.onStart = endAtOnce
				cmd := s.install(t)
				synctest.Sleep(5 * time.Second)
				switch end {
				case "quarantine":
					s.m.Quarantine(t.Context())
				case "restart":
					s.restartsSoon(t)
				}
				synctest.Sleep(2 * containerWriteTimeout)
				release, ok := s.net.gate.Hold()
				if !ok {
					t.Fatal("the gate is held")
				}
				release()
				synctest.Sleep(10 * time.Minute)
				if got := s.result(t, cmd); got.Phase != "done" {
					t.Fatalf("%+v", got)
				}
				again := s.install(t)
				if got := s.result(t, again); got.Phase != "done" || got.ErrorCode != "" {
					t.Fatalf("%+v", got)
				}
				if left := s.docker.left(); len(left) != 0 {
					t.Fatalf("left: %q", left)
				}
			})
		})
	}
}

// What the operator is told about a slow Docker has no value of a variable.
//
// Task: TASK-0759 AC-01
func TestSlowDockerLogHasNoSecret(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const secret = "a-secret-value"
		s := newSlowHarness(t, map[string][]dockerCall{"create installer": slices.Repeat([]dockerCall{{takes: slow, lost: true}}, 50)})
		defer s.close()
		var log bytes.Buffer
		s.m.Close()
		s.o.Logger = slog.New(slog.NewTextHandler(&log, nil))
		s.spec.Environment = map[string]string{"TOKEN": secret}
		s.spec.RedactedVariables = []string{"TOKEN"}
		s.restart(t)
		s.install(t)
		synctest.Sleep(ContainerBudget)
		s.m.Close()
		if said := log.String(); strings.Contains(said, secret) || !strings.Contains(said, "Docker is slow") || !strings.Contains(said, "runtime_failed") {
			t.Fatal(said)
		}
	})
}

// The container that Docker creates late is the one that an earlier daemon asked
// for. A newer spec can have arrived since, but the log hides the values that the
// container has, and the container runs its own script (S-13).
//
// Task: TASK-0759 AC-01
func TestLateInstallerKeepsItsSpec(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSlowHarness(t, map[string][]dockerCall{"create installer": {{takes: slow}}})
		defer s.close()
		s.tasks.onStart = printAll
		cmd := s.installSecret(t)
		synctest.Sleep(5 * time.Second)
		s.newerSecret(t)
		s.restart(t)
		synctest.Sleep(ContainerBudget)
		got := s.result(t, cmd)
		if got.Phase != "done" || got.ErrorCode != "" || s.docker.count("create installer") != 1 {
			t.Fatalf("%d creates, %+v", s.docker.count("create installer"), got)
		}
		hidesAll(t, got)
	})
}

// pinnedImages has pulled every image by another name than the one of the spec, as
// the puller does for the digest of an index.
type pinnedImages struct{ *fakeImages }

const pinned = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func (p pinnedImages) Ensure(ctx context.Context, key, ref string) (string, string, error) {
	ref, digest, err := p.fakeImages.Ensure(ctx, key, ref)
	return ref + pinned, digest, err
}

// The installer and the fix-up run in the image that was pulled for the install,
// also after a restart of the daemon, and whatever a newer spec says by then.
//
// Task: TASK-0759 AC-01
func TestInstallKeepsItsImage(t *testing.T) {
	const image, other = "halvo/test-installer:m2", "halvo/test-other:m2"
	for newer, change := range map[string]func(*daemonv1.ServerSpec){
		"same spec":       nil,
		"another image":   func(s *daemonv1.ServerSpec) { s.Install.Image = other },
		"no installation": func(s *daemonv1.ServerSpec) { s.Install = nil },
	} {
		for restarted, calls := range map[string]map[string][]dockerCall{
			"creating the installer":            {"create installer": {{takes: slow}}},
			"creating the installer in vain":    {"create installer": {{takes: slow, lost: true}}},
			"while the installer runs":          nil,
			"creating the fix-up":               {"create fixup": {{takes: slow}}},
			"creating the fix-up, but in vain":  {"create fixup": {{takes: slow, lost: true}}},
			"while the fix-up runs, that fails": {"start fixup": {{takes: slow, gone: true}}},
		} {
			t.Run(newer+"/"+restarted, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := newSlowHarness(t, calls)
					defer s.close()
					s.o.Policy = testPolicy(s.spec.GetImage(), image, other)
					s.o.Egg.Images = pinnedImages{s.images}
					s.restart(t)
					images := map[string]string{}
					s.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
						role := task.req.Labels["halvo.role"]
						images[role] = task.req.Image
						return 0, "", role == "fixup" || calls != nil
					}
					cmd := s.install(t)
					synctest.Sleep(5 * time.Second)
					if change != nil {
						s.spec.Generation = 2
						change(s.spec)
						start := lifecycleCommand(s.spec.GetServerId(), "start", 2)
						s.submit(t, start)
						synctest.Wait()
						if got := s.result(t, start); got.ErrorCode != "server_installing" {
							t.Fatalf("%+v", got)
						}
					}
					s.restart(t)
					synctest.Wait()
					if calls == nil {
						s.tasks.finish(s.container(cmd, "installer"), 0)
					}
					synctest.Sleep(ContainerBudget)
					if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != "" {
						t.Errorf("%+v", got)
					}
					if images["installer"] != image+pinned || images["fixup"] != image+pinned {
						t.Errorf("%q", images)
					}
				})
			})
		}
	}
}

// printAll is an installer that prints its environment and its script.
func printAll(task *fakeTask) (int32, string, bool) {
	var out strings.Builder
	for _, e := range task.req.Env {
		fmt.Fprintln(&out, e)
	}
	for _, m := range task.req.Mounts {
		if m.Target == installScriptPath {
			script, err := os.ReadFile(m.Source)
			fmt.Fprintln(&out, "script:", strings.TrimSpace(string(script)), err)
		}
	}
	return 0, out.String(), true
}

func hidesAll(t *testing.T, got *store.Command) {
	t.Helper()
	log := strings.Join(got.Install.LogTail, "\n")
	if strings.Contains(log, "secret-value") || !strings.Contains(log, "TOKEN=[redacted]") || !strings.Contains(log, "script: echo [redacted] <nil>") {
		t.Fatalf("%q", log)
	}
}

func (s *slowHarness) secret(generation uint64, value string) {
	s.spec.Generation = generation
	s.spec.Environment = map[string]string{"TOKEN": value}
	s.spec.RedactedVariables = []string{"TOKEN"}
	s.spec.Install.Script = "echo " + value + "\n"
}

// installSecret accepts an installation whose environment and script have a value
// that is hidden.
func (s *slowHarness) installSecret(t *testing.T) *daemonv1.Command {
	t.Helper()
	s.secret(2, "first-secret-value")
	cmd := installCommand(s.spec.GetServerId(), false)
	cmd.GetInstallServer().Generation = 2
	s.submit(t, cmd)
	return cmd
}

// newerSecret has a start bring a newer spec, which the open installation refuses.
func (s *slowHarness) newerSecret(t *testing.T) {
	t.Helper()
	s.secret(3, "second-secret-value")
	start := lifecycleCommand(s.spec.GetServerId(), "start", 3)
	s.submit(t, start)
	synctest.Wait()
	if got := s.result(t, start); got.ErrorCode != "server_installing" {
		t.Fatalf("%+v", got)
	}
}

// An older daemon journals no more than the hidden variables. Its installation is
// resumed all the same, and the log hides the values of its installer, also if a
// newer spec arrives before that runs.
//
// Task: TASK-0759 AC-01
func TestInstallOfAnOlderDaemonIsResumed(t *testing.T) {
	for _, verb := range []string{"create", "start"} {
		t.Run(verb, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newSlowHarness(t, map[string][]dockerCall{verb + " installer": {{takes: slow}}})
				defer s.close()
				s.tasks.onStart = printAll
				cmd := s.installSecret(t)
				synctest.Sleep(5 * time.Second)
				s.m.Close()
				journal := s.result(t, cmd)
				hidden, err := proto.Marshal(&daemonv1.ServerSpec{ServerId: s.spec.GetServerId(), Generation: 2, RedactedVariables: []string{"TOKEN"}, Environment: map[string]string{"TOKEN": "first-secret-value"}})
				if err != nil {
					t.Fatal(err)
				}
				journal.InstallerSpec = hidden
				if err = s.s.Commit(t.Context(), nil, []*store.Command{journal}, nil); err != nil {
					t.Fatal(err)
				}
				s.restart(t)
				synctest.Sleep(5 * time.Second)
				s.newerSecret(t)
				synctest.Sleep(ContainerBudget)
				got := s.result(t, cmd)
				if got.Phase != "done" || got.ErrorCode != "" || s.docker.count("create installer") != 1 {
					t.Fatalf("%d creates, %+v", s.docker.count("create installer"), got)
				}
				hidesAll(t, got)
			})
		})
	}
}

// A container that ran and that Docker has as created after a restart of the host
// is started again.
//
// Task: TASK-0759 AC-01
// AC: SPEC-0002 AC-30
func TestInstallContainerCreatedAgain(t *testing.T) {
	for _, role := range []string{"installer", "fixup"} {
		t.Run(role, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newSlowHarness(t, nil)
				defer s.close()
				s.tasks.onStart = func(task *fakeTask) (int32, string, bool) { return 0, "", task.req.Labels["halvo.role"] != role }
				cmd := s.install(t)
				if got := s.result(t, cmd); got.Phase != "installing" && got.Phase != "fixing" {
					t.Fatalf("%+v", got)
				}
				s.m.Close()
				s.tasks.mu.Lock()
				s.tasks.tasks[s.container(cmd, role)].status = runtime.TaskCreated
				s.tasks.mu.Unlock()
				s.tasks.onStart = endAtOnce
				s.restart(t)
				synctest.Wait()
				if got := s.result(t, cmd); got.Phase != "done" || got.ErrorCode != "" || got.FixupAttempt != 1 || s.docker.count("start "+role) != 2 {
					t.Fatalf("%d starts, %+v", s.docker.count("start "+role), got)
				}
			})
		})
	}
}

// The end of the daemon is no result of the start, whenever the actor hears of
// it: the next daemon goes on.
//
// Task: TASK-0759 AC-04
func TestInstallerStartAtTheEndOfTheDaemon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSlowHarness(t, map[string][]dockerCall{"start installer": {{takes: time.Minute}}})
		defer s.close()
		cmd := s.install(t)
		a := s.m.actors[s.spec.GetServerId()]
		c := a.command(cmd.GetCommandId(), "applying_install")
		s.m.Close()
		if err := a.workCompleted(workResult{id: c.ID, phase: c.Phase, err: context.Canceled}); !errors.Is(err, context.Canceled) || c.Phase != "applying_install" {
			t.Fatalf("%v, %+v", err, c)
		}
	})
}

// An error of the journal is none of Docker: it stops the daemon like in every
// other phase.
//
// Task: TASK-0759 AC-04
func TestInstallerStartKeepsJournalErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSlowHarness(t, nil)
		defer s.close()
		s.m.options.Hook = func(point string, _ *store.Command) error {
			if point == "before:create_installer" {
				return journalError{errors.New("disk is full")}
			}
			return nil
		}
		cmd := s.install(t)
		select {
		case err := <-s.m.Errors:
			var journal journalError
			if !errors.As(err, &journal) {
				t.Fatal(err)
			}
		default:
			t.Fatal("the daemon goes on")
		}
		if got := s.result(t, cmd); got.Phase != "applying_install" {
			t.Fatalf("%+v", got)
		}
	})
}

// A daemon that comes back after the deadline of the phase still looks at the
// container, and creates and starts none for that phase.
//
// Task: TASK-0759 AC-01
// AC: SPEC-0002 AC-30
func TestInstallResumeAfterTheDeadline(t *testing.T) {
	for _, c := range []struct {
		hook  string // where the daemon ended
		exits bool
		code  string
		// attempts are those of the fix-up, starts all starts of the role.
		attempts, starts int
	}{
		{"before:create_installer", true, "install_timeout", 0, 0},
		{"after:create_installer", true, "install_timeout", 0, 0},
		{"after:start_installer", false, "install_timeout", 0, 1},
		{"before:create_fixup", true, "", 2, 1},
		{"after:create_fixup", true, "", 2, 1},
		{"after:start_fixup", false, "fixup_timeout", 3, 3},
		{"after:start_fixup", true, "", 1, 1},
	} {
		t.Run(fmt.Sprintf("%s/exits %v", strings.ReplaceAll(c.hook, ":", "_"), c.exits), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newSlowHarness(t, nil)
				defer s.close()
				_, role, _ := strings.Cut(c.hook, "_")
				s.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
					return 0, "", c.exits || task.req.Labels["halvo.role"] != role
				}
				s.m.options.Hook = func(point string, _ *store.Command) error {
					if point == c.hook {
						return ErrCrash
					}
					return nil
				}
				cmd := s.install(t)
				if err := <-s.m.Errors; !errors.Is(err, ErrCrash) {
					t.Fatal(err)
				}
				s.m.Close()
				synctest.Sleep(10*time.Minute + time.Second)
				s.restart(t)
				synctest.Sleep(3 * FixupBudget)
				got := s.result(t, cmd)
				if got.Phase != "done" || got.ErrorCode != c.code || got.FixupAttempt != c.attempts || s.docker.count("start "+role) != c.starts {
					t.Fatalf("%d starts, %+v", s.docker.count("start "+role), got)
				}
				if left := s.docker.left(); len(left) != 0 {
					t.Fatalf("left: %q", left)
				}
			})
		})
	}
}
