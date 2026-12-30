package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	testScratch = 4 << 30
	testReserve = 1 << 30
	testInodes  = 20000
)

// scratchNode is a harness whose egg has a writable installer, with a budget
// on a filesystem that the test controls.
type scratchNode struct {
	*eggHarness
	admission *runtime.Admission

	mu       sync.Mutex
	free     uint64
	inodes   uint64 // free ones of testInodes
	size     uint64
	sizeErr  error
	measured []string
	looks    int // at the free space

	storage    ScratchStorage
	storageErr error
}

func newScratchNode(t *testing.T) *scratchNode {
	t.Helper()
	n := &scratchNode{eggHarness: newEggHarness(t, true), free: 100 << 30, inodes: testInodes}
	n.spec.Install.Rootfs = daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE
	n.boot(t, false)
	n.installed(t)
	n.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
		return 0, "", task.req.Labels["halvo.role"] == "fixup" // installers run until a test ends them
	}
	return n
}

func (n *scratchNode) freeSpace(context.Context) (uint64, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.free, nil
}

func (n *scratchNode) space(context.Context) (ScratchSpace, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.looks++
	return ScratchSpace{Bytes: n.free, Inodes: n.inodes, TotalInodes: testInodes}, nil
}

func (n *scratchNode) set(free, size uint64, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.free, n.size, n.sizeErr = free, size, err
}

// store is what Docker offers from now on.
func (n *scratchNode) store(s ScratchStorage, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.storage, n.storageErr = s, err
}

func (n *scratchNode) measurements() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.measured)
}

// boot starts the manager as the daemon does: with a new account of the disk,
// on which the reservations of the last one are restored first.
func (n *scratchNode) boot(t *testing.T, kernel bool) {
	t.Helper()
	n.restore(t, kernel)
	n.start(t)
}

func (n *scratchNode) restore(t *testing.T, kernel bool) {
	t.Helper()
	n.m.Close()
	n.admission = runtime.NewAdmission(n.freeSpace, testReserve, 0)
	n.store(ScratchStorage{Kernel: kernel, Disks: []ScratchDisk{{Admission: n.admission, Free: n.space}}}, nil)
	s := &Scratch{Limit: testScratch, Reserve: testReserve, Storage: func(context.Context) (ScratchStorage, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.storage, n.storageErr
	}, LayerBytes: func(_ context.Context, id string) (uint64, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.measured = append(n.measured, id)
		return n.size, n.sizeErr
	}}
	if err := s.Restore(t.Context(), n.tasks); err != nil {
		t.Fatal(err)
	}
	n.o.Egg.Scratch = s
}

func (n *scratchNode) start(t *testing.T) {
	t.Helper()
	m, err := New(context.Background(), n.o)
	if err != nil {
		t.Fatal(err)
	}
	n.m = m
}

// room reports whether another reservation of bytes fits.
func (n *scratchNode) room(t *testing.T, bytes uint64) bool {
	t.Helper()
	err := n.admission.Hold(t.Context(), "probe", bytes)
	n.admission.Unhold("probe")
	return err == nil
}

func (n *scratchNode) install(t *testing.T, reinstall bool) *daemonv1.Command {
	t.Helper()
	c := installCommand(n.spec.GetServerId(), reinstall)
	n.submit(t, c)
	synctest.Wait()
	return c
}

