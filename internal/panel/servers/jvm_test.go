package servers_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/jvm"
)

func paperEgg(t *testing.T, w *rw, mut func(*format.Definition)) string {
	t.Helper()
	def, err := defaults.Definition("paper.json")
	if err != nil {
		t.Fatal(err)
	}
	if mut != nil {
		mut(&def)
	}
	return w.p.CreateEgg(w.root, def).ID
}

func jvmBody(eggID string, mem, cpu int, j map[string]any) map[string]any {
	b := map[string]any{"egg": "egg_id", "egg_id": eggID, "skip_install": true, "limits": limits(mem, cpu, 4096)}
	if j != nil {
		b["jvm"] = j
	}
	return b
}

func jvmSettings(mode string, profile any, flags ...string) map[string]any {
	if flags == nil {
		flags = []string{}
	}
	return map[string]any{"mode": mode, "profile": profile, "extra_flags": flags}
}

// SPEC-0004 AC-29: JVM settings at create with every planner error at its
// pointer, the 1023/1024 boundary, heap_mib from the shared planner,
// AdminServer.jvm, and the rendered-argv check with variable values (D59).
// AC: SPEC-0004 AC-29
func TestJVMAtCreate(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(262144, 8, 1), paneltest.Options{})
	egg := paperEgg(t, w, nil)
	res := w.create(jvmBody(egg, 1023, 100, nil))
	wantPointer(t, res, "/limits/memory_mib")
	res = w.create(jvmBody(egg, 1024, 100, nil))
	wantStatus(t, "1024 MiB", res, http.StatusCreated, "")
	if srv := w.server(serverID(t, res)); srv["heap_mib"] != float64(256) {
		t.Fatalf("heap at 1024: %v", srv["heap_mib"])
	}
	// heap_mib = the planner's value for the same input (§ 9 table).
	for _, c := range []struct{ mem, cpu int }{{2048, 100}, {8192, 400}, {16384, 400}, {21846, 800}, {65536, 800}} {
		res := w.create(jvmBody(egg, c.mem, c.cpu, nil))
		wantStatus(t, "create", res, http.StatusCreated, "")
		plan, err := jvm.Compute(jvm.Input{LimitMiB: uint32(c.mem), Runtime: true, JavaMajor: 25, CPUPercent: uint32(c.cpu), PoolCPUs: 8}) //nolint:gosec // test values
		if err != nil {
			t.Fatal(err)
		}
		if got := w.server(serverID(t, res))["heap_mib"]; got != float64(plan.HeapMiB) {
			t.Fatalf("%d MiB: heap %v, planner %d", c.mem, got, plan.HeapMiB)
		}
	}
	errs := []struct {
		name    string
		mem     int
		cpu     int
		jvm     map[string]any
		pointer string
	}{
		{"profile mode without profile", 4096, 100, jvmSettings("profile", nil), "/jvm/profile"},
		{"profile in auto mode", 4096, 100, jvmSettings("auto", "g1-aikar"), "/jvm/profile"},
		{"zgc with 1 processor", 32768, 100, jvmSettings("profile", "zgc"), "/jvm/profile"},
		{"large profile below its heap", 4096, 100, jvmSettings("profile", "g1-aikar-large"), "/jvm/profile"},
		{"unknown profile", 4096, 100, jvmSettings("profile", "shenandoah"), "/jvm/profile"},
		{"unknown mode", 4096, 100, jvmSettings("manual", nil), "/jvm/mode"},
		{"planner-owned flag", 4096, 100, jvmSettings("auto", nil, "-Xmx1G"), "/jvm/extra_flags/0"},
		{"heap alias", 4096, 100, jvmSettings("auto", nil, "-Dok=1", "-XX:MaxHeapSize=1g"), "/jvm/extra_flags/1"},
		{"error command", 4096, 100, jvmSettings("off", nil, "-XX:OnError=sh"), "/jvm/extra_flags/0"},
		{"option file", 4096, 100, jvmSettings("off", nil, "-XX:Flags=/tmp/x"), "/jvm/extra_flags/0"},
		{"not a flag", 4096, 100, jvmSettings("auto", nil, "nogui"), "/jvm/extra_flags/0"},
		{"flag too long", 4096, 100, jvmSettings("auto", nil, "-D"+strings.Repeat("x", 255)), "/jvm/extra_flags/0"},
		{"twice -Xmx in mode off", 4096, 100, jvmSettings("off", nil, "-Xmx1G", "-Xmx2G"), "/jvm/extra_flags"},
	}
	for _, c := range errs {
		res := w.create(jvmBody(egg, c.mem, c.cpu, c.jvm))
		if res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d %s", c.name, res.Status, res.Body)
		}
		wantPointer(t, res, c.pointer)
	}
	res = w.create(jvmBody(egg, 4096, 400, jvmSettings("off", nil, "-Xmx2G", "-XX:+UseG1GC")))
	wantStatus(t, "mode off takes full control", res, http.StatusCreated, "")
	id := serverID(t, res)
	var admin struct {
		JVM struct {
			Mode       string   `json:"mode"`
			ExtraFlags []string `json:"extra_flags"`
		} `json:"jvm"`
	}
	w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + id, Cookie: w.admin}).JSON(t, &admin)
	if admin.JVM.Mode != "off" || !slices.Equal(admin.JVM.ExtraFlags, []string{"-Xmx2G", "-XX:+UseG1GC"}) {
		t.Fatalf("AdminServer.jvm: %+v", admin.JVM)
	}
	// JVM settings on an egg without runtime.
	wantPointer(t, w.create(map[string]any{"limits": limits(1024, 100, 1024), "jvm": jvmSettings("off", nil)}), "/jvm")

	// D59: the rendered argv with the server's variable values.
	vegg := paperEgg(t, w, func(d *format.Definition) {
		d.Name = "Paper with options"
		d.Startup[0].Argv = []string{"java", "{{JVM_OPTS}}", "{{var.OPTS}}", "-jar", "{{var.SERVER_JARFILE}}"}
		d.Variables = append(d.Variables, format.Variable{EnvName: "OPTS", Name: "Options", Default: "-Dx=1", UserAccess: "write",
			Rules: format.Rules{Type: "string", Required: true, Patterns: []string{}, Values: []string{}}})
	})
	for _, bad := range []string{"-Xmx9G", "-XX:+UseZGC", "sh"} {
		body := jvmBody(vegg, 4096, 100, nil)
		body["variables"] = []map[string]any{{"env_name": "OPTS", "value": bad}}
		wantPointer(t, w.create(body), "/variables")
	}
	body := jvmBody(vegg, 4096, 100, nil)
	body["variables"] = []map[string]any{{"env_name": "OPTS", "value": "-Dpaper.x=2"}}
	wantStatus(t, "harmless variable", w.create(body), http.StatusCreated, "")
	// The same check at update (planner errors map to the update body).
	w.exec("UPDATE servers.servers SET provisioning = 'ready' WHERE id = $1", id)
	wantPointer(t, w.update(id, map[string]any{"jvm": jvmSettings("auto", nil, "-Xms1G")}), "/jvm/extra_flags/0")
	wantPointer(t, w.update(id, map[string]any{"limits": limits(1000, 100, 4096)}), "/limits/memory_mib")
}

