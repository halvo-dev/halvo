package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/shared/release"
)

func TestVMContextFailureIsNeverASuccessfulExit(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(strconv.FormatBool(expired), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			want := context.Canceled
			if expired {
				cancel()
				ctx, cancel = context.WithDeadline(context.Background(), time.Unix(0, 0))
				want = context.DeadlineExceeded
			}
			cancel()
			v := &vm{ssh: "/not-executed", log: io.Discard}
			res, err := v.run(ctx, "probe", "", time.Minute)
			if !errors.Is(err, want) || res.Code == 0 {
				t.Fatalf("code %d, error %v; want unsuccessful %v", res.Code, err, want)
			}
		})
	}
}

func TestRequestTimingNeverIncludesSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	for _, path := range []string{"/resource?token=private-query", "/resource#token=private-fragment"} {
		var observed string
		a := &api{base: srv.URL, hc: srv.Client(), observe: func(method, route string, _ time.Duration) {
			observed = method + " " + route
		}}
		if err := a.call(context.Background(), http.MethodPost, path, struct{ Password string }{"private-body"}, nil, http.StatusOK); err != nil {
			t.Fatal(err)
		}
		if observed != "POST /resource" {
			t.Fatalf("request metadata leaked: %s", observed)
		}
	}
}

func TestReportRetainsPanelTimeWhenPaperFails(t *testing.T) {
	r := &report{path: filepath.Join(t.TempDir(), "report.md"), panel: 150 * time.Second,
		panelBudget: 2 * time.Minute, paperCeiling: 15 * time.Minute}
	if err := r.write(errors.New("Paper install failed")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "Command → usable panel: 2m30s") ||
		strings.Contains(string(data), "Command → Paper TCP connected:") {
		t.Fatalf("known panel time must survive without inventing Paper time: %s", data)
	}
}