func (n *scratchNode) log(t *testing.T, c *daemonv1.Command) string {
	t.Helper()
	path, err := install.LogPath(n.logs, n.spec.GetServerId(), c.GetCommandId())
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// D68: a writable installer differs from a read-only one in exactly two
// points. The whole request is compared, so a third one cannot slip in.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-60
func TestAttackWritableInstallerRequest(t *testing.T) {
	s := eggSpec()
	build := func(rootfs daemonv1.InstallRootfs) runtime.TaskRequest {
		s := proto.CloneOf(s)
		s.Install.Rootfs = rootfs
		return InstallerRequest(s, "cmd_x", "halvo/test-installer:m2", "/srv/vol", "/state/install.sh", 1<<30, "")
	}
	readOnly, writable := build(daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY), build(daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE)
	if !reflect.DeepEqual(build(daemonv1.InstallRootfs_INSTALL_ROOTFS_UNSPECIFIED), readOnly) {
		t.Error("an unspecified rootfs is not read-only")
	}
	if writable.ReadonlyRootfs || !readOnly.ReadonlyRootfs {
		t.Errorf("read-only rootfs: %v and %v", writable.ReadonlyRootfs, readOnly.ReadonlyRootfs)
	}
	if want := []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID"}; !slices.Equal(writable.CapAdd, want) || !slices.Equal(readOnly.CapAdd, want[:3]) {
		t.Errorf("capabilities %q and %q", writable.CapAdd, readOnly.CapAdd)
	}
	writable.ReadonlyRootfs, writable.CapAdd = readOnly.ReadonlyRootfs, readOnly.CapAdd
	if !reflect.DeepEqual(writable, readOnly) {
		t.Errorf("requests differ:\nwritable  %+v\nread-only %+v", writable, readOnly)
	}
	s.Install.Rootfs = daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE
	if f := FixupRequest(s, "cmd_x", 1, "halvo/test-installer:m2", "/srv/vol", 988, 988); !f.ReadonlyRootfs || !slices.Equal(f.CapAdd, []string{"CHOWN", "DAC_READ_SEARCH"}) {
		t.Errorf("the fixup is not the read-only one: %+v", f)
	}
}

// D69, S-06: an installer is created from the newest spec, which a start may
// have replaced during the pull. What was decided for the old one is decided
// again: the reservation, the image, and whether there is an installer at all.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestAttackSpecChangesDuringThePull(t *testing.T) {
	const other = "halvo/test-other:m2"
	for name, c := range map[string]struct {
		free   uint64
		change func(*daemonv1.ServerSpec)
		code   string // of the install, "" for a running installer
		done   bool
		image  string
		pulls  int
	}{
		"to a writable installer":              {free: testReserve + testScratch, change: func(*daemonv1.ServerSpec) {}, image: "halvo/test-installer:m2", pulls: 1},
		"to a writable installer without room": {free: testReserve + testScratch - 1, change: func(*daemonv1.ServerSpec) {}, code: "disk_reserve_exceeded", done: true, pulls: 1},
		"to another image":                     {free: 100 << 30, change: func(s *daemonv1.ServerSpec) { s.Install.Image = other }, image: other, pulls: 2},
		"to no installer":                      {free: 100 << 30, change: func(s *daemonv1.ServerSpec) { s.Install = nil }, done: true, pulls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newScratchNode(t)
				defer n.close()
				n.o.Policy = testPolicy(n.spec.GetImage(), "halvo/test-installer:m2", other)
				n.boot(t, false)
				n.spec.Install.Rootfs = daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY
				n.spec.Generation = 2
				n.images.mu.Lock()
				n.images.delay, n.images.pulls = 10*time.Second, 0
				n.images.mu.Unlock()
				cmd := installCommand(n.spec.GetServerId(), false)
				cmd.GetInstallServer().Generation = 2
				n.submit(t, cmd)
				synctest.Wait()
				if got := n.result(t, cmd); got.Phase != "pulling" {
					t.Fatalf("%+v", got)
				}
				n.set(c.free, 0, nil)
				n.spec.Install.Rootfs = daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE
				n.spec.Generation = 3
				c.change(n.spec)
				n.submit(t, &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), Action: &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: n.spec.GetServerId(), Generation: 3}}})
				synctest.Sleep(21 * time.Second)
				got, task := n.result(t, cmd), n.tasks.tasks[InstallerName(n.spec.GetServerId(), cmd.GetCommandId())]
				if (got.Phase == "done") != c.done || got.ErrorCode != c.code || (task == nil) != c.done || n.images.pulls != c.pulls {
					t.Fatalf("%+v, installer %+v, %d pulls", got, task, n.images.pulls)
				}
				if task == nil {
					if len(n.tasks.creates) != 0 {
						t.Fatalf("created %v", n.tasks.creates)
					}
					return
				}
				if task.req.ReadonlyRootfs || task.req.Image != c.image {
					t.Fatalf("created from another spec: %+v", task.req)
				}
				if n.room(t, c.free-testReserve-testScratch+1) {
					t.Fatal("a writable installer runs without its reservation")
				}
			})
		})
	}
}

