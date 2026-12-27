package server

import (
	"context"
	"maps"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

func testDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// indexChecker answers the digest of a multi-arch index with that of the image
// for this platform.
type indexChecker map[string]string

func (i indexChecker) Check(_ context.Context, ref image.Reference, _ int64) (image.Checked, error) {
	return image.Checked{Digest: i[ref.Digest], Compressed: 1}, nil
}

// watchedEngine has no image and calls pulling at the begin of each pull.
type watchedEngine struct{ pulling func(ref string) }

func (watchedEngine) Present(context.Context, string) (bool, error) { return false, nil }
func (e watchedEngine) Pull(_ context.Context, ref string, _ *image.Credential) error {
	e.pulling(ref)
	return nil
}
func (watchedEngine) Tag(context.Context, string, string) error { return nil }

// The image prune relies on what the store says about images: an open command
// names its image before it looks for it, and the digest it was pulled by is
// stored with the server before a container is created. The pair outlives the
// daemon, and goes when nothing names the index any more.
//
// Task: TASK-0581 negative case 1
func TestTheStoreNamesTheImagesOfAServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const game, installer = "registry.example/games/paper", "registry.example/games/installer"
		pairs := indexChecker{testDigest("1"): testDigest("a"), testDigest("2"): testDigest("b"), testDigest("3"): testDigest("c")}
		pair := func(indexes ...string) map[string]string {
			out := map[string]string{}
			for _, i := range indexes {
				out[testDigest(i)] = pairs[testDigest(i)]
			}
			return out
		}
		e := newEggHarness(t, true)
		defer e.close()
		policy, err := runtime.NewPolicy(nil, []string{"registry.example/games/"})
		if err != nil {
			t.Fatal(err)
		}
		e.spec.Image, e.spec.Install.Image = game+"@"+testDigest("1"), installer+":debian@"+testDigest("2")
		stored := func() map[string]string {
			servers, err := e.s.Servers(t.Context())
			if err != nil || len(servers) != 1 {
				t.Fatalf("servers %v, %v", servers, err)
			}
			return servers[0].PulledDigests
		}
		var want string // the image of the command under way
		pulls := 0
		engine := watchedEngine{pulling: func(string) {
			pulls++
			commands, err := e.s.Commands(t.Context(), time.Now(), 1) // open ones first
			if err != nil || len(commands) != 1 || commands[0].Phase != "pulling" || commands[0].Image != want {
				t.Errorf("open command during the pull of %s: %+v, %v", want, commands, err)
			}
		}}
		seen := map[string]map[string]string{}
		e.o.Policy = policy
		e.o.Egg.Images = &image.Puller{Set: policy.Images, Engine: engine, Registry: pairs, Disk: sharedDisk{}}
		e.o.Hook = func(point string, c *store.Command) error {
			if point == "before:create" || point == "before:start" {
				seen[c.Action] = stored()
			}
			return nil
		}
		e.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
			seen["install"] = stored()
			return 0, "", true
		}
		e.restart(t)
		check := func(action string, want map[string]string) {
			t.Helper()
			if !maps.Equal(seen[action], want) || !maps.Equal(stored(), want) {
				t.Errorf("%s: %v before the container, %v at the end, want %v", action, seen[action], stored(), want)
			}
		}

		want = e.spec.GetImage()
		e.send(t, "create")
		check("create", pair("1"))
		want = e.spec.GetInstall().GetImage()
		e.submit(t, installCommand(e.spec.GetServerId(), false))
		synctest.Wait()
		check("install", pair("1", "2"))

		e.restart(t)
		if got := stored(); !maps.Equal(got, pair("1", "2")) {
			t.Errorf("after a restart of the daemon: %v", got)
		}
		e.spec.Image, e.spec.Generation = game+"@"+testDigest("3"), 2
		want = e.spec.GetImage()
		start := command(e.spec.GetServerId(), "start")
		start.Action = &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: e.spec.GetServerId(), Generation: 2}}
		e.submit(t, start)
		synctest.Wait()
		check("start", pair("2", "3"))
		if pulls != 3 {
			t.Errorf("%d pulls", pulls)
		}
	})
}
