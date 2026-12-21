//go:build linux && halvo_root

package docker

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/client"
	"google.golang.org/protobuf/proto"
)

func TestRootGameContainerKnobs(t *testing.T) {
	n := newPortNode(t)
	defaults := &daemonv1.NodeSettings{
		Pids: 1024, TmpfsSizeMib: 250, TmpfsExec: true, DnsServers: []string{"192.0.2.53", "2001:db8::53"},
	}
	dns := []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("2001:db8::53")}
	n.r.config.NodeSettings = func(context.Context) (*daemonv1.NodeSettings, error) { return defaults, nil }
	for _, tc := range []struct {
		name        string
		swapMiB     int32
		inspectSwap int64
		cgroupSwap  string
		override    bool
	}{
		{"disabled", 0, 128 << 20, "0", false},
		{"unlimited", -1, -1, "max", false},
		{"bounded with overrides", 20, 148 << 20, "20971520", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := dockerSpec()
			s.Limits.Pids, s.Limits.SwapMib = 0, tc.swapMiB
			s.DockerLabels = map[string]string{"app": "game"}
			pids, tmpfs := int64(1024), "exec,nosuid,nodev,size=250m"
			if tc.override {
				s.Limits.Pids, s.TmpfsSizeMib, s.TmpfsExec = 64, proto.Uint32(32), proto.Bool(false)
				pids, tmpfs = 64, "noexec,nosuid,nodev,size=32m"
			}
			c, err := n.create(s)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { removeContainer(t, n.r.client, c.ID) })
			res, err := n.r.client.ContainerInspect(t.Context(), c.ID, client.ContainerInspectOptions{})
			if err != nil {
				t.Fatal(err)
			}
			actual := res.Container
			h := actual.HostConfig
			wantSwap := tc.inspectSwap
			if !n.r.SwapAccountingSupported() {
				wantSwap = 0 // Docker discards the field on this host.
			}
			if h.PidsLimit == nil || *h.PidsLimit != pids || h.Tmpfs["/tmp"] != tmpfs || h.MemorySwap != wantSwap || !slices.Equal(h.DNS, dns) {
				t.Fatalf("unexpected HostConfig: %+v", h)
			}
			if actual.Config.Labels["app"] != "game" || actual.Config.Labels["halvo.server_id"] != s.GetServerId() {
				t.Fatalf("labels: %v", actual.Config.Labels)
			}
			if err := n.r.Start(t.Context(), c.ID); err != nil {
				t.Fatal(err)
			}
			if n.r.SwapAccountingSupported() {
				started, err := n.r.inspect(t.Context(), c.ID)
				if err != nil || started == nil || started.Pid == 0 {
					t.Fatalf("inspect started container: %v, %v", started, err)
				}
				dir, err := (resources.HostCgroups{}).Path(started.Pid, started.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got := readCgroup(t, dir, "memory.swap.max"); got != tc.cgroupSwap {
					t.Fatalf("memory.swap.max = %q, want %q", got, tc.cgroupSwap)
				}
			}
		})
	}
}

func TestRootHalvoBridgeMTU(t *testing.T) {
	ctx := t.Context()
	r, err := New(ctx, Config{UID: 988, GID: 988, LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	name := "halvo-it-mtu"
	cfg := network.Config{
		Bridge: "halvo-mtu-it", IPv4: netip.MustParsePrefix("172.31.90.0/24"),
		IPv6: netip.MustParsePrefix("fd48:616c:766f:90::/64"), MTU: 1400,
	}
	if err := r.CreateNetwork(ctx, name, cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := r.client.NetworkRemove(context.Background(), name, client.NetworkRemoveOptions{}); err != nil {
			t.Error(err)
		}
	})
	n, err := r.Network(ctx, name)
	if err != nil || n == nil || n.MTU != cfg.MTU {
		t.Fatalf("network after create = %+v, %v", n, err)
	}
}

func TestRootTmpfsExecJNI(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	const image = "halvo/test-tmpfs-jni:task-0554"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	r, err := New(ctx, Config{UID: 988, GID: 988, Policy: testPolicy(image), LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	fixture := t.TempDir()
	for name, content := range map[string]string{
		// Same Temurin build as the repository's performance image.
		"Dockerfile": "FROM eclipse-temurin@sha256:7d1d666ddafac14da0ded6b4b076becf76cf88b31f9d7953a76555cc82f86511\nCOPY Probe.java libprobe.so /probe/\n",
		"probe.c":    `int Java_Probe_value(void *env, void *cls) { return 42; }`,
		"Probe.java": `import java.nio.file.*;
class Probe {
    static native int value();
    public static void main(String[] args) throws Exception {
        Path lib = Path.of("/tmp/libprobe.so");
        Files.copy(Path.of("/probe/libprobe.so"), lib);
        System.load(lib.toString());
        if (value() != 42) throw new AssertionError("wrong JNI result");
        System.out.println("JNI loaded");
    }
}
`,
	} {
		if err := os.WriteFile(filepath.Join(fixture, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	sh(t, "cc", "-shared", "-fPIC", "-nostdlib", "-o", filepath.Join(fixture, "libprobe.so"), filepath.Join(fixture, "probe.c"))
	if err := buildTagged(ctx, r.client, fixture, image, []string{"Dockerfile", "Probe.java", "libprobe.so"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		exec bool
		code int32
		log  string
	}{{"default", false, 1, "UnsatisfiedLinkError"}, {"opt in", true, 0, "JNI loaded"}} {
		t.Run(tc.name, func(t *testing.T) {
			s := dockerSpec()
			s.Image = image
			s.Limits.MemoryBytes = 256 << 20
			s.StartupArgv = []string{"/opt/java/openjdk/bin/java", "-Xmx64m", "-XX:ActiveProcessorCount=2", "/probe/Probe.java"}
			if tc.exec {
				s.TmpfsExec = proto.Bool(true)
			}
			c, err := r.Create(ctx, s, runtime.Launch{Command: ids.New(ids.Command), Argv: s.GetStartupArgv()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { removeContainer(t, r.client, c.ID) })
			if err := r.Start(ctx, c.ID); err != nil {
				t.Fatal(err)
			}
			code, err := r.Wait(ctx, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			reader, err := r.Logs(ctx, c.ID, time.Time{}, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(reader)
			if err := errors.Join(err, reader.Close()); err != nil {
				t.Fatal(err)
			}
			if code != tc.code || !strings.Contains(string(data), tc.log) {
				t.Fatalf("JNI exit = %d, want %d with log containing %q:\n%s", code, tc.code, tc.log, data)
			}
		})
	}
}