// TASK-0234: the first Hello seeds the game ports (TASK-0211); the flow
// creates none by hand (a wildcard on 25565 conflicts with the seeded
// concrete address) and selects Paper's port from the seeded range.
func TestPaperUsesTheSeededAllocation(t *testing.T) {
	for _, count := range []int{0, 1} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			requests := make(chan string, 2)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Method + " " + r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /api/application/nodes/node/allocations":
					if q := r.URL.Query(); q.Get("port") != "25565" || q.Get("assigned") != "false" {
						t.Errorf("allocation filter: %s", r.URL.RawQuery)
					}
					list := openapi.AllocationList{Data: []openapi.Allocation{}}
					for range count {
						list.Data = append(list.Data, openapi.Allocation{Id: "alloc", Ip: "10.0.2.15", Port: 25565, NodeId: "node"})
					}
					_ = json.NewEncoder(w).Encode(list)
				case "POST /api/application/servers":
					var req openapi.ServerCreateRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Allocations == nil || req.ContainerPort == nil || *req.ContainerPort != 25565 {
						t.Errorf("server publication: %+v, error %v", req, err)
					}
					auto, err := req.Allocations.AsServerAllocationAuto()
					if err != nil || auto.Auto.Ip == nil || *auto.Auto.Ip != "10.0.2.15" || *auto.Auto.PortStart != 25565 || *auto.Auto.PortEnd != 25565 {
						t.Errorf("automatic selection: %+v, error %v", auto, err)
					}
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"id":"server"}`))
				default:
					http.Error(w, "unexpected route", http.StatusNotFound)
				}
			}))
			defer srv.Close()
			f := &flow{api: &api{base: srv.URL, hc: srv.Client()}, nodeID: "node", report: &report{}, start: time.Now()}
			err := f.server(context.Background(), "egg")
			if (err == nil) != (count == 1) {
				t.Fatalf("seeded allocation count %d: %v", count, err)
			}
			if first := <-requests; first != "GET /api/application/nodes/node/allocations" {
				t.Fatalf("first request: %s", first)
			}
			if count == 0 && len(requests) != 0 {
				t.Fatal("server creation must stop when the seeded allocation is missing")
			}
			if count == 1 && (f.serverID != "server" || <-requests != "POST /api/application/servers") {
				t.Fatal("server creation did not use the seeded allocation")
			}
		})
	}
}

func TestNodeInstallUsesOnlyTheUIPin(t *testing.T) {
	pin := strings.TrimSuffix(strings.Repeat("AB:", 32), ":")
	module, err := filepath.Abs("../../../web/app/src/features/nodes/install-command.ts")
	if err != nil {
		t.Fatal(err)
	}
	f := &flow{nodeUIModule: module, origin: "https://release.example.com", fingerprint: "terminal-pin-must-not-be-used"}
	current := openapi.InstalledVersion{Version: "1.0.0-rc.1"}
	for _, tc := range []struct {
		name, command string
		pin           *string
		wantErr       bool
	}{
		{"pinned", "halvod enroll --panel https://panel.example.com --fingerprint " + pin + " --token token", &pin, false},
		{"public CA", "halvod enroll --panel https://panel.example.com --token token", nil, false},
		{"missing UI pin", "halvod enroll --panel https://panel.example.com --token token", &pin, true},
		{"unreported pin", "halvod enroll --panel https://panel.example.com --fingerprint " + pin + " --token token", nil, true},
		{"mismatched pin", "halvod enroll --panel https://panel.example.com --fingerprint other --token token", &pin, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command, err := f.nodeInstallCommand(context.Background(), openapi.Enrollment{Command: tc.command, Token: "token", PanelFingerprint: tc.pin}, "https://node.example.com:8443", current)
			if (err != nil) != tc.wantErr {
				t.Fatalf("command %q, error %v", command, err)
			}
			if !tc.wantErr && (strings.Contains(command, f.fingerprint) || !strings.Contains(command, "--public-host node.example.com")) {
				t.Fatalf("unexpected UI command: %s", command)
			}
			if !tc.wantErr && !strings.Contains(command, "--channel beta --version 1.0.0-rc.1") {
				t.Fatalf("UI command did not pin the release: %s", command)
			}
		})
	}
}

// The node gets a rootless Docker only when the run asks for it.
//
// Task: TASK-0585 AC-01
func TestNodeInstallDockerMode(t *testing.T) {
	module, err := filepath.Abs("../../../web/app/src/features/nodes/install-command.ts")
	if err != nil {
		t.Fatal(err)
	}
	enroll := openapi.Enrollment{Command: "halvod enroll --panel https://panel.example.com --token token", Token: "token"}
	for mode, want := range map[string]string{"": "", "root": "", "rootless": " --docker-mode 'rootless'"} {
		f := &flow{nodeUIModule: module, origin: "https://release.example.com", dockerMode: mode}
		command, err := f.nodeInstallCommand(context.Background(), enroll, "https://node.example.com:8443", openapi.InstalledVersion{Version: "1.0.0"})
		if err != nil {
			t.Fatal(err)
		}
		if _, got, _ := strings.Cut(command, shellQuote(f.origin+"/rel")); got != want {
			t.Errorf("mode %q: %s", mode, command)
		}
	}
}

func TestNestedVMLimitsRemainHardWhilePaperTargetIsReported(t *testing.T) {
	f := &flow{report: &report{}, paperCeiling: 15 * time.Minute}
	f.recordBudget("panel", 2*time.Minute, 2*time.Minute)
	f.recordPaperTime(699 * time.Second)
	f.recordPaperTime(15 * time.Minute)
	if f.overBudget != nil {
		t.Fatal("the exact limits and a missed nonblocking Paper target must pass")
	}
	f.recordBudget("panel", 2*time.Minute+time.Nanosecond, 2*time.Minute)
	f.recordPaperTime(15*time.Minute + time.Nanosecond)
	if f.overBudget == nil || !strings.Contains(f.overBudget.Error(), "panel") || !strings.Contains(f.overBudget.Error(), "Paper TCP") {
		t.Fatalf("both failures must survive: %v", f.overBudget)
	}
	if !strings.Contains(f.overBudget.Error(), "regression ceiling") {
		t.Fatalf("the ceiling must not be called the RC target: %v", f.overBudget)
	}
}

func TestNestedVMReportDoesNotClaimThePaperTargetOrVPSAcceptance(t *testing.T) {
	r := &report{path: filepath.Join(t.TempDir(), "report.md"), panel: 86 * time.Second,
		timed: 699 * time.Second, panelBudget: 2 * time.Minute, paperCeiling: 15 * time.Minute}
	if err := r.write(nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Command → Paper TCP connected: 11m39s", "RC VPS target 5m0s: MISSED",
		"regression ceiling 15m0s: met", "not a release blocker", "RC VPS measurement remains pending", "**Result: passed**"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("missing %q in report: %s", want, data)
		}
	}
}

// The run's signatures and indexes must pass the verifier every client
// runs; a format slip would otherwise only show inside the VM.
func TestSignedChannelIndexVerifies(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := runKeygen([]string{"-dir", key}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(key, seedFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("seed file: %v %v", fi, err)
	}
	manifest := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(manifest, []byte(`{"schema":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	idx := filepath.Join(dir, "stable.json")
	if err := runChannel([]string{"-key", key, "-out", idx, "-latest", "0.90.1",
		"-release", "0.90.0=" + manifest, "-release", "0.90.1=" + manifest, "-issued", "-1h", "-expires", "48h"}); err != nil {
		t.Fatal(err)
	}
	pubData, err := os.ReadFile(filepath.Join(key, pubFile)) //nolint:gosec // the test's temp dir
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(string(pubData))
	if err != nil {
		t.Fatal(err)
	}
	v, err := release.NewVerifier([]release.PublicKey{pub})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(idx)           //nolint:gosec // the test's temp dir
	sigs, _ := os.ReadFile(idx + ".sigs") //nolint:gosec // the test's temp dir
	vi, err := v.VerifyIndex(data, sigs, release.IndexCheck{Channel: "stable"})
	if err != nil {
		t.Fatalf("VerifyIndex: %v", err)
	}
	if got := vi.Index(); got.Latest != "0.90.1" || len(got.Releases) != 2 {
		t.Fatalf("index %+v", got)
	}
	// An expired index of the negative case is still validly signed.
	expired := filepath.Join(dir, "expired.json")
	if err := runChannel([]string{"-key", key, "-out", expired, "-latest", "0.90.0",
		"-release", "0.90.0=" + manifest, "-issued", "-960h", "-expires", "-264h"}); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(expired)           //nolint:gosec // the test's temp dir
	sigs, _ = os.ReadFile(expired + ".sigs") //nolint:gosec // the test's temp dir
	if _, err := v.VerifyIndex(data, sigs, release.IndexCheck{Channel: "stable"}); err == nil {
		t.Fatal("an expired index verified")
	}
	if _, err := v.VerifySigned(data, sigs, len(data)); err != nil {
		t.Fatalf("expired index signature: %v", err)
	}
}

