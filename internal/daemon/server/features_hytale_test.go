package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/store"
)

const hytaleURL = "https://oauth.accounts.hytale.com/oauth2/device/verify?user_code="

func codeEvents(queue <-chan ws.ServerMessage) []string {
	got := []string{}
	for len(queue) > 0 {
		if m, ok := (<-queue).(ws.ServerFeatureDetected); ok && m.Params != nil {
			got = append(got, string(m.Feature)+" "+m.Params.UserCode)
		}
	}
	return got
}

// A server whose ServerSpec.features enables hytale_oauth reports its sign-in
// code to the console clients: live, to a late one, after a daemon restart,
// and no longer after the next start. The code is in no structured log and in
// nothing the daemon stores, which includes every event, command result and
// activity entry it reports to the panel (S-13).
// Task: TASK-0572 AC-01 AC-02
// AC: SPEC-0013 AC-08
func TestHytaleCodeReachesOnlyTheConsole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		h := newHarness(t, true)
		h.close()
		var err error
		if h.s, err = store.Open(context.Background(), dir, 1); err != nil {
			t.Fatal(err)
		}
		var logs syncBuffer
		logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		// The console package has no logger of its own: catch the default one too.
		previous := slog.Default()
		slog.SetDefault(logger)
		defer slog.SetDefault(previous)
		h.o.Store, h.o.Logger = h.s, logger
		getSpec, failSpec := h.o.GetSpec, false
		h.o.GetSpec = func(ctx context.Context, id string) (*daemonv1.ServerSpec, error) {
			if failSpec {
				return nil, errors.New("get spec: panel unreachable")
			}
			return getSpec(ctx, id)
		}
		h.o.Activity = &activity.Recorder{Sink: h.s, Logger: logger}
		if h.m, err = New(context.Background(), h.o); err != nil {
			t.Fatal(err)
		}
		defer h.close()
		h.spec.Features = []daemonv1.EggFeature{daemonv1.EggFeature_EGG_FEATURE_HYTALE_OAUTH}
		h.send(t, "create")
		h.send(t, "start")
		p, _ := h.m.Pipeline(h.spec.GetServerId())
		_, _, live, release := p.Subscribe()
		h.rt.emit("[AuthManager] Or visit: " + hytaleURL + "SECR-ETA1")
		h.rt.emit("[AuthManager] Or visit: " + hytaleURL + "SECR-ETA1")
		synctest.Wait()
		want := []string{"hytale_oauth SECR-ETA1"}
		if got := codeEvents(live); !slices.Equal(got, want) {
			t.Fatal("live", got)
		}
		release()

		h.m.Close()
		synctest.Sleep(time.Second)
		if h.m, err = New(context.Background(), h.o); err != nil {
			t.Fatal(err)
		}
		p, _ = h.m.Pipeline(h.spec.GetServerId())
		_, _, live, release = p.Subscribe()
		if got := codeEvents(live); !slices.Equal(got, want) {
			t.Fatal("after a daemon restart", got)
		}
		release()

		// A crash with the code on the last line, then the next start.
		h.rt.emit("[AuthManager] Enter code: \x1b[1mSECR-ETB2\x1b[0m")
		h.rt.emit("fatal: " + hytaleURL + "SECR-ETB2")
		h.rt.exitNow(3)
		synctest.Sleep(time.Second)
		h.send(t, "start")
		p, _ = h.m.Pipeline(h.spec.GetServerId())
		_, _, live, release = p.Subscribe()
		defer release()
		if got := codeEvents(live); len(got) != 0 {
			t.Fatal("the next start kept the code", got)
		}
		h.rt.emit(hytaleURL + "SECR-ETC3")
		synctest.Wait()
		h.send(t, "stop")
		synctest.Sleep(time.Second)
		// A start of a newer generation fetches the spec, fails and is logged.
		failSpec = true
		next := command(h.spec.GetServerId(), "start")
		next.GetStartServer().Generation = 2
		if _, err = h.m.Submit(context.Background(), next); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if h.rt.kills != 0 {
			t.Fatal("the daemon acted on a code")
		}

		batch, _, err := h.s.ActivityBatch(context.Background())
		if err != nil || !slices.ContainsFunc(batch.GetEvents(), func(e *daemonv1.ActivityEvent) bool { return e.GetEvent() == string(gen.ServerCrashed) }) {
			t.Fatalf("the crash is not in the activity: %v %v", batch, err)
		}
		if logs.String() == "" {
			t.Fatal("nothing was logged: the check below proves nothing")
		}
		if strings.Contains(logs.String(), "SECR-ET") {
			t.Error("a code is in the log")
		}
		files := 0
		if err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			b, err := os.ReadFile(path) //nolint:gosec // test path
			files++
			if strings.Contains(string(b), "SECR-ET") {
				t.Errorf("a code is in %s", d.Name())
			}
			return err
		}); err != nil || files == 0 {
			t.Fatal(files, err)
		}
	})
}

