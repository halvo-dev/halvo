// Package harness implements the SPEC-0004 benchmark without a Docker dependency.
package harness

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const SchemaVersion = 1

// SparkSchemaVersion distinguishes explicit p95/p99 availability from legacy p99 samples.
const SparkSchemaVersion = 2

var Variants = []string{"wings-default", "halvod-default", "halvod-dedicated"}

type Profile struct {
	Name           string `json:"name"`
	Radius         int    `json:"radius"`
	Bots           int    `json:"bots"`
	WarmupSeconds  int    `json:"warmup_seconds"`
	MeasureSeconds int    `json:"measure_seconds"`
	Repetitions    int    `json:"repetitions"`
}

func (p Profile) halvoOnly() bool {
	return p.Name == "smoke" || p.Name == "absolute"
}

func GetProfile(name string) (Profile, error) {
	switch name {
	case "gate":
		return Profile{name, 2000, 40, 120, 1200, 3}, nil
	case "validation":
		return Profile{name, 250, 5, 120, 180, 3}, nil
	case "smoke":
		return Profile{name, 32, 2, 10, 60, 1}, nil
	case "absolute":
		return Profile{name, 2000, 40, 120, 1200, 1}, nil
	default:
		return Profile{}, fmt.Errorf("unknown profile %q", name)
	}
}

type Distribution struct {
	Count int     `json:"count"`
	P50   float64 `json:"p50_ms"`
	P99   float64 `json:"p99_ms"`
	Max   float64 `json:"max_ms"`
}

// Percentile uses nearest rank (ceil(p*n)), including p=0 and p=1.
func Percentile(values []float64, p float64) (float64, error) {
	if len(values) == 0 || math.IsNaN(p) || p < 0 || p > 1 {
		return 0, errors.New("empty samples or invalid percentile")
	}
	v := slices.Clone(values)
	for _, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) || x < 0 {
			return 0, errors.New("invalid sample")
		}
	}
	slices.Sort(v)
	return v[max(0, int(math.Ceil(p*float64(len(v))))-1)], nil
}

func Summarize(values []float64) (Distribution, error) {
	p50, err := Percentile(values, .5)
	if err != nil {
		return Distribution{}, err
	}
	p99, _ := Percentile(values, .99)
	maxValue, _ := Percentile(values, 1)
	return Distribution{len(values), p50, p99, maxValue}, nil
}

type GC struct {
	Count   uint64  `json:"pause_count"`
	TotalMS float64 `json:"total_ms"`
	MaxMS   float64 `json:"max_ms"`
}
type Counters struct {
	Periods          uint64 `json:"periods"`
	ThrottledPeriods uint64 `json:"throttled_periods"`
	ThrottledUS      uint64 `json:"throttled_us"`
	OOMKills         uint64 `json:"oom_kills"`
}

func CounterDelta(before, after Counters) (Counters, error) {
	if after.Periods < before.Periods || after.ThrottledPeriods < before.ThrottledPeriods || after.ThrottledUS < before.ThrottledUS || after.OOMKills < before.OOMKills {
		return Counters{}, errors.New("cgroup counter reset during measurement")
	}
	return Counters{after.Periods - before.Periods, after.ThrottledPeriods - before.ThrottledPeriods, after.ThrottledUS - before.ThrottledUS, after.OOMKills - before.OOMKills}, nil
}

func ParseCounters(cpu, memory string) (Counters, error) {
	fields := map[string]uint64{}
	for line := range strings.SplitSeq(cpu+"\n"+memory, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 {
			return Counters{}, errors.New("malformed cgroup counter")
		}
		n, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return Counters{}, fmt.Errorf("cgroup counter: %w", err)
		}
		fields[f[0]] = n
	}
	for _, key := range []string{"nr_periods", "nr_throttled", "throttled_usec", "oom_kill"} {
		if _, ok := fields[key]; !ok {
			return Counters{}, fmt.Errorf("missing counter %s", key)
		}
	}
	return Counters{fields["nr_periods"], fields["nr_throttled"], fields["throttled_usec"], fields["oom_kill"]}, nil
}

var pausePattern = regexp.MustCompile(`\[([0-9.]+)s\].*\[gc\s*\].*Pause .* ([0-9.]+)ms$`)

// ParseGC counts completed pause records, never the gc,start line or concurrent cycles.
func ParseGC(r io.Reader, startSeconds, endSeconds float64) (GC, error) {
	var out GC
	s := bufio.NewScanner(r)
	for s.Scan() {
		m := pausePattern.FindStringSubmatch(s.Text())
		if m == nil {
			continue
		}
		at, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return GC{}, err
		}
		ms, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			return GC{}, err
		}
		if at >= startSeconds && at <= endSeconds {
			out.Count++
			out.TotalMS += ms
			out.MaxMS = max(out.MaxMS, ms)
		}
	}
	return out, s.Err()
}

