package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

// AC: SPEC-0004 AC-38
func TestNearestRank(t *testing.T) {
	for _, tc := range []struct{ p, want float64 }{{0, 1}, {.5, 2}, {.99, 4}, {1, 4}} {
		got, err := Percentile([]float64{4, 1, 3, 2}, tc.p)
		if err != nil || got != tc.want {
			t.Fatalf("p %g: %g %v", tc.p, got, err)
		}
	}
	for _, v := range [][]float64{nil, {-1}, {math.NaN()}, {math.Inf(1)}} {
		if _, err := Percentile(v, .99); err == nil {
			t.Fatal("invalid sample accepted")
		}
	}
	for _, p := range []float64{-1, 2, math.NaN()} {
		if _, err := Percentile([]float64{1}, p); err == nil {
			t.Fatal("invalid percentile accepted")
		}
	}
	values := []float64{3, 1}
	_, _ = Percentile(values, .5)
	if values[0] != 3 {
		t.Fatal("mutated caller data")
	}
}

// AC: SPEC-0004 AC-38
func TestD43Memory(t *testing.T) {
	// Fake docker inspect uses the upstream multiplier in bytes at both edges.
	for _, limit := range []int64{1, 1024, 2047, 2048, 2049, 2252, 2253, 2355, 2356, 4095, 4096, 4097, 4300, 4505, 4506, 8192} {
		w, err := WingsMemory(limit)
		if err != nil {
			t.Fatalf("%d: %v", limit, err)
		}
		var inspect struct{ HostConfig struct{ Memory int64 } }
		raw, _ := json.Marshal(map[string]interface{}{"HostConfig": map[string]int64{"Memory": wingsLimitBytes(w)}})
		if err = json.Unmarshal(raw, &inspect); err != nil {
			t.Fatal(err)
		}
		if err = CheckMemory(limit, inspect.HostConfig.Memory); err != nil {
			t.Fatalf("L=%d W=%d: %v", limit, w, err)
		}
	}
	for l := int64(1); l <= 10000; l++ {
		w, err := WingsMemory(l)
		if err != nil {
			t.Fatalf("L=%d: %v", l, err)
		}
		if err = CheckMemory(l, wingsLimitBytes(w)); err != nil {
			t.Fatal(err)
		}
	}
	for _, limit := range []int64{0, -1, 1 << 31} {
		if _, err := WingsMemory(limit); err == nil {
			t.Fatal("invalid budget accepted")
		}
	}
	for _, actual := range []int64{0, 1024*(1<<20) + 1<<20 + 1} {
		if CheckMemory(1024, actual) == nil {
			t.Fatal("bad inspect memory accepted")
		}
	}
}

func ticks(population, good, total int) []ProbeRecord {
	out := make([]ProbeRecord, total)
	for i := range out {
		if i < good {
			out[i].Connected = population
		}
	}
	return out
}
func TestD70Boundaries(t *testing.T) {
	for _, tc := range []struct {
		pop, good, total int
		want             bool
	}{{94, 95, 100, false}, {95, 94, 100, false}, {95, 95, 100, true}, {100, 100, 100, true}, {0, 100, 100, false}} {
		if got := Valid(ticks(tc.pop, tc.good, tc.total), 100); got != tc.want {
			t.Fatalf("%+v: %t", tc, got)
		}
	}
	if Valid(nil, 5) || Valid(ticks(5, 10, 10), 0) {
		t.Fatal("empty/zero accepted")
	}
	if Valid(ticks(4, 100, 100), 5) {
		t.Fatal("validation profile permits a missing bot")
	}
}

// AC: SPEC-0004 AC-38
func TestD32(t *testing.T) {
	makeRuns := func(w, h float64) []Result {
		var out []Result
		for i := 0; i < 3; i++ {
			for _, v := range Variants {
				p := w
				if v != "wings-default" {
					p = h
				}
				out = append(out, Result{Variant: v, Valid: true, MSPT: Distribution{P99: p}})
			}
		}
		return out
	}
	for _, tc := range []struct {
		w, h float64
		pass bool
	}{{10, 11, true}, {10, 11.00001, false}, {100, 105, true}, {100, 105.00001, false}, {0, 1, true}} {
		d := Evaluate(makeRuns(tc.w, tc.h))
		if !d.Evaluated || d.Passed != tc.pass {
			t.Fatalf("%+v: %+v", tc, d)
		}
	}
	runs := makeRuns(100, 1)
	runs[1].Paper.OOMKills = 1
	if Evaluate(runs).Passed {
		t.Fatal("OOM accepted")
	}
	runs[1].Paper.OOMKills = ^uint64(0)
	runs[1].Velocity.OOMKills = 1
	if Evaluate(runs).Passed {
		t.Fatal("OOM counters overflowed into a pass")
	}
	runs = makeRuns(100, 1)
	runs[2].Paper.OOMKills = 1
	if !Evaluate(runs).Passed {
		t.Fatal("dedicated is incorrectly gated")
	}
	runs[0].Valid = false
	if Evaluate(runs).Evaluated {
		t.Fatal("invalid run evaluated")
	}
	if Evaluate(runs[:3]).Evaluated {
		t.Fatal("incomplete suite evaluated")
	}
}

