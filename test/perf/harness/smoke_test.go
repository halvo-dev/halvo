package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AC: SPEC-0015 AC-05
func TestSmokeBoundsAndNoGateVerdict(t *testing.T) {
	p, err := GetProfile("smoke")
	if err != nil || p.Bots != 2 || p.MeasureSeconds != 60 || p.Repetitions != 1 {
		t.Fatalf("smoke bounds: %+v %v", p, err)
	}
	r := fixtureResult(t, "halvod-default", 1)
	r.Manifest.Profile = p
	r.Manifest.Artifacts = ProfileArtifacts(r.Manifest.Artifacts, p)
	p95 := 3.0
	r.Spark = []ProbeRecord{{Version: SparkSchemaVersion, Kind: "spark", Phase: "bots", ElapsedMS: 60000, P50: 2, P95: &p95, Max: 4}}
	data, md, err := MakeReport([]Result{r})
	if err != nil {
		t.Fatal(err)
	}
	var report Report
	if err = json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	// The opt-in smoke entry point supplies its freshly collected report. CI
	// exercises the same assertions on the offline fixture without measuring.
	if path := os.Getenv("HALVO_PERF_REPORT"); path != "" {
		root, openErr := os.OpenRoot(filepath.Dir(path))
		if openErr != nil {
			t.Fatal(openErr)
		}
		defer func() { _ = root.Close() }()
		f, openErr := root.Open(filepath.Base(path))
		if openErr != nil {
			t.Fatal(openErr)
		}
		defer func() { _ = f.Close() }()
		if err = Decode(f, &report); err != nil {
			t.Fatal(err)
		}
	}
	if report.GateNumbers || report.Decision.Evaluated || report.Decision.Passed || !strings.Contains(string(md), "smoke is never a gate verdict") {
		t.Fatalf("smoke claimed a verdict: %s", data)
	}
	if report.Profile != "smoke" || len(report.Runs) != 1 {
		t.Fatal("smoke requires one bounded run")
	}
	actual := report.Runs[0]
	if err = actual.Validate(); err != nil || !actual.Valid || actual.Paper.OOMKills > 0 || actual.Velocity.OOMKills > 0 || actual.DockerOOMKills > 0 {
		t.Fatalf("invalid smoke measurement: %v", err)
	}
	for _, window := range actual.Spark {
		if window.Version != SparkSchemaVersion || window.P99 != nil || window.P95 == nil {
			t.Fatal("smoke must preserve Spark p95 and explicitly unavailable p99 (D90)")
		}
	}
	// Even fabricated nine-run smoke input must not reach D32 evaluation.
	if Evaluate(append(make([]Result, 0, 9), r, r, r, r, r, r, r, r, r)).Evaluated {
		t.Fatal("smoke evaluated as a gate")
	}
	r.Manifest.Repetition = 2
	if r.Validate() == nil {
		t.Fatal("second smoke repetition accepted")
	}
}

// AC: SPEC-0015 AC-05
func TestSmokeRejectsMultipleOrWingsVariants(t *testing.T) {
	p, _ := GetProfile("smoke")
	for _, variant := range []string{"all", "wings-default", "halvod-dedicated"} {
		err := Run(context.Background(), "unused", "unused", variant, p, nil)
		if err == nil || !strings.Contains(err.Error(), "single halvod-default") {
			t.Fatalf("%s: %v", variant, err)
		}
	}
}

// AC: SPEC-0015 AC-05
func TestSmokeExcludesPelicanArtifacts(t *testing.T) {
	lock, err := LoadLock("../artifacts.lock")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := GetProfile("smoke")
	selected := ProfileArtifacts(lock.Artifacts, p)
	if len(selected) != len(lock.Artifacts)-6 {
		t.Fatalf("unexpected smoke artifacts: %+v", selected)
	}
	for _, artifact := range selected {
		switch artifact.ID {
		case "wings", "panel", "php", "mariadb", "paper-egg", "velocity-egg":
			t.Fatal("smoke includes Pelican fixture", artifact.ID)
		}
	}
	for _, name := range []string{"validation", "gate"} {
		full, _ := GetProfile(name)
		if len(ProfileArtifacts(lock.Artifacts, full)) != len(lock.Artifacts) {
			t.Fatal("full benchmark lost artifacts", name)
		}
	}
}

