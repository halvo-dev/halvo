package platform

import (
	"context"
	"sync"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/sftp"
)

type sftpModeRecorder struct {
	mu     sync.Mutex
	modes  []bool
	access []sftp.Access
}

func (r *sftpModeRecorder) SetAccess(a sftp.Access) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.access = append(r.access, a)
}

func (r *sftpModeRecorder) currentAccess(t *testing.T) sftp.Access {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.access) == 0 {
		t.Fatal("SFTP access never set")
	}
	return r.access[len(r.access)-1]
}

func (r *sftpModeRecorder) SetReadOnly(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.modes = append(r.modes, on)
}

func (r *sftpModeRecorder) current(t *testing.T) bool {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.modes) == 0 {
		t.Fatal("SFTP mode never set")
	}
	return r.modes[len(r.modes)-1]
}

// SPEC-0010 AC-05 (D29, D46; SPEC-0007 D67): NodeSettings.sftp_read_only
// reaches the SFTP server through Hello, ApplyNodeSettings and the
// GetServer/UpdateResources snapshots; a stale revision changes nothing; a
// restarted daemon starts in the stored mode before any Hello.
// AC: SPEC-0010 AC-05
func TestSftpReadOnlyFollowsNodeSettings(t *testing.T) {
	c, _, db := settingsHarness(t)
	mode := &sftpModeRecorder{}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(c.attachSftp(t.Context(), mode))
	if mode.current(t) {
		t.Fatal("fresh node starts read-only")
	}
	settings := func(revision uint64, readOnly bool) *daemonv1.NodeSettings {
		return &daemonv1.NodeSettings{SettingsRevision: revision, ReservedSharedCores: 1, MemoryReserveMib: 512, SftpReadOnly: readOnly}
	}
	must(c.Hello(t.Context(), settings(1, true)))
	if !mode.current(t) {
		t.Fatal("Hello did not switch to read-only")
	}
	manager, err := server.New(t.Context(), server.Options{Store: db, Runtime: settingsRuntime{}, Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 40, nil }, 1<<30, 1<<20), GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
		t.Error("node command fetched server")
		return nil, runtime.Failure("not_found")
	}, NodeSettings: c.Outcome})
	must(err)
	defer manager.Close()
	reply, err := manager.Submit(t.Context(), settingsPush(settings(2, false)))
	must(err)
	if reply.GetCommandResult().GetNodeSettings().GetSettingsRevision() != 2 || mode.current(t) {
		t.Fatal("ApplyNodeSettings did not switch read-only off", reply)
	}
	reply, err = manager.Submit(t.Context(), settingsPush(settings(3, true)))
	must(err)
	if reply.GetCommandResult().GetNodeSettings().GetSettingsRevision() != 3 || !mode.current(t) {
		t.Fatal("ApplyNodeSettings did not switch read-only on", reply)
	}
	// Stale snapshots on every path keep read-only on.
	must(c.Hello(t.Context(), settings(2, false)))
	must(c.Snapshot(t.Context(), settings(2, false))) // GetServer, UpdateResources
	if _, err = manager.Submit(t.Context(), settingsPush(settings(1, false))); err != nil {
		t.Fatal(err)
	}
	if !mode.current(t) {
		t.Fatal("a stale snapshot turned read-only off")
	}
	// A newer GetServer/UpdateResources snapshot applies like a push.
	must(c.Snapshot(t.Context(), settings(4, false)))
	if mode.current(t) {
		t.Fatal("snapshot did not switch read-only off")
	}
	must(c.Snapshot(t.Context(), settings(5, true)))

	// Restart: a new controller on the same store starts read-only.
	restarted := &nodeSettingsController{db: db, guard: c.guard}
	again := &sftpModeRecorder{}
	must(restarted.attachSftp(t.Context(), again))
	if !again.current(t) {
		t.Fatal("restarted daemon is writable before Hello")
	}
}

// TestSftpAccessFollowsNodeSettings: the limits and key-only mode of the
// node settings reach the SFTP server on every path, unset values as 0 (the
// defaults); a stale revision changes nothing; a restarted daemon has them
// before any Hello, so no password login slips in.
// Task: TASK-0574 AC-01, AC-03
func TestSftpAccessFollowsNodeSettings(t *testing.T) {
	c, _, db := settingsHarness(t)
	mode := &sftpModeRecorder{}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	want := func(r *sftpModeRecorder, a sftp.Access) {
		t.Helper()
		if got := r.currentAccess(t); got != a {
			t.Fatalf("access %+v, want %+v", got, a)
		}
	}
	settings := func(revision uint64, sessions, preAuth uint32, keyOnly bool) *daemonv1.NodeSettings {
		return &daemonv1.NodeSettings{SettingsRevision: revision, ReservedSharedCores: 1, MemoryReserveMib: 512,
			SftpMaxSessionsPerUserServer: &sessions, SftpMaxAuthenticatingConnectionsPerIp: &preAuth, SftpKeyOnly: &keyOnly}
	}
	must(c.attachSftp(t.Context(), mode))
	want(mode, sftp.Access{})
	must(c.Hello(t.Context(), settings(1, 10, 20, true)))
	want(mode, sftp.Access{SessionsPerUserServer: 10, PreAuthPerIP: 20, KeyOnly: true})
	_, err := c.Outcome(t.Context(), settings(3, 1, 256, true)) // ApplyNodeSettings
	must(err)
	want(mode, sftp.Access{SessionsPerUserServer: 1, PreAuthPerIP: 256, KeyOnly: true})
	must(c.Snapshot(t.Context(), settings(2, 128, 1, false))) // stale
	want(mode, sftp.Access{SessionsPerUserServer: 1, PreAuthPerIP: 256, KeyOnly: true})

	restarted := &nodeSettingsController{db: db, guard: c.guard}
	again := &sftpModeRecorder{}
	must(restarted.attachSftp(t.Context(), again))
	want(again, sftp.Access{SessionsPerUserServer: 1, PreAuthPerIP: 256, KeyOnly: true})

	// A panel that sends no value (NodeLink below v1.12, or the default).
	must(c.Snapshot(t.Context(), &daemonv1.NodeSettings{SettingsRevision: 4, ReservedSharedCores: 1, MemoryReserveMib: 512}))
	want(mode, sftp.Access{})
}
