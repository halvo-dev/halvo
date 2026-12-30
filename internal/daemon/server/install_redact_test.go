package server

import (
	"errors"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// startWith submits a start of the next generation, which is how a newer spec
// reaches the daemon during an install.
func (e *eggHarness) startWith(t *testing.T, change func(*daemonv1.ServerSpec)) {
	t.Helper()
	e.spec.Generation++
	change(e.spec)
	e.submit(t, &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), Action: &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: e.spec.GetServerId(), Generation: e.spec.GetGeneration()}}})
	synctest.Wait()
	record, err := e.s.Server(t.Context(), e.spec.GetServerId())
	if err != nil {
		t.Fatal(err)
	}
	if spec, err := record.ServerSpec(); err != nil || !proto.Equal(spec, e.spec) {
		t.Fatalf("the newer spec is not there: %v, %v", spec, err)
	}
}

func (e *eggHarness) installLog(t *testing.T, c *daemonv1.Command) string {
	t.Helper()
	path, err := install.LogPath(e.logs, e.spec.GetServerId(), c.GetCommandId())
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// D41, S-13: the install log hides the values that the running installer has,
// also when a newer spec without them arrived and the daemon restarted.
//
// Task: TASK-0657 AC-01, AC-02
func TestAttackInstallLogAfterASpecChange(t *testing.T) {
	for name, change := range map[string]func(*daemonv1.ServerSpec){
		"another value":       func(s *daemonv1.ServerSpec) { s.Environment["TOKEN"] = "swordfish" },
		"not hidden any more": func(s *daemonv1.ServerSpec) { s.RedactedVariables = nil },
		"variable removed":    func(s *daemonv1.ServerSpec) { delete(s.Environment, "TOKEN"); s.RedactedVariables = nil },
		"no installer":        func(s *daemonv1.ServerSpec) { s.Install, s.RedactedVariables = nil, nil },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newEggHarness(t, true)
				defer e.close()
				e.installed(t)
				e.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
					if task.req.Labels["halvo.role"] == "installer" {
						return 0, "level a, secret is hunter2 ok\n", false
					}
					return 0, "", true
				}
				c := installCommand(e.spec.GetServerId(), false)
				e.submit(t, c)
				synctest.Wait()
				e.startWith(t, change)
				e.restart(t)
				synctest.Wait()
				e.tasks.finish(InstallerName(e.spec.GetServerId(), c.GetCommandId()), 0)
				synctest.Wait()
				got := e.result(t, c)
				if got.Phase != "done" || got.ErrorCode != "" {
					t.Fatalf("%+v", got)
				}
				const want = "level a, secret is " + install.Redacted + " ok"
				if log := e.installLog(t, c); strings.Contains(log, "hunter2") || !strings.Contains(log, want) {
					t.Errorf("log %q", log)
				}
				if tail := strings.Join(got.Install.LogTail, "\n"); strings.Contains(tail, "hunter2") || !strings.Contains(tail, want) {
					t.Errorf("tail %q", tail)
				}
			})
		})
	}
}

// D41: an installer that is created after a newer spec arrived has the values
// of that one.
//
// Task: TASK-0657 AC-02
func TestInstallLogAfterASpecChangeDuringThePull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.installed(t)
		e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "secret is swordfish ok\n", true }
		e.images.mu.Lock()
		e.images.delay = 10 * time.Second
		e.images.mu.Unlock()
		c := installCommand(e.spec.GetServerId(), false)
		e.submit(t, c)
		synctest.Wait()
		e.startWith(t, func(s *daemonv1.ServerSpec) { s.Environment["TOKEN"] = "swordfish" })
		synctest.Sleep(21 * time.Second)
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("%+v", got)
		}
		if log := e.installLog(t, c); strings.Contains(log, "swordfish") || !strings.Contains(log, "secret is "+install.Redacted+" ok") {
			t.Errorf("log %q", log)
		}
	})
}