// hytaleHarness is a running server with hytale_oauth.
func hytaleHarness(t *testing.T) *harness {
	h := newHarness(t, true)
	h.spec.Features = []daemonv1.EggFeature{daemonv1.EggFeature_EGG_FEATURE_HYTALE_OAUTH}
	h.send(t, "create")
	h.send(t, "start")
	return h
}

// lateCodes are the codes a client that connects now starts with.
func lateCodes(h *harness) []string {
	p, _ := h.m.Pipeline(h.spec.GetServerId())
	_, _, queue, release := p.Subscribe()
	defer release()
	return codeEvents(queue)
}

// A daemon restart replays the container log. A code keeps the lifetime it
// had: one that expired is not offered again, one that is alive does not live
// longer, and of many the newest is offered.
// Task: TASK-0572 AC-01
// AC: SPEC-0013 AC-08
func TestHytaleCodeLifetimeAcrossARestart(t *testing.T) {
	for _, tt := range []struct {
		name        string
		codes       int
		before      time.Duration // from the code to the end of the old daemon
		down        time.Duration
		after       time.Duration // from the new daemon to the client
		wantOffered bool
	}{
		{"expired while the daemon was down", 1, time.Second, 16 * time.Minute, 0, false},
		{"expired before", 1, 20 * time.Minute, time.Second, 0, false},
		{"expires after the restart", 1, 9 * time.Minute, time.Second, 6 * time.Minute, false},
		{"alive", 1, 9 * time.Minute, time.Second, 0, true},
		{"the newest of many", 25, time.Second, time.Second, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := hytaleHarness(t)
				defer func() { h.close() }()
				synctest.Sleep(time.Hour)
				last := ""
				for i := range tt.codes {
					last = fmt.Sprintf("CODE-%d", i)
					h.rt.emit("[AuthManager] Or visit: " + hytaleURL + last)
				}
				synctest.Sleep(tt.before)
				h.m.Close()
				synctest.Sleep(tt.down)
				var err error
				if h.m, err = New(context.Background(), h.o); err != nil {
					t.Fatal(err)
				}
				synctest.Sleep(tt.after)
				want := []string{}
				if tt.wantOffered {
					want = append(want, "hytale_oauth "+last)
				}
				if got := lateCodes(h); !slices.Equal(got, want) {
					t.Errorf("codes %v, want %v", got, want)
				}
				p, _ := h.m.Pipeline(h.spec.GetServerId())
				if lines := strings.Join(pipelineLines(p), "\n"); strings.Count(lines, hytaleURL) != tt.codes {
					t.Errorf("the replay lost or repeated output: %q", lines)
				}
			})
		})
	}
}

// The same holds for the log replay after a lost attach stream, which can be
// long ago when attaching keeps failing.
// Task: TASK-0572 AC-01
func TestHytaleCodeLifetimeAcrossAReattach(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := hytaleHarness(t)
		defer h.close()
		p, _ := h.m.Pipeline(h.spec.GetServerId())
		failAttach := func(n int) { h.rt.mu.Lock(); defer h.rt.mu.Unlock(); h.rt.attachErrors = n }
		failAttach(1000)
		h.rt.dropAttachments()
		synctest.Sleep(time.Minute)
		h.rt.emit(hytaleURL + "OLDD-1111")
		synctest.Sleep(20 * time.Minute)
		if !p.Detached() {
			t.Fatal("not detached")
		}
		failAttach(0)
		synctest.Sleep(6 * time.Minute)
		if lines := pipelineLines(p); p.Detached() || !slices.Contains(lines, hytaleURL+"OLDD-1111") {
			t.Fatalf("not reattached: %q", lines)
		}
		if got := lateCodes(h); len(got) != 0 {
			t.Fatal("an expired code is offered", got)
		}
		h.rt.dropAttachments()
		h.rt.emit(hytaleURL + "NEWW-2222")
		synctest.Sleep(10 * time.Second)
		if got := lateCodes(h); !slices.Equal(got, []string{"hytale_oauth NEWW-2222"}) {
			t.Fatal("a code from the gap", got)
		}
	})
}
