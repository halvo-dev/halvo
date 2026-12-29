package servers_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// rw is the SPEC-0004 resource test world: a panel, a root admin session
// and one online node with the given SystemInfo.
type rw struct {
	t     *testing.T
	p     *paneltest.Panel
	admin string
	root  paneltest.User
	d     *paneltest.Daemon
}

func newRW(t *testing.T, sys *daemonv1.SystemInfo, o paneltest.Options) *rw {
	t.Helper()
	p := paneltest.New(t, o)
	root := p.CreateUser("root", true)
	w := &rw{t: t, p: p, root: root, admin: p.Login(root)}
	w.d = p.EnrollNode("res")
	w.d.SystemInfo = sys
	w.d.MustHello(t)
	return w
}

// system returns a SystemInfo with memMiB RAM and cores physical cores of
// threads logical CPUs each.
func system(memMiB uint64, cores, threads uint32) *daemonv1.SystemInfo {
	s := paneltest.System()
	s.MemoryBytes = memMiB << 20
	s.CpuCount = cores * threads
	s.CpuCores = nil
	for i := range cores {
		c := &daemonv1.CpuCore{Index: i}
		for j := range threads {
			c.LogicalCpus = append(c.LogicalCpus, i*threads+j)
		}
		s.CpuCores = append(s.CpuCores, c)
	}
	return s
}

func limits(mem, cpu, disk int) map[string]any {
	return map[string]any{"memory_mib": mem, "cpu_percent": cpu, "disk_mib": disk}
}

// create posts a server create body (the halvo-test-server egg unless the
// body names another) and returns the response.
func (w *rw) create(body map[string]any) paneltest.Response {
	w.t.Helper()
	if _, ok := body["egg"]; !ok {
		body["egg"] = "halvo-test-server"
	}
	if _, ok := body["name"]; !ok {
		body["name"] = "s"
	}
	body["node_id"] = w.d.NodeID
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.admin, Body: body})
}

// mustCreate creates a ready server and returns its ID.
func (w *rw) mustCreate(body map[string]any) string {
	w.t.Helper()
	res := w.create(body)
	if res.Status != http.StatusCreated {
		w.t.Fatalf("create: %d %s\n%s", res.Status, res.Body, w.p.Logs.String())
	}
	var s struct {
		ID string `json:"id"`
	}
	res.JSON(w.t, &s)
	w.exec("UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline' WHERE id = $1", s.ID)
	return s.ID
}

func (w *rw) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *rw) gen(serverID string) int64 {
	w.t.Helper()
	var g int64
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT generation FROM servers.servers WHERE id = $1", serverID).Scan(&g); err != nil {
		w.t.Fatal(err)
	}
	return g
}

// config is the value that the API shows as generation and that
// expected_generation is checked against; gen is the number the node knows.
func (w *rw) config(serverID string) int64 {
	w.t.Helper()
	return configGeneration(w.t, w.p, serverID)
}

func configGeneration(t *testing.T, p *paneltest.Panel, serverID string) int64 {
	t.Helper()
	var g int64
	if err := p.Pool.QueryRow(context.Background(), "SELECT config_generation FROM servers.servers WHERE id = $1", serverID).Scan(&g); err != nil {
		t.Fatal(err)
	}
	return g
}

// update sends a resource update with the server's current generation.
func (w *rw) update(serverID string, body map[string]any) paneltest.Response {
	w.t.Helper()
	full := map[string]any{"expected_generation": w.config(serverID), "limits": nil, "cpu": nil, "jvm": nil, "confirm_unlimited_cpu_contention": false}
	for k, v := range body {
		full[k] = v
	}
	return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + serverID + "/resources", Cookie: w.admin, Body: full})
}

func (w *rw) server(serverID string) map[string]any {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + serverID, Cookie: w.admin})
	if res.Status != http.StatusOK {
		w.t.Fatalf("get server: %d %s", res.Status, res.Body)
	}
	var m map[string]any
	res.JSON(w.t, &m)
	return m
}

func (w *rw) node() map[string]any {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.d.NodeID, Cookie: w.admin})
	if res.Status != http.StatusOK {
		w.t.Fatalf("get node: %d %s", res.Status, res.Body)
	}
	var m map[string]any
	res.JSON(w.t, &m)
	return m
}

func (w *rw) settings(body map[string]any) paneltest.Response {
	w.t.Helper()
	full := map[string]any{"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil}
	for k, v := range body {
		full[k] = v
	}
	return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.d.NodeID, Cookie: w.admin, Body: full})
}

func wantStatus(t *testing.T, what string, res paneltest.Response, status int, code string) {
	t.Helper()
	if res.Status != status || (code != "" && res.Code() != code) {
		t.Fatalf("%s: %d %s, want %d %s", what, res.Status, res.Body, status, code)
	}
}

// process handles one ConnectRequest of the node's stream synchronously.
func (w *rw) process(msg *daemonv1.ConnectRequest) error {
	_, err := w.p.App.NodeLink.Process(context.Background(), w.d.NodeID, int64(w.d.Epoch), msg) //nolint:gosec // epoch ≥ 1
	return err
}