// D69, S-06: a budget that one of the filesystems refuses is reserved on none.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestScratchHoldsAllDisksOrNone(t *testing.T) {
	account := func(free uint64) *runtime.Admission {
		return runtime.NewAdmission(func(context.Context) (uint64, error) { return free, nil }, testReserve, 0)
	}
	unread := errors.New("unread")
	for name, c := range map[string]struct {
		free, inodes uint64
		err, want    error
	}{
		"room on both":                {testReserve + testScratch, testInodes / 20, nil, nil},
		"no space on the second":      {testReserve + testScratch - 1, testInodes, nil, runtime.Failure("disk_reserve_exceeded")},
		"no inodes on the second":     {testReserve + testScratch, testInodes/20 - 1, nil, runtime.Failure("disk_reserve_exceeded")},
		"the second cannot be read":   {testReserve + testScratch, testInodes, unread, unread},
		"no fixed number, no reserve": {testReserve + testScratch, 0, nil, nil},
	} {
		space := func(inodes uint64, err error) func(context.Context) (ScratchSpace, error) {
			total := uint64(testInodes)
			if inodes == 0 {
				total = 0
			}
			return func(context.Context) (ScratchSpace, error) {
				return ScratchSpace{Inodes: inodes, TotalInodes: total}, err
			}
		}
		first, second := account(testReserve+testScratch), account(c.free)
		s := &Scratch{Limit: testScratch, Storage: func(context.Context) (ScratchStorage, error) {
			return ScratchStorage{Disks: []ScratchDisk{{Admission: first, Free: space(testInodes, nil)}, {Admission: second, Free: space(c.inodes, c.err)}}}, nil
		}}
		if err := s.hold(t.Context(), slog.New(slog.DiscardHandler), "cmd_x"); !errors.Is(err, c.want) || s.holds("cmd_x") != (c.want == nil) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if err := first.Hold(t.Context(), "probe", testScratch); (err == nil) != (c.want != nil) {
			t.Errorf("%s: then on the first filesystem: %v", name, err)
		}
	}
}

// D69, S-06: a reservation outlives a Docker that does not answer when the
// daemon resumes the install. Without one, no answer means no install.
//
// Task: TASK-0642 AC-01
// AC: SPEC-0002 AC-61
func TestScratchHoldWithoutAnAnswer(t *testing.T) {
	a := runtime.NewAdmission(func(context.Context) (uint64, error) { return testReserve + testScratch, nil }, testReserve, 0)
	down := errors.New("docker restarts")
	var answer error
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	s := &Scratch{Limit: testScratch, Storage: func(context.Context) (ScratchStorage, error) {
		return ScratchStorage{Disks: []ScratchDisk{{Admission: a, Free: func(context.Context) (ScratchSpace, error) { return ScratchSpace{}, nil }}}}, answer
	}}
	if err := s.hold(t.Context(), log, "cmd_x"); err != nil {
		t.Fatal(err)
	}
	answer = down
	if err := s.hold(t.Context(), log, "cmd_x"); err != nil || !s.holds("cmd_x") || a.Hold(t.Context(), "probe", 1) == nil {
		t.Fatalf("the reservation is lost: %v", err)
	}
	if !strings.Contains(out.String(), "command_id=cmd_x") || !strings.Contains(out.String(), down.Error()) {
		t.Fatalf("nobody is told: %q", out.String())
	}
	if err := s.hold(t.Context(), log, "cmd_y"); !errors.Is(err, down) || s.holds("cmd_y") {
		t.Fatalf("reserved nowhere: %v", err)
	}
}