func TestEggIndexIsSigned(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := runKeygen([]string{"-dir", key}); err != nil {
		t.Fatal(err)
	}
	egg := filepath.Join(dir, "paper.json")
	if err := os.WriteFile(egg, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "index.json")
	if err := runEggIndex([]string{"-key", key, "-out", out, "-egg", "paper=" + egg + "=https://10.0.2.2:10444/eggs/paper.json=PTDL_v2=Paper"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out + ".sigs"); err != nil {
		t.Fatal(err)
	}
	if err := runEggIndex([]string{"-key", key, "-out", out, "-egg", "paper=" + egg}); err == nil {
		t.Fatal("a malformed -egg was accepted")
	}
}

// RFC 6238 appendix B, SHA-1, truncated to the panel's six digits.
func TestTOTPVector(t *testing.T) {
	for _, c := range []struct {
		at   int64
		want string
	}{{59, "287082"}, {1111111109, "081804"}, {2000000000, "279037"}} {
		got, err := totp("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", time.Unix(c.at, 0))
		if err != nil || got != c.want {
			t.Errorf("totp(%d) = %q, %v; want %s", c.at, got, err, c.want)
		}
	}
}

func TestFingerprintPin(t *testing.T) {
	if _, err := newAPI("https://127.0.0.1:1", "AB:CD"); err == nil {
		t.Fatal("a short fingerprint was accepted")
	}
	fp := "AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99"
	if got := normFingerprint(fp); len(got) != 64 || got[:4] != "aabb" {
		t.Fatalf("normFingerprint = %q", got)
	}
}

// The dpkg/apt timeline is appended to a fmt format (TASK-0261): a percent
// sign would corrupt the diagnostics script, and both logs must be read.
func TestAptTimelineIsFormatSafe(t *testing.T) {
	if strings.Contains(aptTimeline, "%") {
		t.Fatal("aptTimeline must not contain a percent sign")
	}
	for _, want := range []string{"/var/log/dpkg.log", "/var/log/apt/term.log", "unpack|configure|trigproc", "|| true"} {
		if !strings.Contains(aptTimeline, want) {
			t.Fatalf("aptTimeline lacks %q", want)
		}
	}
}

// release:check criterion 6 (tools/releasecheck, installTargets) parses
// these rows; the pattern below is the one it uses.
func TestReportCarriesTheReleaseCheckMilestones(t *testing.T) {
	r := &report{}
	r.mark(milestonePanelUsable, 95*time.Second)
	r.mark(milestonePaperReachable, 4*time.Minute)
	text := strings.Join(r.lines, "\n")
	for name, want := range map[string]string{milestonePanelUsable: "1m35s", milestonePaperReachable: "4m0s"} {
		m := regexp.MustCompile(`(?m)\| ↳ ` + regexp.QuoteMeta(name) + ` \| ([^|]+) \|`).FindStringSubmatch(text)
		if len(m) != 2 || strings.TrimSpace(m[1]) != want {
			t.Fatalf("%s row = %q, want duration %s in:\n%s", name, m, want, text)
		}
	}
	src, err := os.ReadFile("flow.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []string{"f.report.mark(milestonePanelUsable, f.report.panel)", "f.report.mark(milestonePaperReachable, took)"} {
		if !strings.Contains(string(src), call) {
			t.Errorf("flow.go no longer records %s", call)
		}
	}
}
