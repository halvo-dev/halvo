package fileops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// put writes files below the server's data directory.
func (h *harness) put(names ...string) {
	h.t.Helper()
	for _, n := range names {
		p := filepath.Join(h.data, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(n), 0o600); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (h *harness) exists(name string) bool {
	h.t.Helper()
	_, err := os.Lstat(filepath.Join(h.data, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		h.t.Fatal(err)
	}
	return err == nil
}

// deny installs the file denylist of the server's egg.
func (h *harness) deny(patterns ...string) {
	h.t.Helper()
	list, err := fs.CompileDenylist(patterns)
	if err != nil {
		h.t.Fatal(err)
	}
	source := fs.NewDenylistSource()
	source.Set(list)
	h.reopenRoot(fs.Config{Denylist: source})
}

func (h *harness) reopenRoot(cfg fs.Config) {
	h.t.Helper()
	if err := h.root.Close(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	cfg.QuotaBytes, cfg.Options, cfg.RecoveryDir, cfg.TempManifest, cfg.RootID = 64<<20, fs.Options{Owner: testOwner(), MinFreeBytes: 1}, h.recovery, h.db.Manifest(), h.serverID
	root, err := fs.New(context.Background(), h.data, cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	h.root, h.m.Roots = root, oneRoot{id: h.serverID, root: root}
}

// Every path is refused, reported and counted on its own, in request order,
// and never stops the ones after it. Nothing outside the root is touched.
//
// Task: TASK-0622 AC-01 AC-02
func TestAttackDeleteFiles(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.deny("secret.yml", "keys/")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "victim"), []byte("other tenant"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.put("logs/a.log", "logs/b/c.log", "secret.yml", "world/secret.yml", "world/keys/id", "world/r/1.mca", "link/in/x", "last.txt")
	for link, target := range map[string]string{"out": outside, "file-out": filepath.Join(outside, "victim"), "link/up": "../..", "to-secret": "secret.yml"} {
		if err := os.Symlink(target, filepath.Join(h.data, link)); err != nil {
			t.Fatal(err)
		}
	}
	ok := func(n int64) DeletedPath { return DeletedPath{Deleted: n} }
	refused := func(c apierrors.Code) DeletedPath { return DeletedPath{Code: c} }
	invalid := refused(apierrors.ValidationFailed)
	cases := []struct {
		path string
		want DeletedPath
	}{
		{"logs", ok(4)},
		{"logs", refused(apierrors.NotFound)},
		{"..", invalid},
		{"../recovery", invalid},
		{"world/../../recovery", invalid},
		{outside, invalid},
		{"/etc/passwd", invalid},
		{"a\x00b", invalid},
		{"\xff\xfe", invalid},
		{strings.Repeat("a/", 1024) + "b", invalid},
		{".", invalid},
		{"/", invalid},
		{"", invalid},
		{"out/victim", refused(apierrors.FileTypeUnsupported)},
		{"link/up/recovery", refused(apierrors.FileTypeUnsupported)},
		// A link is deleted as a link, its target stays.
		{"out", ok(1)},
		{"file-out", ok(1)},
		{"to-secret", ok(1)},
		{"secret.yml", refused(apierrors.FileDenied)},
		{"world/keys/id", refused(apierrors.FileDenied)},
		// Denied descendants stay with their ancestors (SPEC-0014 D77).
		{"world", DeletedPath{Code: apierrors.FileDenied, Partial: true, Deleted: 2, Kept: 2}},
		{"nothing/here", refused(apierrors.NotFound)},
		{"last.txt", ok(1)},
	}
	paths := make([]string, len(cases))
	for i, c := range cases {
		paths[i] = c.path
	}
	got, err := h.m.DeleteFiles(t.Context(), h.serverID, paths)
	if err != nil || len(got) != len(cases) {
		t.Fatal(got, err)
	}
	for i, c := range cases {
		if got[i] != c.want {
			t.Errorf("%d %.40q: %+v, want %+v", i, c.path, got[i], c.want)
		}
	}
	for name, want := range map[string]bool{"secret.yml": true, "world/secret.yml": true, "world/keys/id": true, "world/r": false, "logs": false, "link/in/x": true, "last.txt": false} {
		if h.exists(name) != want {
			t.Error(name, !want)
		}
	}
	if info, err := os.Lstat(filepath.Join(outside, "victim")); err != nil || info.Size() != int64(len("other tenant")) {
		t.Fatal("a file outside the root changed", err)
	}
	if _, err = os.Stat(h.recovery); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.logs.String(), "secret.yml") {
		t.Fatal("a path is logged", h.logs)
	}
}

// A directory that is swapped with a link out of the root while it is deleted
// never leads outside.
//
// Task: TASK-0622 AC-02
func TestAttackDeleteFilesSwap(t *testing.T) {
	h := newHarness(t, 64<<20)
	outside := t.TempDir()
	var victims []string
	for _, n := range []string{"a", "sub/b"} {
		p := filepath.Join(outside, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		victims = append(victims, p)
	}
	live, parked, link := filepath.Join(h.data, "live"), filepath.Join(h.data, "parked"), filepath.Join(h.data, "evil")
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
			}
			// The container owns the tree: it moves the directory away and
			// puts a link in its place.
			_ = os.Rename(live, parked)
			_ = os.Symlink(outside, link)
			_ = os.Rename(link, live)
			_ = os.Remove(live)
			_ = os.Rename(parked, live)
		}
	}()
	for range 300 {
		_ = os.MkdirAll(filepath.Join(live, "sub", "deep"), 0o700)
		_ = os.WriteFile(filepath.Join(live, "sub", "b"), nil, 0o600)
		got, err := h.m.DeleteFiles(t.Context(), h.serverID, []string{"live/sub", "live/a", "live"})
		if err != nil || len(got) != 3 {
			t.Fatal(got, err)
		}
	}
	close(stop)
	<-stopped
	for _, p := range victims {
		if _, err := os.Stat(p); err != nil {
			t.Fatal("deleted outside the root", err)
		}
	}
}

// The deadline ends the work, every remaining path says so; a canceled
// context (daemon stop, server deletion) ends it without an outcome.
//
// Task: TASK-0622 AC-06
func TestDeleteFilesDeadlineAndCancel(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.put("a", "b")
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	got, err := h.m.DeleteFiles(expired, h.serverID, []string{"a", "..", "b"})
	want := []DeletedPath{{Code: apierrors.FileLimitExceeded}, {Code: apierrors.ValidationFailed}, {Code: apierrors.FileLimitExceeded}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatal(got, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err = h.m.DeleteFiles(canceled, h.serverID, []string{"a", "b"}); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatal(got, err)
	}
	if !h.exists("a") || !h.exists("b") {
		t.Fatal("deleted after the end")
	}
}

// waitingRoots blocks Acquire, to observe a deletion that holds the server.
type waitingRoots struct {
	Roots
	entered, release chan struct{}
}

func (w waitingRoots) Acquire(ctx context.Context, id string) (*fs.Root, func(), error) {
	close(w.entered)
	<-w.release
	return w.Roots.Acquire(ctx, id)
}

// The server's deletion, a restore and a transfer wait for a running file
// deletion and refuse a later one; a fenced root refuses each path.
//
// Task: TASK-0622 AC-02
func TestAttackDeleteFilesFences(t *testing.T) {
	for name, drain := range map[string]func(*harness, context.Context) error{
		"server deletion":     func(h *harness, ctx context.Context) error { return h.m.CancelServer(ctx, h.serverID) },
		"restore or transfer": func(h *harness, ctx context.Context) error { return h.m.DrainRestore(ctx, h.serverID) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 64<<20)
			h.put("a")
			w := waitingRoots{Roots: h.m.Roots, entered: make(chan struct{}), release: make(chan struct{})}
			h.m.Roots = w
			deleted := make(chan error, 1)
			go func() {
				got, err := h.m.DeleteFiles(context.Background(), h.serverID, []string{"a"})
				if err == nil && (len(got) != 1 || got[0] != DeletedPath{Deleted: 1}) {
					err = errors.New("unexpected outcome")
				}
				deleted <- err
			}()
			<-w.entered
			// With a canceled context the drain fails only if it has to wait.
			canceled, cancel := context.WithCancel(t.Context())
			cancel()
			if err := drain(h, canceled); !errors.Is(err, context.Canceled) {
				t.Fatal("did not wait for the deletion", err)
			}
			close(w.release)
			if err := <-deleted; err != nil {
				t.Fatal(err)
			}
			if err := drain(h, t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}

	h := newHarness(t, 64<<20)
	h.put("a")
	h.m.Fenced = func(context.Context, string) bool { return true }
	if _, err := h.m.DeleteFiles(t.Context(), h.serverID, []string{"a"}); runtime.Code(err) != "server_restoring" {
		t.Fatal(err)
	}
	h.m.Fenced = nil
	gate := fs.NewRepairGate()
	h.reopenRoot(fs.Config{Gate: gate})
	fence, err := gate.AcquireFence(t.Context(), "rst-x", h.root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := h.m.DeleteFiles(t.Context(), h.serverID, []string{"a"})
	if err != nil || len(got) != 1 || got[0] != (DeletedPath{Code: apierrors.ServerBusy}) {
		t.Fatal(got, err)
	}
	fence.Release()
	if err = h.m.CancelServer(t.Context(), h.serverID); err != nil {
		t.Fatal(err)
	}
	if _, err = h.m.DeleteFiles(t.Context(), h.serverID, []string{"a"}); !errors.Is(err, ErrDeleting) {
		t.Fatal(err)
	}
	if !h.exists("a") {
		t.Fatal("deleted behind a fence")
	}
}

// An unexpected error is logged with its cause, but without the name that the
// server's owner gave the file.
//
// Task: TASK-0622
func TestDeleteFilesLogsNoPath(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.put("private-customer-name/a")
	if err := h.root.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := h.m.DeleteFiles(t.Context(), h.serverID, []string{"private-customer-name"})
	if err != nil || len(got) != 1 || got[0].Code != apierrors.Internal {
		t.Fatal(got, err)
	}
	if log := h.logs.String(); strings.Contains(log, "private-customer-name") || !strings.Contains(log, "file deletion failed") || !strings.Contains(log, fs.ErrClosed.Error()) {
		t.Fatal(log)
	}
}