// D69, S-06: a Docker that is too slow to say where it stores layers fails no
// install, neither at its admission nor when the daemon resumes it. Without the
// reservation the installer does not run, also if Docker has created it after the
// daemon had restored the reservations.
//
// Task: TASK-0759 AC-01
// AC: SPEC-0002 AC-61
func TestScratchWaitsForDocker(t *testing.T) {
	late := fmt.Errorf("%w: Get \"http://docker/info\": %w", runtime.ErrUnanswered, context.DeadlineExceeded)
	for when, resumed := range map[string]bool{"accepted": false, "resumed": true, "resumed, created meanwhile": true} {
		for room, code := range map[uint64]string{testReserve + testScratch: "", testReserve + testScratch - 1: "disk_reserve_exceeded"} {
			t.Run(when+"/"+code, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					n := newScratchNode(t)
					defer n.close()
					docker := n.storage
					if !resumed {
						n.store(docker, late)
					} else {
						point := "before:create_installer"
						if when != "resumed" {
							point = "after:create_installer"
						}
						n.o.Hook = func(at string, _ *store.Command) error {
							if at == point {
								return ErrCrash
							}
							return nil
						}
						n.boot(t, false)
					}
					cmd := n.install(t, false)
					name := InstallerName(n.spec.GetServerId(), cmd.GetCommandId())
					if resumed {
						if err := <-n.m.Errors; !errors.Is(err, ErrCrash) {
							t.Fatal(err)
						}
						n.o.Hook = nil
						// Docker is done with the create only when the reservations are restored.
						created := n.tasks.tasks[name]
						delete(n.tasks.tasks, name)
						if (created != nil) != (when != "resumed") {
							t.Fatalf("created: %+v", created)
						}
						n.restore(t, false)
						if created != nil {
							n.tasks.tasks[name] = created
						}
						docker = n.storage
						n.store(docker, late)
						n.start(t)
					}
					n.set(room, 0, nil)
					synctest.Sleep(30 * time.Second)
					if got := n.result(t, cmd); got.Phase != "applying_install" || slices.Contains(n.tasks.starts, name) {
						t.Fatalf("without an answer: %+v, starts %q", got, n.tasks.starts)
					}
					n.store(docker, nil)
					synctest.Sleep(inspectIntervalMax)
					got := n.result(t, cmd)
					if code != "" {
						if got.Phase != "done" || got.ErrorCode != code || slices.Contains(n.tasks.starts, name) || len(n.tasks.tasks) != 0 {
							t.Fatalf("%+v, starts %q, %d containers", got, n.tasks.starts, len(n.tasks.tasks))
						}
						return
					}
					if got.Phase != "installing" || n.room(t, 1) {
						t.Fatalf("%+v, or it runs without its reservation", got)
					}
					n.tasks.finish(name, 0)
					synctest.Wait()
					if got = n.result(t, cmd); got.Phase != "done" || got.ErrorCode != "" || !n.room(t, testScratch) {
						t.Fatalf("%+v, or the reservation outlived the installer", got)
					}
				})
			})
		}
	}
}

// D69, S-06: also with a slow Docker, and however the install ends, the budget
// is reserved until the installer is gone.
//
// Task: TASK-0759 AC-03
// AC: SPEC-0002 AC-61
func TestScratchUntilASlowInstallerIsGone(t *testing.T) {
	const takes = 5 * time.Minute
	for _, verb := range []string{"create", "start"} {
		for _, end := range []string{"limit", "quarantine", "delete"} {
			t.Run(verb+"/"+end, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					n := newScratchNode(t)
					defer n.close()
					docker := newSlowTasks(n.tasks, map[string][]dockerCall{verb + " installer": {{takes: takes}}})
					defer close(docker.end)
					n.m.Close()
					n.o.Egg.Tasks = docker
					n.start(t)
					const all = 100<<30 - testReserve
					cmd := n.install(t, false)
					synctest.Sleep(5 * time.Second)
					if n.room(t, all) {
						t.Fatal("nothing is reserved")
					}
					switch end {
					case "quarantine":
						n.m.Quarantine(t.Context())
					case "delete":
						n.submit(t, lifecycleCommand(n.spec.GetServerId(), "delete", 0))
					}
					synctest.Sleep(takes - time.Minute)
					if got := n.result(t, cmd); got.Phase != "done" {
						t.Fatalf("%+v", got)
					}
					if verb == "start" && n.room(t, all) {
						t.Fatal("released while Docker has the container")
					}
					synctest.Sleep(time.Minute + removeIntervalMax)
					if left := docker.left(); len(left) != 0 || !n.room(t, all) {
						t.Fatalf("left %q, or still reserved", left)
					}
				})
			})
		}
	}
}

