package harness

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
)

func WriteReport(dir, name string, data, markdown []byte) error {
	if !safeName.MatchString(name) {
		return errors.New("report output must be a simple basename")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err = root.MkdirAll("results", 0700); err != nil {
		return err
	}
	if err = root.WriteFile("results/"+name+".json", data, 0600); err != nil {
		return err
	}
	return root.WriteFile("results/"+name+".md", markdown, 0600)
}

type Manifest struct {
	Batch            string            `json:"batch"`
	Sequence         int               `json:"sequence"`
	BotManifests     map[string]string `json:"bot_manifests"`
	BotLockSHA256    string            `json:"bot_lock_sha256"`
	Version          int               `json:"version"`
	ID               string            `json:"id"`
	Variant          string            `json:"variant"`
	Repetition       int               `json:"repetition"`
	Profile          Profile           `json:"profile"`
	Seed             int64             `json:"seed"`
	RouteSHA256      string            `json:"route_sha256"`
	Artifacts        []Artifact        `json:"artifacts"`
	Kernel           string            `json:"kernel"`
	Docker           string            `json:"docker"`
	JDK              string            `json:"jdk"`
	Defaults         map[string]string `json:"upstream_defaults"`
	ContainerRAMMiB  int64             `json:"container_ram_mib"`
	CPUPercent       int               `json:"cpu_percent"`
	PackageInventory string            `json:"jdk_os_package_inventory"`
}

type Result struct {
	Version          int           `json:"version"`
	Manifest         Manifest      `json:"manifest"`
	Variant          string        `json:"variant"`
	Valid            bool          `json:"valid"`
	InvalidReason    string        `json:"invalid_reason,omitempty"`
	MSPT             Distribution  `json:"mspt"`
	Spark            []ProbeRecord `json:"spark_1m_windows"`
	GC               GC            `json:"gc"`
	Paper            Counters      `json:"paper_cgroup"`
	Velocity         Counters      `json:"velocity_cgroup"`
	DockerOOMKills   uint64        `json:"docker_oom_kills"`
	KeepAliveRTT     Distribution  `json:"client_velocity_backend_keepalive_rtt"`
	StatusPing       Distribution  `json:"velocity_backend_status_ping"`
	DisconnectedBots []string      `json:"disconnected_bots"`
	MeasuredTicks    int           `json:"measured_ticks"`
	HealthyTicks     int           `json:"healthy_ticks"`
	PregenMSPT       Distribution  `json:"pregen_mspt"`
	PregenSeconds    float64       `json:"pregen_seconds"`
	GeneratedChunks  int           `json:"generated_chunks"`
	ChunksPerSecond  float64       `json:"chunks_per_second"`
	MemoryLimits     *MemoryLimits `json:"memory_limits,omitempty"`
}

type MemoryLimits struct {
	PaperBytes    int64 `json:"paper_bytes"`
	VelocityBytes int64 `json:"velocity_bytes"`
}

func Hash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func Encode(value interface{}) ([]byte, error) { return json.MarshalIndent(value, "", "  ") }

func Decode(r io.Reader, value interface{}) error {
	d := json.NewDecoder(io.LimitReader(r, 64<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return err
	}
	if err := d.Decode(new(interface{})); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON data")
	}
	return nil
}

func (r Result) Validate() error {
	m := r.Manifest
	p, err := GetProfile(m.Profile.Name)
	if err != nil {
		return err
	}
	if r.Version != SchemaVersion || m.Version != SchemaVersion || !slices.Contains(Variants, r.Variant) || m.Variant != r.Variant || m.Repetition < 1 || m.Repetition > p.Repetitions || m.Profile != p {
		return errors.New("invalid result identity/profile")
	}
	if p.halvoOnly() && r.Variant != "halvod-default" {
		return fmt.Errorf("%s requires the single halvod-default variant", p.Name)
	}
	if p.Name == "absolute" && r.MemoryLimits == nil {
		return errors.New("absolute smoke requires measured Docker memory limits")
	}
	if m.Batch == "" || m.Sequence != (m.Repetition-1)*3+slices.Index(Variants, r.Variant)+1 || len(m.BotManifests) != 3 || m.BotLockSHA256 != Hash([]byte(m.BotManifests["pnpm-lock.yaml"])) {
		return errors.New("missing batch, interleaving or bot closure provenance")
	}
	if m.ID == "" || len(m.RouteSHA256) != 64 || len(m.Artifacts) == 0 || len(m.Defaults) == 0 || m.Kernel == "" || m.Docker == "" || m.JDK == "" || m.PackageInventory == "" || m.ContainerRAMMiB <= 0 || m.CPUPercent <= 0 {
		return errors.New("incomplete reproducibility manifest")
	}
	for _, a := range m.Artifacts {
		if err := a.Validate(); err != nil {
			return err
		}
	}
	if _, err := hex.DecodeString(m.RouteSHA256); err != nil {
		return err
	}
	if !r.Valid {
		if r.InvalidReason == "" {
			return errors.New("invalid run requires a reason")
		}
		return nil
	}
	if r.InvalidReason != "" || r.MeasuredTicks == 0 || r.HealthyTicks*100 < r.MeasuredTicks*95 || r.HealthyTicks > r.MeasuredTicks {
		return errors.New("validity counters disagree")
	}
	if r.MSPT.Count != r.MeasuredTicks || r.PregenSeconds <= 0 || r.GeneratedChunks <= 0 || r.ChunksPerSecond <= 0 || len(r.Spark) < p.MeasureSeconds/60 {
		return errors.New("missing measured metrics")
	}
	for _, d := range []Distribution{r.MSPT, r.KeepAliveRTT, r.StatusPing, r.PregenMSPT} {
		if d.Count <= 0 || d.P50 < 0 || d.P99 < d.P50 || d.Max < d.P99 {
			return errors.New("missing or inconsistent distribution")
		}
	}
	return nil
}

type Report struct {
	Version     int      `json:"version"`
	Profile     string   `json:"profile"`
	GateNumbers bool     `json:"gate_numbers"`
	Decision    Decision `json:"d32"`
	Runs        []Result `json:"runs"`
}

// MakeReport is pure: no clocks, environment, map iteration or source file order affects bytes.
func MakeReport(runs []Result) ([]byte, []byte, error) {
	if len(runs) == 0 {
		return nil, nil, errors.New("no runs")
	}
	runs = slices.Clone(runs)
	slices.SortFunc(runs, func(a, b Result) int {
		if a.Manifest.Repetition != b.Manifest.Repetition {
			return a.Manifest.Repetition - b.Manifest.Repetition
		}
		return slices.Index(Variants, a.Variant) - slices.Index(Variants, b.Variant)
	})
	seen := map[string]bool{}
	first := runs[0].Manifest
	for _, r := range runs {
		if err := r.Validate(); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", r.Manifest.ID, err)
		}
		m := r.Manifest
		key := fmt.Sprintf("%s/%d", r.Variant, m.Repetition)
		if seen[key] {
			return nil, nil, errors.New("duplicate variant/repetition")
		}
		seen[key] = true
		if m.Batch != first.Batch || m.BotLockSHA256 != first.BotLockSHA256 || m.JDK != first.JDK || m.Profile != first.Profile || m.Seed != first.Seed || m.RouteSHA256 != first.RouteSHA256 || m.Kernel != first.Kernel || m.Docker != first.Docker || m.ContainerRAMMiB != first.ContainerRAMMiB || m.CPUPercent != first.CPUPercent {
			return nil, nil, errors.New("run comparison conditions differ")
		}
		a, _ := Encode(m.Artifacts)
		b, _ := Encode(first.Artifacts)
		if !bytes.Equal(a, b) {
			return nil, nil, errors.New("run artifact pins differ")
		}
	}
	report := Report{SchemaVersion, first.Profile.Name, first.Profile.Name == "gate", Evaluate(runs), runs}
	data, err := Encode(report)
	if err != nil {
		return nil, nil, err
	}
	var md bytes.Buffer
	if report.Profile == "absolute" {
		md.WriteString("## Measured benchmark\n\n")
	} else {
		fmt.Fprintf(&md, "# Halvo benchmark (%s)\n\n", report.Profile)
		if !report.GateNumbers {
			md.WriteString("VM validation only. These numbers are not M3 gate numbers (ADR-0040.6).\n\n")
		}
		fmt.Fprintf(&md, "D32: evaluated=%t, passed=%t; %s\n\n", report.Decision.Evaluated, report.Decision.Passed, report.Decision.Reason)
		fmt.Fprintf(&md, "Median MSPT p99: Wings %.6f ms, halvod-default %.6f ms; threshold %.6f ms.\n\n", report.Decision.WingsMedian, report.Decision.HalvoMedian, report.Decision.Threshold)
	}
	md.WriteString("| Run | Valid | MSPT p50 / p99 / max (ms) | GC count / total / max (ms) | Paper throttle periods / us | Velocity throttle periods / us | OOM Paper / Velocity / Docker | Keep-alive p50 / p99 (ms) | Status ping p50 / p99 (ms) | Chunks/s |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range runs {
		fmt.Fprintf(&md, "| %s #%d | %t | %.6f / %.6f / %.6f | %d / %.6f / %.6f | %d / %d | %d / %d | %d / %d / %d | %.6f / %.6f | %.6f / %.6f | %.6f |\n", r.Variant, r.Manifest.Repetition, r.Valid, r.MSPT.P50, r.MSPT.P99, r.MSPT.Max, r.GC.Count, r.GC.TotalMS, r.GC.MaxMS, r.Paper.ThrottledPeriods, r.Paper.ThrottledUS, r.Velocity.ThrottledPeriods, r.Velocity.ThrottledUS, r.Paper.OOMKills, r.Velocity.OOMKills, r.DockerOOMKills, r.KeepAliveRTT.P50, r.KeepAliveRTT.P99, r.StatusPing.P50, r.StatusPing.P99, r.ChunksPerSecond)
	}
	for _, r := range runs {
		fmt.Fprintf(&md, "\n%s #%d: %d/%d healthy ticks; disconnected bots: %v; pregen %.6f s, %d chunks, MSPT %.6f / %.6f / %.6f ms.\n\n", r.Variant, r.Manifest.Repetition, r.HealthyTicks, r.MeasuredTicks, r.DisconnectedBots, r.PregenSeconds, r.GeneratedChunks, r.PregenMSPT.P50, r.PregenMSPT.P99, r.PregenMSPT.Max)
		for _, w := range r.Spark {
			if w.P99 != nil {
				fmt.Fprintf(&md, "spark 1m @ %d ms: %.6f / %.6f / %.6f ms (median / p99 / max; legacy sample).\n\n", w.ElapsedMS, w.P50, *w.P99, w.Max)
			} else {
				p95 := "unavailable"
				if w.P95 != nil {
					p95 = fmt.Sprintf("%.6f", *w.P95)
				}
				fmt.Fprintf(&md, "spark 1m @ %d ms: %.6f / %s / %.6f ms (median / p95 / max); p99 unavailable in the public API (D90).\n\n", w.ElapsedMS, w.P50, p95, w.Max)
			}
		}
	}
	return append(data, '\n'), md.Bytes(), nil
}
