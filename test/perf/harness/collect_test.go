package harness

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Bot phase of the validation profile: markers at JVM uptime 100 s and
// 280.5 s, one tick every 50 ms and spark windows at 60, 120 and 180 s.
const (
	fixturePhaseStartMS = 100000
	fixturePhaseMS      = 180500
	fixtureTickMS       = 50
)

func fixtureProbe(skip func(elapsed int64) bool, extra string) string {
	var probe strings.Builder
	probe.WriteString("{\"version\":1,\"kind\":\"phase\",\"phase\":\"pregen\",\"ms\":1000}\n")
	probe.WriteString("{\"version\":1,\"kind\":\"tick\",\"phase\":\"pregen\",\"tick\":1,\"elapsed_ms\":50,\"ms\":15}\n")
	probe.WriteString("{\"version\":1,\"kind\":\"phase\",\"phase\":\"idle\",\"ms\":50000}\n")
	fmt.Fprintf(&probe, "{\"version\":1,\"kind\":\"phase\",\"phase\":\"bots\",\"ms\":%d}\n", fixturePhaseStartMS)
	tick := int64(1000)
	for elapsed := int64(fixtureTickMS); elapsed <= fixturePhaseMS-fixtureTickMS; elapsed += fixtureTickMS {
		tick++
		if skip != nil && skip(elapsed) {
			continue
		}
		fmt.Fprintf(&probe, "{\"version\":1,\"kind\":\"tick\",\"phase\":\"bots\",\"tick\":%d,\"elapsed_ms\":%d,\"ms\":10,\"connected\":5}\n", tick, elapsed)
		if elapsed%60000 == 0 {
			fmt.Fprintf(&probe, "{\"version\":1,\"kind\":\"spark\",\"phase\":\"bots\",\"elapsed_ms\":%d,\"p50_ms\":10,\"p99_ms\":10,\"max_ms\":10}\n", elapsed)
		}
	}
	probe.WriteString(extra)
	fmt.Fprintf(&probe, "{\"version\":1,\"kind\":\"phase\",\"phase\":\"idle\",\"ms\":%d}\n", fixturePhaseStartMS+fixturePhaseMS)
	return probe.String()
}

func rawFixture(t *testing.T, dir string, r Result) {
	t.Helper()
	rawFixtureProbe(t, dir, r, fixtureProbe(nil, ""))
}