// D69, S-06: the budget is reserved at the admission of an install, counts
// against the disk reserve, and stays reserved until the installer is gone.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestAttackScratchReservation(t *testing.T) {
	for name, c := range map[string]struct{ free, inodes uint64 }{
		"no room, no install":   {testReserve + testScratch - 1, testInodes},
		"no inodes, no install": {testReserve + testScratch, testInodes/20 - 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newScratchNode(t)
				defer n.close()
				n.send(t, "start")
				synctest.Wait()
				pulls := n.images.pulls
				n.mu.Lock()
				n.inodes = c.inodes
				n.mu.Unlock()
				n.set(c.free, 0, nil)
				cmd := n.install(t, true)
				if got := n.result(t, cmd); got.ErrorCode != "disk_reserve_exceeded" {
					t.Fatalf("%+v", got)
				}
				if n.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || len(n.tasks.creates) != 0 || n.images.pulls != pulls {
					t.Fatalf("the refused install had effects: state %v, containers %v", n.state(t), n.tasks.creates)
				}
			})
		})
	}
	t.Run("until the installer is removed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := newScratchNode(t)
			defer n.close()
			free := uint64(testReserve + 2*testScratch)
			n.set(free, 0, nil)
			c := n.install(t, false)
			if n.room(t, testScratch+1) || !n.room(t, testScratch-1<<30) {
				t.Fatal("the budget is not reserved")
			}
			n.tasks.mu.Lock()
			n.tasks.refuseRemove = true
			n.tasks.mu.Unlock()
			n.tasks.finish(InstallerName(n.spec.GetServerId(), c.GetCommandId()), 0)
			synctest.Wait()
			if got := n.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
				t.Fatalf("%+v", got)
			}
			if n.room(t, testScratch+1) {
				t.Fatal("released although the container still exists")
			}
			n.tasks.mu.Lock()
			n.tasks.refuseRemove = false
			n.tasks.mu.Unlock()
			synctest.Sleep(ScratchInterval)
			if len(n.tasks.tasks) != 0 || !n.room(t, testScratch+1) {
				t.Fatalf("not released after the removal: %d containers", len(n.tasks.tasks))
			}
		})
	})
	t.Run("not for a read-only installer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := newScratchNode(t)
			defer n.close()
			n.spec.Install.Rootfs = daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY
			n.spec.Generation = 2
			n.set(testReserve+testScratch-1, testScratch+1, nil)
			c := installCommand(n.spec.GetServerId(), false)
			c.GetInstallServer().Generation = 2
			n.submit(t, c)
			synctest.Wait()
			synctest.Sleep(3 * ScratchInterval)
			if got := n.result(t, c); got.Phase != "installing" || n.measurements() != 0 {
				t.Fatalf("%+v, %d measurements", got, n.measurements())
			}
		})
	})
}

// D69: an installer that Docker does not bound is measured from its start and
// killed within one interval of crossing its budget or the host reserve. An
// answer that Docker does not give counts as over the budget after a while.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestAttackInstallerFillsTheDataRoot(t *testing.T) {
	const free = 100 << 30
	for name, c := range map[string]struct {
		free, inodes, size uint64
		err                error
		within             time.Duration
	}{
		"over the budget":             {free, testInodes, testScratch + 1, nil, ScratchInterval},
		"below the reserve":           {testReserve - 1, testInodes, 0, nil, 250 * time.Millisecond},
		"below the reserve of inodes": {free, testInodes/20 - 1, 0, nil, 250 * time.Millisecond},
		"size stays unknown":          {free, testInodes, 0, errors.New("docker does not answer"), scratchUnknown + ScratchInterval},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newScratchNode(t)
				defer n.close()
				cmd := n.install(t, false)
				n.mu.Lock()
				n.inodes = testInodes / 20
				n.mu.Unlock()
				n.set(testReserve, testScratch, nil)
				synctest.Sleep(ScratchInterval*3 + time.Second)
				// The size is read when it starts and every 5 s, the space at the
				// admission, when it starts and every 250 ms.
				if got := n.result(t, cmd); got.Phase != "installing" || n.measurements() != 4 || n.looks != 66 {
					t.Fatalf("within the budget: %+v after %d measurements and %d looks at the space", got, n.measurements(), n.looks)
				}
				n.set(c.free, c.size, c.err)
				n.mu.Lock()
				n.inodes = c.inodes
				n.mu.Unlock()
				synctest.Sleep(c.within)
				got := n.result(t, cmd)
				if got.Phase != "done" || got.ErrorCode != "install_failed" || n.tasks.kills != 1 {
					t.Fatalf("%+v, %d kills", got, n.tasks.kills)
				}
				if !slices.Contains(got.Install.LogTail, install.ScratchMarker) || !strings.Contains(n.log(t, cmd), install.ScratchMarker+"\n") {
					t.Fatalf("no marker: %q", got.Install.LogTail)
				}
				if len(n.tasks.tasks) != 0 || len(n.tasks.creates) != 1 || n.free > testReserve && !n.room(t, free-2*testReserve) {
					t.Fatalf("left behind: %v, created %v", n.tasks.tasks, n.tasks.creates)
				}
			})
		})
	}
	t.Run("already over it at the first look", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := newScratchNode(t)
			defer n.close()
			n.set(free, testScratch+1, nil)
			if got := n.result(t, n.install(t, false)); got.ErrorCode != "install_failed" || n.measurements() != 1 {
				t.Fatalf("%+v after %d measurements", got, n.measurements())
			}
		})
	})
	t.Run("a short silence of Docker is no reason", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := newScratchNode(t)
			defer n.close()
			cmd := n.install(t, false)
			n.set(free, 0, errors.New("docker restarts"))
			synctest.Sleep(scratchUnknown - ScratchInterval)
			n.set(free, 1, nil)
			synctest.Sleep(10 * scratchUnknown / ScratchInterval)
			synctest.Sleep(ScratchInterval)
			if got := n.result(t, cmd); got.Phase != "installing" {
				t.Fatalf("%+v", got)
			}
			n.tasks.finish(InstallerName(n.spec.GetServerId(), cmd.GetCommandId()), 0)
			synctest.Wait()
			if got := n.result(t, cmd); got.Phase != "done" || got.ErrorCode != "" || strings.Contains(n.log(t, cmd), install.ScratchMarker) {
				t.Fatalf("%+v", got)
			}
		})
	})
}