// AC: SPEC-0015 AC-05
func TestSparkUnavailableP99NeverBecomesP95(t *testing.T) {
	raw := "{\"version\":1,\"kind\":\"tick\",\"phase\":\"bots\",\"tick\":1,\"ms\":2,\"connected\":2}\n" +
		"{\"version\":2,\"kind\":\"spark\",\"phase\":\"bots\",\"elapsed_ms\":60000,\"p50_ms\":2,\"p95_ms\":3,\"p99_ms\":null,\"max_ms\":4}\n"
	probe, err := ParseProbe(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	r := fixtureResult(t, "halvod-default", 1)
	r.Manifest.Profile, _ = GetProfile("smoke")
	r.Spark = probe.Spark
	data, md, err := MakeReport([]Result{r})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"p99_ms": null`) || !strings.Contains(string(data), `"p95_ms": 3`) ||
		!strings.Contains(string(md), "p99 unavailable") || !strings.Contains(string(md), "median / p95 / max") {
		t.Fatalf("Spark availability was lost: %s\n%s", data, md)
	}
	if r.MSPT.P99 != 2 {
		t.Fatal("per-tick gate p99 was changed")
	}
	for _, bad := range []string{
		strings.ReplaceAll(raw, `"p95_ms":3`, `"p95_ms":1`),
		strings.ReplaceAll(raw, `"p95_ms":3`, `"p95_ms":5`),
		strings.ReplaceAll(raw, `"p95_ms":3,`, ""),
	} {
		if _, err = ParseProbe(strings.NewReader(bad)); err == nil {
			t.Fatal("missing or inconsistent Spark statistics accepted")
		}
	}
}

func TestAbsoluteSmokeProfile(t *testing.T) {
	profile, err := GetProfile("absolute")
	if err != nil || profile != (Profile{"absolute", 2000, 40, 120, 1200, 1}) || !profile.halvoOnly() {
		t.Fatalf("absolute smoke profile = %+v, %v", profile, err)
	}
	run := fixtureResult(t, "halvod-default", 1)
	run.Manifest.Profile = profile
	run.Manifest.Artifacts = ProfileArtifacts(run.Manifest.Artifacts, profile)
	if len(run.Manifest.Artifacts) == 0 {
		t.Fatal("absolute smoke requires Halvo fixtures")
	}
	for _, artifact := range run.Manifest.Artifacts {
		switch artifact.ID {
		case "wings", "panel", "php", "mariadb", "paper-egg", "velocity-egg":
			t.Fatalf("absolute smoke selected %s", artifact.ID)
		}
	}
	if err := run.Validate(); err == nil {
		t.Fatal("accepted a run without observed Docker memory limits")
	}
	run.MemoryLimits = &MemoryLimits{PaperBytes: 2048 << 20, VelocityBytes: 1024 << 20}
	run.Spark = make([]ProbeRecord, 20)
	if err := run.Validate(); err != nil {
		t.Fatal(err)
	}
	_, md, err := MakeReport([]Result{run})
	if err != nil || !strings.Contains(string(md), "## Measured benchmark") || strings.Contains(string(md), "D32:") {
		t.Fatalf("absolute smoke report = %s, %v", md, err)
	}
	for _, variant := range []string{"wings-default", "halvod-dedicated"} {
		run.Variant, run.Manifest.Variant = variant, variant
		if err := run.Validate(); err == nil {
			t.Fatalf("accepted variant %s", variant)
		}
	}
}