func rawFixtureProbe(t *testing.T, dir string, r Result, probe string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// The driver's monotonic clock spans the measurement sleep (180.2 s).
	raw := RawMeasurement{BotStartNS: 5_000_000_000, BotEndNS: 5_000_000_000 + 180_200_000_000, Manifest: r.Manifest, PaperAfter: Counters{10, 1, 100, 0}, VelocityAfter: Counters{10, 0, 0, 0}, PregenSeconds: 10, GeneratedChunks: 100, GCStartSeconds: 100, GCEndSeconds: 280.5}
	data, err := Encode(raw)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"measurement.json": string(data), "gc.log": "[1.500s][info][gc] GC(0) Pause Young 12M->5M(128M) 1.000ms\n[150.500s][info][gc] GC(1) Pause Young 12M->5M(128M) 2.000ms\n", "bots.jsonl": "{\"version\":1,\"kind\":\"keepalive\",\"monotonic_ns\":\"6000000000\",\"elapsed_ms\":120001,\"ms\":2,\"bot\":\"hb000\"}\n{\"version\":1,\"kind\":\"disconnected\",\"bot\":\"hb004\"}\n", "status-ping.jsonl": "{\"ms\":0.25}\n", "probe.jsonl": probe}
	for name, content := range files {
		if err = os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCollectRejectsIncompleteBotPhase(t *testing.T) {
	r := fixtureResult(t, "wings-default", 1)
	cases := map[string]string{
		"missing prefix":   fixtureProbe(func(e int64) bool { return e <= 3000 }, ""),
		"missing suffix":   fixtureProbe(func(e int64) bool { return e >= fixturePhaseMS-3000 }, ""),
		"duplicate window": fixtureProbe(nil, "{\"version\":1,\"kind\":\"spark\",\"phase\":\"bots\",\"elapsed_ms\":180400,\"p50_ms\":1,\"p99_ms\":1,\"max_ms\":1}\n"),
		"missing window":   strings.Replace(fixtureProbe(nil, ""), "{\"version\":1,\"kind\":\"spark\",\"phase\":\"bots\",\"elapsed_ms\":120000,\"p50_ms\":10,\"p99_ms\":10,\"max_ms\":10}\n", "", 1),
		"repeated window":  strings.Replace(fixtureProbe(nil, ""), "\"kind\":\"spark\",\"phase\":\"bots\",\"elapsed_ms\":120000", "\"kind\":\"spark\",\"phase\":\"bots\",\"elapsed_ms\":60050", 1),
		"no end marker":    strings.TrimSuffix(fixtureProbe(nil, ""), fmt.Sprintf("{\"version\":1,\"kind\":\"phase\",\"phase\":\"idle\",\"ms\":%d}\n", fixturePhaseStartMS+fixturePhaseMS)),
		"short phase":      strings.Replace(fixtureProbe(func(e int64) bool { return e > 90000 }, ""), fmt.Sprintf("\"ms\":%d}", fixturePhaseStartMS+fixturePhaseMS), "\"ms\":190100}", 1),
	}
	for name, probe := range cases {
		dir := filepath.Join(t.TempDir(), "run")
		rawFixtureProbe(t, dir, r, probe)
		_, err := Collect(dir)
		if err == nil {
			t.Errorf("%s: incomplete bot phase was evaluated", name)
			continue
		}
		t.Logf("%s: %v", name, err)
	}
	// The driver's clock must agree with the probe's phase markers.
	dir := filepath.Join(t.TempDir(), "run")
	rawFixture(t, dir, r)
	// Through an os.Root: the file name is fixed and cannot leave the run directory.
	runRoot, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runRoot.Close() }()
	data, err := runRoot.ReadFile("measurement.json")
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte("185200000000"), []byte("125200000000"), 1)
	if err = runRoot.WriteFile("measurement.json", data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Collect(dir); err == nil || !strings.Contains(err.Error(), "measurement clock") {
		t.Error("driver clock shorter than the profile was accepted", err)
	}
}

func TestCollectAndReReportFromRawData(t *testing.T) {
	root := t.TempDir()
	var runs []Result
	for rep := 1; rep <= 3; rep++ {
		for _, v := range Variants {
			r := fixtureResult(t, v, rep)
			dir := filepath.Join(root, r.Manifest.ID)
			rawFixture(t, dir, r)
			actual, err := Collect(dir)
			if err != nil {
				t.Fatal(err)
			}
			if !actual.Valid || actual.MSPT.P99 != 10 || actual.KeepAliveRTT.P99 != 2 || actual.StatusPing.P99 != .25 || actual.GC.Count != 1 || len(actual.DisconnectedBots) != 1 {
				t.Fatalf("%+v", actual)
			}
			runs = append(runs, actual)
		}
	}
	a, md, err := MakeReport(runs)
	if err != nil {
		t.Fatal(err)
	}
	var repeated []Result
	for i := len(runs) - 1; i >= 0; i-- {
		r, err := Collect(filepath.Join(root, runs[i].Manifest.ID))
		if err != nil {
			t.Fatal(err)
		}
		repeated = append(repeated, r)
	}
	b, md2, err := MakeReport(repeated)
	if err != nil || !bytes.Equal(a, b) || !bytes.Equal(md, md2) {
		t.Fatal("raw re-report is not byte-identical", err)
	}
}

func TestCollectMarksInsufficientPopulationInvalid(t *testing.T) {
	dir := t.TempDir()
	rawFixture(t, dir, fixtureResult(t, "wings-default", 1))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile("probe.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte(`"connected":5`), []byte(`"connected":4`))
	if err = root.WriteFile("probe.jsonl", data, 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Collect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r.Valid || r.InvalidReason == "" {
		t.Fatal("invalid population evaluated")
	}
}