// D69: the kernel bounds the layer, but not the files that Docker mounts over
// /etc. So an installer is measured in kernel mode, too. A layer that is full
// and what Docker itself put into those files are within the budget.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestAttackScratchKernelMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newScratchNode(t)
		defer n.close()
		n.boot(t, true)
		n.set(100<<30, testScratch+1<<20, nil)
		c := n.install(t, false)
		synctest.Sleep(3 * ScratchInterval)
		task := n.tasks.tasks[InstallerName(n.spec.GetServerId(), c.GetCommandId())]
		if got := n.result(t, c); got.Phase != "installing" || n.measurements() != 4 || task == nil || task.req.ScratchBytes != testScratch {
			t.Fatalf("%+v, %d measurements, %+v", got, n.measurements(), task)
		}
		n.set(100<<30, testScratch+1<<20+1, nil)
		synctest.Sleep(ScratchInterval)
		if got := n.result(t, c); got.ErrorCode != "install_failed" || !slices.Contains(got.Install.LogTail, install.ScratchMarker) {
			t.Fatalf("beside its layer the installer has no limit: %+v", got)
		}
	})
}

// D69, S-06: Docker's store can change with an upgrade while the daemon runs.
// A limit that the old store enforced means nothing to the new one, which may
// accept the size and ignore it, so the next installer is measured. The
// reservation of an installer ends on the filesystem where it was made.
//
// Task: TASK-0642 AC-01
// AC: SPEC-0002 AC-61
func TestAttackScratchAfterADockerUpgrade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newScratchNode(t)
		defer n.close()
		n.boot(t, true)
		n.set(testReserve+2*testScratch, 0, nil)
		old := n.install(t, false)
		oldName := InstallerName(n.spec.GetServerId(), old.GetCommandId())
		if n.tasks.tasks[oldName].req.ScratchBytes != testScratch {
			t.Fatal("the kernel does not limit the first installer")
		}
		other := runtime.NewAdmission(n.freeSpace, testReserve, 0)
		if err := other.Hold(t.Context(), scratchKey(old.GetCommandId()), 2*testScratch); err != nil {
			t.Fatal(err)
		}
		n.store(ScratchStorage{Disks: []ScratchDisk{{Admission: other, Free: n.space}}}, nil)
		n.tasks.finish(oldName, 0)
		synctest.Wait()
		if got := n.result(t, old); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("%+v", got)
		}
		if !n.room(t, 2*testScratch) || other.Hold(t.Context(), "probe", 1) == nil {
			t.Fatal("the reservation was not released where it was made")
		}
		other.Unhold(scratchKey(old.GetCommandId()))

		c := n.install(t, true)
		task := n.tasks.tasks[InstallerName(n.spec.GetServerId(), c.GetCommandId())]
		if task == nil || task.req.ScratchBytes != 0 || n.measurements() == 0 {
			t.Fatalf("not measured in the new store: %+v, %d measurements", task, n.measurements())
		}
		if !n.room(t, 2*testScratch) || other.Hold(t.Context(), "probe", testScratch+1) == nil {
			t.Fatal("the budget is not reserved on the new filesystem")
		}
		n.set(100<<30, testScratch+1, nil)
		synctest.Sleep(ScratchInterval)
		if got := n.result(t, c); got.ErrorCode != "install_failed" || !slices.Contains(got.Install.LogTail, install.ScratchMarker) {
			t.Fatalf("%+v", got)
		}
	})
	// The layer is created in the store of that moment, so the reservation of
	// the admission moves there, or the installer is not created.
	for name, full := range map[string]bool{"during the pull": false, "during the pull, to a full disk": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newScratchNode(t)
				defer n.close()
				n.set(testReserve+testScratch, 0, nil)
				n.images.mu.Lock()
				n.images.delay = 10 * time.Second
				n.images.mu.Unlock()
				c := n.install(t, false)
				if n.room(t, 1) {
					t.Fatal("no reservation at the admission")
				}
				space := uint64(testReserve + testScratch)
				if full {
					space--
				}
				free := func(context.Context) (uint64, error) { return space, nil }
				other := runtime.NewAdmission(free, testReserve, 0)
				n.store(ScratchStorage{Disks: []ScratchDisk{{Admission: other, Free: func(context.Context) (ScratchSpace, error) { return ScratchSpace{Bytes: space}, nil }}}}, nil)
				synctest.Sleep(11 * time.Second)
				got := n.result(t, c)
				if !n.room(t, testScratch) {
					t.Fatalf("still reserved in the old store: %+v", got)
				}
				if full {
					if got.ErrorCode != "disk_reserve_exceeded" || len(n.tasks.creates) != 0 {
						t.Fatalf("%+v, created %v", got, n.tasks.creates)
					}
					return
				}
				if got.Phase != "installing" || other.Hold(t.Context(), "probe", 1) == nil {
					t.Fatalf("not reserved in the new store: %+v", got)
				}
			})
		})
	}
}