// D41: a daemon that ends around the creation of the installer and comes back
// with a newer spec hides what the installer was really created with: the new
// values before its creation, the old ones after it.
//
// Task: TASK-0657 AC-02
func TestAttackInstallLogAfterACrashAtTheCreation(t *testing.T) {
	for hook, value := range map[string]string{"before:create_installer": "swordfish", "after:create_installer": "hunter2"} {
		t.Run(hook, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newEggHarness(t, true)
				defer e.close()
				e.installed(t)
				var has string
				e.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
					for _, v := range task.req.Env {
						if token, ok := strings.CutPrefix(v, "TOKEN="); ok {
							has = token
						}
					}
					return 0, "secret is " + has + " ok\n", true
				}
				e.m.options.Hook = func(p string, c *store.Command) error {
					if c.Action == "install" && p == hook {
						return ErrCrash
					}
					return nil
				}
				c := installCommand(e.spec.GetServerId(), false)
				e.submit(t, c)
				if err := <-e.m.Errors; !errors.Is(err, ErrCrash) {
					t.Fatal(err)
				}
				e.m.Close()
				e.spec.Generation, e.spec.Environment["TOKEN"] = 2, "swordfish"
				record, err := e.s.Server(t.Context(), e.spec.GetServerId())
				if err != nil {
					t.Fatal(err)
				}
				if record.Spec, err = proto.Marshal(e.spec); err != nil {
					t.Fatal(err)
				}
				if err = e.s.Commit(t.Context(), record, nil, nil); err != nil {
					t.Fatal(err)
				}
				e.restart(t)
				synctest.Wait()
				if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" || has != value {
					t.Fatalf("%+v, the installer has %q", got, has)
				}
				if log := e.installLog(t, c); strings.Contains(log, value) || !strings.Contains(log, "secret is "+install.Redacted+" ok") {
					t.Errorf("log %q", log)
				}
			})
		})
	}
}

// S-13: the journal has the hidden variables of a running installer and its image,
// nothing else of its spec, and not longer than the install is open.
//
// Task: TASK-0657 AC-02, TASK-0759 AC-01
func TestAttackInstallJournalKeepsHiddenValuesShortly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.installed(t)
		e.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
			return 3, "", task.req.Labels["halvo.role"] == "fixup"
		}
		c := installCommand(e.spec.GetServerId(), false)
		e.submit(t, c)
		synctest.Wait()
		var kept daemonv1.ServerSpec
		if err := proto.Unmarshal(e.result(t, c).InstallerSpec, &kept); err != nil {
			t.Fatal(err)
		}
		if want := (&daemonv1.ServerSpec{ServerId: e.spec.GetServerId(), Generation: 1, RedactedVariables: []string{"TOKEN"}, Environment: map[string]string{"TOKEN": "hunter2"}, Install: &daemonv1.InstallSpec{Image: e.spec.GetInstall().GetImage()}}); !proto.Equal(&kept, want) {
			t.Errorf("journaled %v", &kept)
		}
		e.tasks.finish(InstallerName(e.spec.GetServerId(), c.GetCommandId()), 3)
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "install_failed" || got.InstallerSpec != nil {
			t.Errorf("%+v", got)
		}
	})
}

// D41: the installer of a daemon from before the journal had its hidden
// variables is followed as before, with the values of the newest spec; one
// whose journal is damaged is not followed at all.
//
// Task: TASK-0657 AC-02
func TestAttackInstallLogWithoutTheInstallersValues(t *testing.T) {
	for name, tc := range map[string]struct {
		kept []byte
		code string
	}{
		"older daemon": {nil, ""},
		"damaged":      {[]byte{0xff}, "runtime_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newEggHarness(t, true)
				defer e.close()
				e.installed(t)
				e.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
					return 0, "", task.req.Labels["halvo.role"] == "fixup"
				}
				c := installCommand(e.spec.GetServerId(), false)
				e.submit(t, c)
				synctest.Wait()
				e.m.Close()
				journal := e.result(t, c)
				journal.InstallerSpec = tc.kept
				if err := e.s.Commit(t.Context(), nil, []*store.Command{journal}, nil); err != nil {
					t.Fatal(err)
				}
				installer := InstallerName(e.spec.GetServerId(), c.GetCommandId())
				e.tasks.mu.Lock()
				e.tasks.tasks[installer].output.WriteString("secret is hunter2 ok\n")
				e.tasks.mu.Unlock()
				e.restart(t)
				synctest.Wait()
				if tc.code == "" {
					e.tasks.finish(installer, 0)
					synctest.Wait()
				}
				if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != tc.code {
					t.Errorf("%+v", got)
				}
				if log := e.installLog(t, c); strings.Contains(log, "hunter2") || strings.Contains(log, "secret is "+install.Redacted+" ok") != (tc.code == "") {
					t.Errorf("log %q", log)
				}
			})
		})
	}
}
