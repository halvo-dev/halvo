package docker

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"google.golang.org/protobuf/proto"
)

func TestGameContainerKnobOptions(t *testing.T) {
	r := &Runtime{config: Config{UID: 988, GID: 988}}
	defaults := &daemonv1.NodeSettings{Pids: 1024, TmpfsSizeMib: 250, TmpfsExec: true, DnsServers: []string{"192.0.2.53"}}
	s := dockerSpec()
	s.Limits.Pids = 0
	s.DockerLabels = map[string]string{"app": "game", "halvo.server_id": "reserved"}
	launch := runtime.Launch{Argv: s.GetStartupArgv(), Network: true, HeapMiB: 32}

	options, err := r.createOptions(s, launch, defaults)
	if err != nil {
		t.Fatal(err)
	}
	h := options.HostConfig
	if *h.PidsLimit != 1024 || h.Tmpfs["/tmp"] != "exec,nosuid,nodev,size=250m" || !slices.Equal(h.DNS, []netip.Addr{netip.MustParseAddr("192.0.2.53")}) {
		t.Fatalf("node defaults: %+v", h)
	}
	if labels := options.Config.Labels; labels["app"] != "game" || labels["halvo.server_id"] != s.GetServerId() {
		t.Fatalf("labels: %v", labels)
	}

	s.TmpfsExec, s.TmpfsSizeMib = proto.Bool(false), proto.Uint32(64)
	s.Limits.Pids = 32
	for _, tc := range []struct {
		mib  int32
		want int64
	}{{-1, -1}, {0, 128 << 20}, {20, 148 << 20}} {
		s.Limits.SwapMib = tc.mib
		options, err = r.createOptions(s, launch, defaults)
		if err != nil {
			t.Fatal(err)
		}
		h = options.HostConfig
		if *h.PidsLimit != 32 || h.Tmpfs["/tmp"] != "noexec,nosuid,nodev,size=64m" || h.MemorySwap != tc.want {
			t.Errorf("server override for %d MiB: pids=%d tmpfs=%v swap=%d", tc.mib, *h.PidsLimit, h.Tmpfs, h.MemorySwap)
		}
	}

	// TASK-0745: 1 TiB of memory with as much swap, and not a byte more.
	s.Limits.MemoryBytes, s.Limits.SwapMib = 1<<40, 1<<20
	if options, err = r.createOptions(s, launch, defaults); err != nil || options.HostConfig.Memory != 1<<40 || options.HostConfig.MemorySwap != 2<<40 {
		t.Errorf("1 TiB: %+v, %v", options.HostConfig, err)
	}
	s.Limits.MemoryBytes++
	if _, err := r.createOptions(s, launch, defaults); err == nil {
		t.Error("more than 1 TiB of memory accepted")
	}
	s.Limits.MemoryBytes = 128 << 20
	task := runtime.TaskRequest{MemoryBytes: 1 << 40, CPUPercent: 100, Pids: 64, ReadonlyRootfs: true}
	if host, err := taskHostConfig(task); err != nil || host.Memory != 1<<40 {
		t.Errorf("an install with 1 TiB: %+v, %v", host, err)
	}
	task.MemoryBytes++
	if _, err := taskHostConfig(task); err == nil {
		t.Error("an install with more than 1 TiB accepted")
	}

	launch.Network, launch.NetworkContainer = false, strings.Repeat("a", 64)
	options, err = r.createOptions(s, launch, defaults)
	if err != nil || len(options.HostConfig.DNS) != 0 {
		t.Fatalf("macvlan DNS: %v, %v", options.HostConfig, err)
	}
}

func TestSwapAccountingNodeFactAndWarning(t *testing.T) {
	for _, supported := range []bool{false, true} {
		t.Run(fmt.Sprint(supported), func(t *testing.T) {
			var logs bytes.Buffer
			original := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(original) })

			s := dockerSpec()
			s.Limits.SwapMib = 20
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch path := req.URL.Path; {
				case strings.HasSuffix(path, "/_ping"):
					w.Header().Set("API-Version", "1.56")
					w.WriteHeader(http.StatusOK)
				case strings.HasSuffix(path, "/info"):
					_, _ = fmt.Fprintf(w, `{"CgroupVersion":"2","SwapLimit":%t}`, supported)
				case strings.HasSuffix(path, "/containers/halvo-"+s.GetServerId()+"/json"):
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, `{"message":"container not found"}`)
				case strings.Contains(path, "/images/") && strings.HasSuffix(path, "/json"):
					_, _ = fmt.Fprint(w, `{"Id":"sha256:abc"}`)
				case strings.HasSuffix(path, "/containers/create"):
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprint(w, `{"Id":"created"}`)
				case strings.HasSuffix(path, "/containers/created/json"):
					_, _ = fmt.Fprintf(w, `{"Id":"created","Config":{"Labels":{"halvo.server_id":%q,"halvo.generation":"1"}},"State":{}}`, s.GetServerId())
				default:
					t.Errorf("unexpected Docker endpoint %s", path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(engine.Close)
			t.Setenv("DOCKER_HOST", engine.URL)
			t.Setenv("DOCKER_API_VERSION", "1.56")
			ctx := t.Context()
			r, err := New(ctx, Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 3})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.Close() })
			if r.SwapAccountingSupported() != supported {
				t.Fatalf("swap accounting support = %v", r.SwapAccountingSupported())
			}
			if _, err := r.Create(ctx, s, runtime.Launch{Argv: s.GetStartupArgv()}); err != nil {
				t.Fatal(err)
			}
			warned := strings.Contains(logs.String(), "lacks swap accounting") && strings.Contains(logs.String(), s.GetServerId())
			if warned == supported {
				t.Fatalf("swap warning for capability %t: %q", supported, logs.String())
			}
		})
	}
}