// D69, D38: neither the reservation nor the measurement ends with the daemon.
// Its container decides about the budget: one that Docker does not bound has
// that of the daemon, even if that came back in kernel mode, and one with a
// limit keeps it and the reservation it was created with.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestAttackScratchAcrossADaemonRestart(t *testing.T) {
	for _, kernel := range []bool{false, true} {
		t.Run(map[bool]string{false: "back in measured mode", true: "back in kernel mode"}[kernel], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newScratchNode(t)
				defer n.close()
				c := n.install(t, false)
				n.m.Close()
				before := n.measurements()
				// While the daemon was away the disk filled up: there is no room
				// for a new reservation, and the old one still counts.
				n.set(testReserve+1, 1, nil)
				n.boot(t, kernel)
				synctest.Wait()
				if got := n.result(t, c); got.Phase != "installing" || n.measurements() != before+1 {
					t.Fatalf("%+v, %d measurements at once", got, n.measurements()-before)
				}
				n.set(testReserve+testScratch, 1, nil)
				if n.room(t, 1) {
					t.Fatal("the reservation did not survive the restart")
				}
				n.set(testReserve+testScratch, testScratch+1, nil)
				synctest.Sleep(ScratchInterval)
				if got := n.result(t, c); got.ErrorCode != "install_failed" || !slices.Contains(got.Install.LogTail, install.ScratchMarker) {
					t.Fatalf("%+v", got)
				}
				if !n.room(t, testScratch) {
					t.Fatal("the reservation outlived the installer")
				}
			})
		})
	}
	t.Run("over the budget while the daemon was away", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := newScratchNode(t)
			defer n.close()
			c := n.install(t, false)
			n.m.Close()
			n.set(100<<30, testScratch+1, nil)
			n.boot(t, false)
			synctest.Wait()
			if got := n.result(t, c); got.ErrorCode != "install_failed" || !slices.Contains(got.Install.LogTail, install.ScratchMarker) {
				t.Fatalf("%+v", got)
			}
		})
	})
	t.Run("a limit of the kernel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := newScratchNode(t)
			defer n.close()
			n.boot(t, true)
			c := n.install(t, false)
			n.m.Close()
			n.tasks.tasks[InstallerName(n.spec.GetServerId(), c.GetCommandId())].req.ScratchBytes = 2 * testScratch // --installer-scratch was larger
			n.boot(t, false)
			synctest.Wait()
			n.set(testReserve+2*testScratch, 2*testScratch, nil)
			synctest.Sleep(3 * ScratchInterval)
			if got := n.result(t, c); got.Phase != "installing" || n.room(t, 1) {
				t.Fatalf("%+v", got)
			}
			n.set(testReserve+2*testScratch, 2*testScratch+1<<20+1, nil)
			synctest.Sleep(ScratchInterval)
			if got := n.result(t, c); got.ErrorCode != "install_failed" || !slices.Contains(got.Install.LogTail, install.ScratchMarker) {
				t.Fatalf("%+v", got)
			}
		})
	})
	for name, st := range map[string]*runtime.TaskState{"an installer that cannot be inspected": nil, "an installer in an unknown state": {Status: runtime.TaskUnknown}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newScratchNode(t)
				defer n.close()
				c := n.install(t, false)
				n.m.Close()
				a := runtime.NewAdmission(n.freeSpace, testReserve, 0)
				s := &Scratch{Limit: testScratch, Storage: func(context.Context) (ScratchStorage, error) {
					return ScratchStorage{Disks: []ScratchDisk{{Admission: a}}}, nil
				}}
				if err := s.Restore(t.Context(), blindTasks{n.tasks, st}); err != nil || !s.holds(c.GetCommandId()) {
					t.Fatalf("no reservation, %v", err)
				}
				n.set(testReserve+testScratch, 0, nil)
				if err := a.Hold(t.Context(), "probe", 1); err == nil {
					t.Fatal("the budget is not reserved")
				}
			})
		})
	}
	t.Run("an installer whose command is done", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := newScratchNode(t)
			defer n.close()
			c := n.install(t, false)
			n.tasks.mu.Lock()
			n.tasks.refuseRemove = true
			n.tasks.mu.Unlock()
			n.tasks.finish(InstallerName(n.spec.GetServerId(), c.GetCommandId()), 1)
			synctest.Wait()
			n.m.Close()
			n.tasks.mu.Lock()
			n.tasks.refuseRemove = false
			n.tasks.mu.Unlock()
			n.boot(t, false)
			n.set(testReserve+testScratch, 0, nil)
			if len(n.tasks.tasks) != 0 || !n.room(t, testScratch) {
				t.Fatalf("%d containers left, or their reservation", len(n.tasks.tasks))
			}
		})
	})
}