type ProbeRecord struct {
	Version   int      `json:"version"`
	Kind      string   `json:"kind"`
	Phase     string   `json:"phase"`
	Tick      int64    `json:"tick"`
	ElapsedMS int64    `json:"elapsed_ms"`
	MS        float64  `json:"ms"`
	Connected int      `json:"connected"`
	P50       float64  `json:"p50_ms"`
	P95       *float64 `json:"p95_ms,omitempty"`
	P99       *float64 `json:"p99_ms"`
	Max       float64  `json:"max_ms"`
}

type Probe struct {
	Ticks  []ProbeRecord
	Spark  []ProbeRecord
	Pregen []float64
	// Phases keeps every phase marker in stream order; "ms" is JVM uptime.
	Phases []ProbeRecord
}

func ParseProbe(r io.Reader) (Probe, error) {
	var out Probe
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), 65536)
	var previous int64 = -1
	previousPhase := ""
	for s.Scan() {
		var x ProbeRecord
		if err := json.Unmarshal(s.Bytes(), &x); err != nil {
			return out, fmt.Errorf("probe record: %w", err)
		}
		if x.Version != SchemaVersion && (x.Version != SparkSchemaVersion || x.Kind != "spark") {
			return out, errors.New("unsupported probe version")
		}
		if x.Kind == "error" {
			return out, errors.New("probe reported an error")
		}
		switch x.Kind {
		case "phase":
			if x.Phase != "pregen" && x.Phase != "bots" && x.Phase != "idle" {
				return out, errors.New("unknown probe phase")
			}
			if n := len(out.Phases); x.MS < 0 || (n > 0 && x.MS < out.Phases[n-1].MS) {
				return out, errors.New("probe phase markers are not monotonic")
			}
			out.Phases = append(out.Phases, x)
			previousPhase = ""
			continue
		case "tick":
			if x.Tick <= previous || x.Connected < 0 || x.MS < 0 || math.IsNaN(x.MS) || math.IsInf(x.MS, 0) {
				return out, errors.New("invalid tick record")
			}
			if x.Phase == previousPhase && x.Tick != previous+1 {
				return out, errors.New("missing tick in probe stream")
			}
			previous = x.Tick
			previousPhase = x.Phase
			switch x.Phase {
			case "bots":
				out.Ticks = append(out.Ticks, x)
			case "pregen":
				out.Pregen = append(out.Pregen, x.MS)
			}
		case "spark":
			if x.Phase == "bots" {
				if (x.Version == SchemaVersion && x.P99 == nil) || (x.Version == SparkSchemaVersion && x.P95 == nil) {
					return out, errors.New("missing spark percentile/availability")
				}
				upper := x.P99
				if upper == nil {
					upper = x.P95
				}
				if upper == nil || x.P50 < 0 || *upper < x.P50 || x.Max < *upper {
					return out, errors.New("invalid spark record")
				}
				if x.P95 != nil && (*x.P95 < x.P50 || x.Max < *x.P95 || (x.P99 != nil && *x.P95 > *x.P99)) {
					return out, errors.New("invalid spark p95 record")
				}
				out.Spark = append(out.Spark, x)
			}
		default:
			return out, fmt.Errorf("unknown probe kind %q", x.Kind)
		}
	}
	return out, s.Err()
}

// Bounds of the bot-phase coverage check. A tick can legitimately end later
// than its scheduled time under load, so these are tolerances, not targets.
const (
	phaseEdgeMS      = 2000  // first/last bot tick vs. phase start/end
	phaseOverrunMS   = 30000 // probe bot phase longer than the profile
	hostProbeSkewMS  = 15000 // probe phase vs. the driver's monotonic clock
	tickRateMS       = 50    // 20 TPS upper bound
	tickCatchUpTicks = 40    // vanilla catch-up after a lag spike (2 s)
	sparkWindowMS    = 60000
)

// CheckBotPhase proves that the parsed ticks and spark windows cover the whole
// bot phase of the profile, bounded by the probe's phase markers and the
// driver's raw monotonic timestamps. A stream that lost a prefix or suffix of
// the phase, or repeats a spark window, is rejected instead of evaluated.
func CheckBotPhase(p Probe, profile Profile, botStartNS, botEndNS int64) error {
	var start, end *ProbeRecord
	for i := range p.Phases {
		if p.Phases[i].Phase != "bots" {
			continue
		}
		if start != nil {
			return errors.New("probe has more than one bot phase")
		}
		start = &p.Phases[i]
		if i+1 < len(p.Phases) {
			end = &p.Phases[i+1]
		}
	}
	if start == nil || end == nil || end.Phase != "idle" {
		return errors.New("probe bot phase has no start or end marker")
	}
	measureMS := int64(profile.MeasureSeconds) * 1000
	duration := int64(end.MS - start.MS)
	if duration < measureMS || duration > measureMS+phaseOverrunMS {
		return fmt.Errorf("probe bot phase lasted %d ms, profile requires %d ms", duration, measureMS)
	}
	host := (botEndNS - botStartNS) / 1_000_000
	if host < measureMS || host-duration > hostProbeSkewMS || duration-host > hostProbeSkewMS {
		return errors.New("probe bot phase disagrees with the driver's measurement clock")
	}
	if len(p.Ticks) == 0 {
		return errors.New("probe bot phase has no ticks")
	}
	if int64(len(p.Ticks)) > duration/tickRateMS+tickCatchUpTicks {
		return errors.New("more bot ticks than the phase duration allows")
	}
	var last int64 = -1
	for _, t := range p.Ticks {
		if t.ElapsedMS < last || t.ElapsedMS > duration {
			return errors.New("bot tick timestamps are not monotonic within the phase")
		}
		last = t.ElapsedMS
	}
	if p.Ticks[0].ElapsedMS > phaseEdgeMS {
		return errors.New("probe stream lost the start of the bot phase")
	}
	if last < duration-phaseEdgeMS {
		return errors.New("probe stream lost the end of the bot phase")
	}
	if int64(len(p.Spark)) != last/sparkWindowMS {
		return fmt.Errorf("expected %d spark 1-minute windows, got %d", last/sparkWindowMS, len(p.Spark))
	}
	for i, w := range p.Spark {
		k := int64(i + 1)
		if w.ElapsedMS < k*sparkWindowMS || w.ElapsedMS >= (k+1)*sparkWindowMS {
			return errors.New("spark windows are not unique monotonic 60 s samples")
		}
	}
	return nil
}