func TestProbeVersionAndFixture(t *testing.T) {
	f, err := os.Open("testdata/probe.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	p, err := ParseProbe(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Ticks) != 3 || len(p.Spark) != 1 || len(p.Pregen) != 1 || p.Ticks[2].MS != 30 {
		t.Fatalf("%+v", p)
	}
	for _, raw := range []string{`{"version":2,"kind":"tick"}`, `{"version":1,"kind":"error"}`, `{"version":1,"kind":"unknown"}`, `{"version":1,"kind":"tick","ms":-1}`, "garbage"} {
		if _, err := ParseProbe(strings.NewReader(raw)); err == nil {
			t.Fatal("bad probe accepted", raw)
		}
	}
}

func TestGCAndCounters(t *testing.T) {
	gc, err := ParseGC(strings.NewReader("[1.000s][info][gc,start] GC(0) Pause Young\n[1.005s][info][gc] GC(0) Pause Young (Normal) (G1 Evacuation Pause) 42M->5M(128M) 5.000ms\n[2.000s][info][gc] GC(1) Concurrent Mark Cycle 20.000ms\n[3.000s][info][gc] GC(2) Pause Full 42M->5M(128M) 10.000ms\n"), 1, 2)
	if err != nil || gc != (GC{1, 5, 5}) {
		t.Fatalf("%+v %v", gc, err)
	}
	c, err := ParseCounters("usage_usec 5\nnr_periods 10\nnr_throttled 3\nthrottled_usec 40\n", "oom 1\noom_kill 1\n")
	if err != nil || c != (Counters{10, 3, 40, 1}) {
		t.Fatalf("%+v %v", c, err)
	}
	d, err := CounterDelta(Counters{2, 1, 10, 0}, c)
	if err != nil || d != (Counters{8, 2, 30, 1}) {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err = CounterDelta(c, Counters{}); err == nil {
		t.Fatal("counter reset accepted")
	}
	if _, err = ParseCounters("nr_periods nan", ""); err == nil {
		t.Fatal("bad counters accepted")
	}
	if _, err = ParseCounters("nr_periods 1", ""); err == nil {
		t.Fatal("missing counters accepted")
	}
}

func fixtureResult(t *testing.T, v string, rep int) Result {
	t.Helper()
	lock, err := LoadLock("../artifacts.lock")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := GetProfile("validation")
	return Result{Version: 1, Variant: v, Valid: true, Manifest: Manifest{Batch: "fixture", Sequence: (rep-1)*3 + slices.Index(Variants, v) + 1, BotManifests: map[string]string{"package.json": "manifest", "pnpm-lock.yaml": "lock", "pnpm-workspace.yaml": "workspace"}, BotLockSHA256: Hash([]byte("lock")), Version: 1, ID: fmt.Sprintf("%s-%d", v, rep), Variant: v, Repetition: rep, Profile: p, Seed: 731993, RouteSHA256: Hash([]byte("route")), Artifacts: lock.Artifacts, Kernel: "linux-test", Docker: "29", JDK: "21", Defaults: map[string]string{"paper": "upstream"}, ContainerRAMMiB: 2048, CPUPercent: 200, PackageInventory: "name version license"}, MSPT: Distribution{100, 1, 2, 3}, Spark: []ProbeRecord{{}, {}, {}}, KeepAliveRTT: Distribution{100, 1, 2, 3}, StatusPing: Distribution{100, .1, .2, .3}, MeasuredTicks: 100, HealthyTicks: 95, PregenMSPT: Distribution{100, 1, 2, 3}, PregenSeconds: 10, GeneratedChunks: 100, ChunksPerSecond: 10}
}

func TestResultSchemaAndDeterministicReport(t *testing.T) {
	var runs []Result
	for rep := 3; rep >= 1; rep-- {
		for _, v := range Variants {
			runs = append(runs, fixtureResult(t, v, rep))
		}
	}
	a, md, err := MakeReport(runs)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Index(string(md), "| halvod-dedicated #3 |") > strings.Index(string(md), "\nwings-default #1:") {
		t.Fatal("summary table interrupted by run details")
	}
	b, md2, err := MakeReport(runs)
	if err != nil || !bytes.Equal(a, b) || !bytes.Equal(md, md2) {
		t.Fatal("report changed")
	}
	var report Report
	if err = Decode(bytes.NewReader(a), &report); err != nil {
		t.Fatal(err)
	}
	if report.GateNumbers || !report.Decision.Passed || !strings.Contains(string(md), "not M3 gate numbers") {
		t.Fatal("validation mistaken for gate")
	}
	if bytes.Equal([]byte(report.Runs[0].Manifest.RouteSHA256), nil) {
		t.Fatal("missing route")
	}
	changed := append([]Result{}, runs...)
	changed[0].Manifest.Seed++
	if _, _, err = MakeReport(changed); err == nil {
		t.Fatal("different seed compared")
	}
	bad := fixtureResult(t, "wings-default", 1)
	bad.Manifest.Defaults = nil
	if bad.Validate() == nil {
		t.Fatal("missing default config accepted")
	}
	bad = fixtureResult(t, "wings-default", 1)
	bad.StatusPing.Count = 0
	if bad.Validate() == nil {
		t.Fatal("missing separate latency accepted")
	}
	if Decode(strings.NewReader(`{"unexpected":true}`), &Result{}) == nil {
		t.Fatal("unknown schema accepted")
	}
	if Decode(strings.NewReader(`{} {}`), &Result{}) == nil {
		t.Fatal("trailing JSON accepted")
	}
}