// blindTasks lists containers, but knows no more of any than st.
type blindTasks struct {
	*fakeTasks
	st *runtime.TaskState
}

func (b blindTasks) InspectTask(context.Context, string) (*runtime.TaskState, error) {
	if b.st == nil {
		return nil, errors.New("docker does not answer")
	}
	return b.st, nil
}

// D69: a daemon without a budget creates no writable installer, and it does
// not turn one into a read-only installer either.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestAttackNoScratchNoWritableInstaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newScratchNode(t)
		defer n.close()
		for name, s := range map[string]*Scratch{
			"none":           nil,
			"no limit":       {Storage: n.o.Egg.Scratch.Storage, LayerBytes: n.o.Egg.Scratch.LayerBytes},
			"no storage":     {Limit: 1, LayerBytes: n.o.Egg.Scratch.LayerBytes},
			"no disk":        {Limit: 1, Storage: func(context.Context) (ScratchStorage, error) { return ScratchStorage{Kernel: true}, nil }, LayerBytes: n.o.Egg.Scratch.LayerBytes},
			"no measurement": {Limit: 1, Storage: n.o.Egg.Scratch.Storage},
			"no answer":      {Limit: 1, Storage: func(context.Context) (ScratchStorage, error) { return n.storage, errors.New("docker restarts") }, LayerBytes: n.o.Egg.Scratch.LayerBytes},
		} {
			n.m.options.Egg.Scratch = s
			if got := n.result(t, n.install(t, false)); got.ErrorCode != "runtime_failed" || len(n.tasks.creates) != 0 {
				t.Errorf("%s: %+v, created %v", name, got, n.tasks.creates)
			}
		}
	})
}