// Valid implements D70 using integer arithmetic so boundary values are exact.
func Valid(ticks []ProbeRecord, planned int) bool {
	if len(ticks) == 0 || planned <= 0 {
		return false
	}
	good := 0
	for _, t := range ticks {
		if int64(t.Connected)*100 >= int64(planned)*95 {
			good++
		}
	}
	return int64(good)*100 >= int64(len(ticks))*95
}

func wingsLimitBytes(w int64) int64 {
	percent := int64(105)
	if w <= 2048 {
		percent = 115
	} else if w <= 4096 {
		percent = 110
	}
	return w * (1 << 20) * percent / 100
}

// WingsMemory finds the panel setting nearest to L, within D43's 1 MiB tolerance.
// The multiplier has downward discontinuities at 2048/4096: binary search is wrong.
func WingsMemory(limitMiB int64) (int64, error) {
	if limitMiB < 1 || limitMiB > 1<<30 {
		return 0, errors.New("invalid memory budget")
	}
	best := int64(0)
	distance := int64(math.MaxInt64)
	for _, band := range []struct{ lo, hi, p int64 }{{1, 2048, 115}, {2049, 4096, 110}, {4097, 1 << 30, 105}} {
		for _, candidate := range []int64{min(band.hi, limitMiB*100/band.p), max(band.lo, limitMiB*100/band.p+1)} {
			if candidate < band.lo || candidate > band.hi {
				continue
			}
			delta := wingsLimitBytes(candidate) - limitMiB*(1<<20)
			if delta < 0 {
				delta = -delta
			}
			if delta < distance {
				best = candidate
				distance = delta
			}
		}
	}
	if best == 0 {
		return 0, errors.New("budget cannot fit Wings")
	}
	if err := CheckMemory(limitMiB, wingsLimitBytes(best)); err != nil {
		return 0, err
	}
	return best, nil
}

// CheckMemory uses actual docker inspect bytes, not the panel's displayed MiB.
func CheckMemory(limitMiB, actualBytes int64) error {
	if actualBytes <= 0 || math.Abs(float64(actualBytes-limitMiB*(1<<20))) > 1<<20 {
		return fmt.Errorf("container memory %d differs from budget %d MiB", actualBytes, limitMiB)
	}
	return nil
}

type Decision struct {
	Evaluated   bool    `json:"evaluated"`
	Passed      bool    `json:"passed"`
	Reason      string  `json:"reason"`
	WingsMedian float64 `json:"wings_median_p99_ms"`
	HalvoMedian float64 `json:"halvo_median_p99_ms"`
	Threshold   float64 `json:"threshold_ms"`
}

func Evaluate(runs []Result) Decision {
	byVariant := map[string][]float64{}
	for _, r := range runs {
		if r.Manifest.Profile.Name == "smoke" {
			return Decision{Reason: "smoke is never a gate verdict"}
		}
		if r.Manifest.Profile.Name == "absolute" {
			return Decision{Reason: "absolute smoke has no Wings comparison"}
		}
		if !r.Valid {
			return Decision{Reason: "invalid run (D70)"}
		}
		byVariant[r.Variant] = append(byVariant[r.Variant], r.MSPT.P99)
	}
	for _, v := range Variants {
		if len(byVariant[v]) != 3 {
			return Decision{Reason: "three valid runs per variant required"}
		}
	}
	w, _ := Percentile(byVariant["wings-default"], .5)
	h, _ := Percentile(byVariant["halvod-default"], .5)
	d := Decision{Evaluated: true, Passed: true, WingsMedian: w, HalvoMedian: h, Threshold: max(1.05*w, w+1)}
	if h > d.Threshold {
		d.Passed = false
		d.Reason = "MSPT p99 exceeds D32 tolerance"
	}
	for _, r := range runs {
		if r.Variant == "halvod-default" && (r.Paper.OOMKills > 0 || r.Velocity.OOMKills > 0 || r.DockerOOMKills > 0) {
			d.Passed = false
			d.Reason = "OOM kill in halvod-default"
		}
	}
	return d
}
