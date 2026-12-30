package mounts

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/shared/ids"
)

// stagedBelow is the part of a rootless Docker that Find needs: every path
// that Docker names is the source below this directory, with /@ at its end.
type stagedBelow struct {
	docker.Rootless
	dir string
}

func (r stagedBelow) Source(path string) (string, error) {
	source, ok := strings.CutPrefix(path, r.dir)
	if source, isBind := strings.CutSuffix(source, "/@"); ok && isBind {
		return source, nil
	}
	return "", errors.New("not a path of halvod")
}

// A started server whose admin mount is not at its target is reported with
// mount_invalid, whatever path Docker names for it: a rootless one names the
// path that the staging point is bound to a second time. A mount with a path
// that halvod did not prepare is reported too, without a look at the container.
//
// Task: TASK-0558 AC-02, TASK-0585 AC-01
func TestVerifyTheMountsOfARootlessDocker(t *testing.T) {
	server, mountID := ids.New(ids.Server), ids.New(ids.Mount)
	const staging, below = "/run/halvo/mounts", "/var/lib/halvod-rootless"
	point := staging + "/" + server + "/" + mountID
	for name, tc := range map[string]struct {
		source   string
		rootless docker.Rootless
		absent   bool // from its target
		looks    int
		reported int
	}{
		"root":                        {point, nil, true, 1, 1},
		"rootless":                    {below + point + "/@", stagedBelow{dir: below}, true, 1, 1},
		"at its target":               {below + point + "/@", stagedBelow{dir: below}, false, 1, 0},
		"rootless, the staging point": {point, stagedBelow{dir: below}, false, 0, 1},
		"rootless, another path":      {below + "/srv/other/@", stagedBelow{dir: below}, false, 0, 1},
		"rootless, another mount":     {below + staging + "/" + server + "/" + ids.New(ids.Mount) + "/@", stagedBelow{dir: below}, false, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Api-Version", "1.52")
				switch {
				case strings.HasSuffix(req.URL.Path, "/info"):
					_, _ = fmt.Fprint(w, `{"CgroupVersion":"2"}`)
				case strings.HasSuffix(req.URL.Path, "/json"):
					_, _ = fmt.Fprintf(w, `{"Id":%q,"Config":{"Labels":{"halvo.server_id":%q,"halvo.generation":"1"}},"State":{"Pid":4711,"Running":true},"HostConfig":{"Mounts":[{"Type":"bind","Source":%q,"Target":"/mnt/maps"}]}}`,
						strings.Repeat("c", 64), server, tc.source)
				}
			}))
			defer engine.Close()
			rt, err := docker.New(t.Context(), docker.Config{Host: "tcp://" + engine.Listener.Addr().String(), Rootless: tc.rootless, UID: 988, GID: 988,
				Policy: runtime.Policy{}, LogMaxSize: "10m", LogMaxFile: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rt.Close() }()
			seen, err := rt.Find(t.Context(), server)
			if err != nil || seen == nil || len(seen.Mounts) != 1 {
				t.Fatalf("%+v, %v", seen, err)
			}
			kernel := &fakeKernel{fail: map[string]error{}}
			if tc.absent {
				kernel.fail["verify:/mnt/maps"] = errShares
			}
			s := &Stager{cfg: Config{StagingDir: staging, Logger: slog.New(slog.DiscardHandler)}, os: kernel}
			skipped := s.Verify(server, seen.Pid, []string{mountID}, seen.Mounts)
			if len(kernel.verified) != tc.looks || len(skipped) != tc.reported {
				t.Errorf("looked at %d containers and reported %v, want %d and %d", len(kernel.verified), skipped, tc.looks, tc.reported)
			}
			for _, m := range skipped {
				if m.GetMountId() != mountID || m.GetReason() != ReasonInvalid {
					t.Errorf("reported %v", m)
				}
			}
		})
	}
}
