package server

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/api"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
	"golang.org/x/sys/unix"
)

// liveBudget is the CPU time 20 servers with one console each may cost per
// second (TASK-0561 AC-03).
const liveBudget = 80 * time.Millisecond

// benchNode knows the containers of the benchmark and nothing else on the host.
type benchNode struct {
	runtime.Runtime
	containers map[string]runtime.Container
	pipelines  map[string]*console.Pipeline
}

func (n *benchNode) Find(_ context.Context, id string) (*runtime.Container, error) {
	c := n.containers[id]
	return &c, nil
}
func (n *benchNode) Pipeline(id string) (*console.Pipeline, bool) {
	p := n.pipelines[id]
	return p, p != nil
}
func (n *benchNode) Input(context.Context, string, string) error { return nil }

// BenchmarkLiveStats measures the CPU time of the live stats with one console
// per server over TLS WebSockets on loopback. One iteration is one second:
// every console receives its next sample. The process holds both ends, so the
// result is an upper bound for the daemon. It only reads /proc and the cgroups
// of running containers, given as "<id>:<pid>" and made by the caller:
//
//	for i in $(seq 20); do docker run -d --name livebench-$i busybox sleep 3600; done
//	export HALVO_BENCH_CONTAINERS="$(docker inspect -f '{{.Id}}:{{.State.Pid}}' $(docker ps -q --filter name=livebench-))"
//	go test -run '^$' -bench '^BenchmarkLiveStats$' -benchtime 60x ./internal/daemon/server
//
// Task: TASK-0561 AC-03
func BenchmarkLiveStats(b *testing.B) {
	given := strings.Fields(os.Getenv("HALVO_BENCH_CONTAINERS"))
	if len(given) == 0 {
		b.Fatal(`set HALVO_BENCH_CONTAINERS to "<id>:<pid> ..." of running containers`)
	}
	db, err := store.Open(b.Context(), b.TempDir(), 1)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	n := &benchNode{containers: map[string]runtime.Container{}, pipelines: map[string]*console.Pipeline{}}
	m := &Manager{options: Options{Runtime: n, Resources: ResourceOptions{Cgroups: resources.HostCgroups{}}}}
	mo := m.NewMonitor()
	mo.Disk = func(ctx context.Context, id string) (*uint64, uint64, daemonv1.DiskState, daemonv1.DiskSource, time.Time) {
		_, _, err := db.Project(ctx, id) // the database read of the quota lookup
		if err != nil {
			b.Error(err)
		}
		var used uint64
		return &used, 0, daemonv1.DiskState_DISK_STATE_OK, daemonv1.DiskSource_DISK_SOURCE_QUOTA, time.Time{}
	}

	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		b.Fatal(err)
	}
	node := ids.New(ids.Node)
	verifier, err := tokens.NewDataPathVerifier(node, tokens.KeySet{"bench": public}, nil)
	if err != nil {
		b.Fatal(err)
	}
	signer, err := tokens.NewDataPathSigner("bench", secret.FromBytes(private))
	if err != nil {
		b.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(nil)
	srv.StartTLS()
	b.Cleanup(srv.Close)
	srv.Config.Handler = api.NewConsole(verifier, n, srv.URL).Handler()

	next := func(c *websocket.Conn) ws.ServerStats {
		for {
			_, data, err := c.Read(b.Context())
			if err != nil {
				b.Fatal(err)
			}
			message, err := ws.DecodeServerMessage(data)
			if err != nil {
				b.Fatal(err)
			}
			if stats, ok := message.(ws.ServerStats); ok {
				return stats
			}
		}
	}
	var consoles []*websocket.Conn
	for _, x := range given {
		id, pidText, _ := strings.Cut(x, ":")
		pid, err := strconv.Atoi(pidText)
		if err != nil {
			b.Fatal(err)
		}
		server := ids.New(ids.Server)
		n.containers[server] = runtime.Container{ID: id, ServerID: server, Running: true, Pid: pid}
		p := console.NewPipeline(nil)
		p.LiveStats(b.Context(), m.liveSource(server))
		p.Status(ws.ServerStatusStateRunning)
		n.pipelines[server] = p
		token, _, err := signer.Sign(tokens.DataPathRequest{NodeID: node, UserID: ids.New(ids.User), ServerID: server, Scope: tokens.ScopeConsole, AuthVersion: 1, GrantGeneration: 1}, time.Now())
		if err != nil {
			b.Fatal(err)
		}
		c, response, err := websocket.Dial(b.Context(), srv.URL+"/api/servers/"+server+"/console", &websocket.DialOptions{HTTPClient: srv.Client(), HTTPHeader: http.Header{"Origin": []string{srv.URL}}})
		if err != nil {
			b.Fatal(err)
		}
		if response.Body != nil {
			_ = response.Body.Close()
		}
		b.Cleanup(func() { _ = c.CloseNow() })
		auth, err := ws.EncodeClientMessage(ws.ClientAuth{Token: token.Reveal()})
		if err != nil {
			b.Fatal(err)
		}
		if err = c.Write(b.Context(), websocket.MessageText, auth); err != nil {
			b.Fatal(err)
		}
		if s := next(c); s.MemoryCurrentBytes == 0 || s.BlockIo == nil {
			b.Fatalf("container %.12s: incomplete sample %+v (block_io %+v)", id, s, s.BlockIo)
		}
		consoles = append(consoles, c)
	}

	start, before := time.Now(), cpuTime(b)
	for b.Loop() {
		for _, c := range consoles {
			next(c)
		}
	}
	wall, cpu := time.Since(start), cpuTime(b)-before
	perSecond := time.Duration(float64(cpu) / wall.Seconds())
	b.ReportMetric(float64(len(consoles)), "servers")
	b.ReportMetric(float64(perSecond)/float64(time.Millisecond), "cpu-ms/s")
	if len(consoles) <= 20 && perSecond >= liveBudget {
		b.Fatalf("%d servers cost %v CPU time per second, the budget is %v", len(consoles), perSecond, liveBudget)
	}
}

func cpuTime(b *testing.B) time.Duration {
	var u unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &u); err != nil {
		b.Fatal(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}