// hello sends a v1.3 Hello with the world's SystemInfo and the given parts.
func (w *rw) hello(mut func(r *daemonv1.HelloRequest)) (*daemonv1.HelloResponse, error) {
	req := &daemonv1.HelloRequest{Version: "test", ContractVersion: paneltest.ContractVersion, EnrollmentEpoch: w.d.Epoch, System: w.d.SystemInfo}
	if req.System == nil {
		req.System = paneltest.System()
	}
	if mut != nil {
		mut(req)
	}
	return w.d.Client().Hello(context.Background(), req)
}

func (w *rw) mustHello(mut func(r *daemonv1.HelloRequest)) *daemonv1.HelloResponse {
	w.t.Helper()
	res, err := w.hello(mut)
	if err != nil {
		w.t.Fatalf("hello: %v", err)
	}
	return res
}

// applied is an AppliedResources of a stopped server.
func applied(serverID string) *daemonv1.AppliedResources {
	return &daemonv1.AppliedResources{ServerId: serverID, CpuMode: daemonv1.CpuMode_CPU_MODE_SHARED,
		DiskQuotaMode: daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_PROJECT_QUOTA, DiskBytes: 1 << 30,
		ConfigHash: "ab00000000000000000000000000000000000000000000000000000000000000"}
}

// running is an AppliedResources of a running container.
func running(serverID string, memMiB uint64, cpu uint32, mode daemonv1.CpuMode, cpuset ...uint32) *daemonv1.AppliedResources {
	a := applied(serverID)
	a.ContainerRunning, a.ContainerId, a.ContainerStartedAt = true, "c0ffee", timestamppb.Now()
	a.MemoryBytes, a.CpuPercent, a.CpuMode, a.Cpuset = memMiB<<20, cpu, mode, cpuset
	a.Generation, a.CpuGeneration, a.MemoryGeneration, a.QuotaGeneration = 1, 1, 1, 1
	return a
}

func dedicated(n int) map[string]any {
	return map[string]any{"mode": "dedicated", "dedicated_cores": n}
}

func shared() map[string]any { return map[string]any{"mode": "shared", "dedicated_cores": nil} }

// coreIndexes returns Server.cpu.core_indexes.
func coreIndexes(srv map[string]any) []int {
	cpu, _ := srv["cpu"].(map[string]any)
	list, _ := cpu["core_indexes"].([]any)
	out := []int{}
	for _, v := range list {
		f, _ := v.(float64)
		out = append(out, int(f))
	}
	return out
}

// serverID reads the id of a 201 response.
func serverID(t *testing.T, res paneltest.Response) string {
	t.Helper()
	var s struct {
		ID string `json:"id"`
	}
	res.JSON(t, &s)
	return s.ID
}

// cores returns the node's dedicated core rows as index → (server, desired, running).
func (w *rw) cores() map[int][3]string {
	w.t.Helper()
	rows, err := w.p.Pool.Query(context.Background(), "SELECT core_index, server_id, desired::text, running::text FROM servers.dedicated_cores WHERE node_id = $1", w.d.NodeID)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	out := map[int][3]string{}
	for rows.Next() {
		var i int
		var a, b, c string
		if err := rows.Scan(&i, &a, &b, &c); err != nil {
			w.t.Fatal(err)
		}
		out[i] = [3]string{a, b, c}
	}
	return out
}

// without is the M1 grant model with one permission removed.
type without struct {
	mu      sync.Mutex
	removed permissions.Permission
}

func (g *without) set(p permissions.Permission) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.removed = p
}

func (g *without) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	held, err := authz.M1Grants{}.Grants(ctx, s, r)
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.DeleteFunc(held, func(p permissions.Permission) bool { return p == g.removed }), err
}

// commandID reads the command_id of a 202 response.
func commandID(t *testing.T, res paneltest.Response) string {
	t.Helper()
	var c struct {
		ID string `json:"command_id"`
	}
	res.JSON(t, &c)
	if c.ID == "" {
		t.Fatalf("no command_id: %d %s", res.Status, res.Body)
	}
	return c.ID
}

// outcome is a ResourceUpdateOutcome result of cmdID; code "" succeeded.
func outcome(cmdID, code string, o *daemonv1.ResourceUpdateOutcome) *daemonv1.ConnectRequest {
	r := paneltest.ResultMsg(cmdID, code)
	if o == nil {
		o = &daemonv1.ResourceUpdateOutcome{}
	}
	r.ResourceUpdate = o
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: r}}
}

// succeed reports the update of res (a 202) as accepted and succeeded.
func (w *rw) succeed(res paneltest.Response, o *daemonv1.ResourceUpdateOutcome) string {
	w.t.Helper()
	id := commandID(w.t, res)
	if err := w.process(paneltest.Accepted(id, w.p.Clock.Now().Add(time.Minute))); err != nil {
		w.t.Fatal(err)
	}
	if err := w.process(outcome(id, "", o)); err != nil {
		w.t.Fatal(err)
	}
	return id
}