// SPEC-0004 AC-9: GetServer fills runtime, cpu, jvm and the unlimited
// flags; a non-JVM server gets runtime NONE and no jvm; the spec stays
// within 1 MiB.
func TestServerSpecResources(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(262144, 8, 1), paneltest.Options{})
	egg := paperEgg(t, w, nil)
	id := w.mustCreate(jvmBody(egg, 4096, 200, jvmSettings("profile", "g1-aikar", "-Dfoo=bar")))
	res, err := w.d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: id})
	if err != nil {
		t.Fatal(err)
	}
	s := res.GetServer()
	if s.GetRuntime() != daemonv1.EggRuntime_EGG_RUNTIME_JVM || s.GetJvm().GetMode() != daemonv1.JvmMode_JVM_MODE_PROFILE ||
		s.GetJvm().GetProfile() != "g1-aikar" || s.GetJvm().GetJavaMajor() != 25 || !slices.Equal(s.GetJvm().GetExtraFlags(), []string{"-Dfoo=bar"}) ||
		s.GetCpu().GetMode() != daemonv1.CpuMode_CPU_MODE_SHARED || len(s.GetCpu().GetDedicatedCpus()) != 0 || s.GetLimits().GetCpuPercent() != 200 {
		t.Fatalf("JVM spec: %v", s)
	}
	if res.GetNodeSettings().GetMemoryReserveMib() != 1024 {
		t.Fatalf("GetServer node_settings: %v", res.GetNodeSettings())
	}
	plain := w.mustCreate(map[string]any{"limits": map[string]any{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 1024,
		"unlimited": map[string]any{"disk": true, "cpu": true}}})
	res, err = w.d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: plain})
	if err != nil {
		t.Fatal(err)
	}
	if s := res.GetServer(); s.GetRuntime() != daemonv1.EggRuntime_EGG_RUNTIME_NONE || s.GetJvm() != nil ||
		!s.GetLimits().GetUnlimitedDisk() || !s.GetLimits().GetUnlimitedCpu() {
		t.Fatalf("plain spec: %v", s)
	}
	// ≤ 1 MiB at the SPEC-0002 egg limits with the SPEC-0004 fields.
	big := format.TestServer()
	big.Runtime = ptr(format.RuntimeJVM)
	big.Images[0].JavaMajor = ptr[int64](21)
	big.Startup[0].Argv = append([]string{"/halvo-test-server", "{{JVM_OPTS}}"}, slices.Repeat([]string{strings.Repeat("a", 4096)}, 62)...)
	srv := servers.Server{ID: id, Generation: 1, ImageLabel: big.Images[0].Label, StartupLabel: big.Startup[0].Label, ContainerPort: 25565,
		Limits: servers.Limits{MemoryMiB: 1024, CPUPercent: 100, DiskMiB: 1024}, CPU: servers.CPU{Mode: servers.CPUShared},
		JVM: servers.JVMSettings{Mode: servers.JVMOff, ExtraFlags: slices.Repeat([]string{"-D" + strings.Repeat("x", 254)}, 32)}}
	spec, err := servers.BuildSpec(srv, big, map[string]string{"HALVO_TEST_GREETING": strings.Repeat("g", 4096)})
	if err != nil {
		t.Fatal(err)
	}
	if n := proto.Size(&daemonv1.GetServerResponse{Server: spec}); n > servers.MaxSpecBytes {
		t.Fatalf("spec %d bytes", n)
	}
}

func ptr[T any](v T) *T { return &v }
