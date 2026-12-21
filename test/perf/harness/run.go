package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type RunConfig struct {
	Version      int    `json:"version"`
	MemoryMiB    int64  `json:"memory_mib"`
	CPUPercent   int    `json:"cpu_percent"`
	DiskMiB      int    `json:"disk_mib"`
	HalvoBinary  string `json:"halvo_binary"`
	HalvodBinary string `json:"halvod_binary"`
	PaperEgg     string `json:"paper_egg"`
	VelocityEgg  string `json:"velocity_egg"`
}

type RawMeasurement struct {
	BotStartNS      int64         `json:"bot_start_ns"`
	BotEndNS        int64         `json:"bot_end_ns"`
	Manifest        Manifest      `json:"manifest"`
	PaperBefore     Counters      `json:"paper_before"`
	PaperAfter      Counters      `json:"paper_after"`
	VelocityBefore  Counters      `json:"velocity_before"`
	VelocityAfter   Counters      `json:"velocity_after"`
	DockerOOMKills  uint64        `json:"docker_oom_kills"`
	PregenSeconds   float64       `json:"pregen_seconds"`
	GeneratedChunks int           `json:"generated_chunks"`
	GCStartSeconds  float64       `json:"gc_start_seconds"`
	GCEndSeconds    float64       `json:"gc_end_seconds"`
	MemoryLimits    *MemoryLimits `json:"memory_limits,omitempty"`
}

type botRecord struct {
	MonotonicNS string  `json:"monotonic_ns"`
	Version     int     `json:"version"`
	Kind        string  `json:"kind"`
	ElapsedMS   int64   `json:"elapsed_ms"`
	MS          float64 `json:"ms"`
	Bot         string  `json:"bot"`
}

// Collect recomputes a result exclusively from retained raw measurements.
func Collect(dir string) (Result, error) {
	var raw RawMeasurement
	f, err := os.Open(filepath.Clean(filepath.Join(dir, "measurement.json")))
	if err != nil {
		return Result{}, err
	}
	err = Decode(f, &raw)
	_ = f.Close()
	if err != nil {
		return Result{}, err
	}
	if raw.BotStartNS <= 0 || raw.BotEndNS <= raw.BotStartNS {
		return Result{}, errors.New("missing bot measurement clock bounds")
	}
	r := Result{Version: SchemaVersion, Manifest: raw.Manifest, Variant: raw.Manifest.Variant, DockerOOMKills: raw.DockerOOMKills, PregenSeconds: raw.PregenSeconds, GeneratedChunks: raw.GeneratedChunks, DisconnectedBots: []string{}}
	r.MemoryLimits = raw.MemoryLimits
	r.Paper, err = CounterDelta(raw.PaperBefore, raw.PaperAfter)
	if err != nil {
		return r, err
	}
	r.Velocity, err = CounterDelta(raw.VelocityBefore, raw.VelocityAfter)
	if err != nil {
		return r, err
	}
	f, err = os.Open(filepath.Clean(filepath.Join(dir, "probe.jsonl")))
	if err != nil {
		return r, err
	}
	probe, err := ParseProbe(f)
	_ = f.Close()
	if err != nil {
		return r, err
	}
	if err = CheckBotPhase(probe, r.Manifest.Profile, raw.BotStartNS, raw.BotEndNS); err != nil {
		return r, err
	}
	r.MeasuredTicks = len(probe.Ticks)
	r.Spark = probe.Spark
	var mspt []float64
	for _, tick := range probe.Ticks {
		mspt = append(mspt, tick.MS)
		if int64(tick.Connected)*100 >= int64(r.Manifest.Profile.Bots)*95 {
			r.HealthyTicks++
		}
	}
	r.Valid = Valid(probe.Ticks, r.Manifest.Profile.Bots)
	if !r.Valid {
		r.InvalidReason = "fewer than 95% of planned bots connected for 95% of measured ticks (D70)"
	}
	if len(mspt) > 0 {
		r.MSPT, err = Summarize(mspt)
		if err != nil {
			return r, err
		}
	}
	r.PregenMSPT, err = Summarize(probe.Pregen)
	if err != nil {
		return r, err
	}
	f, err = os.Open(filepath.Clean(filepath.Join(dir, "gc.log")))
	if err != nil {
		return r, err
	}
	r.GC, err = ParseGC(f, raw.GCStartSeconds, raw.GCEndSeconds)
	_ = f.Close()
	if err != nil {
		return r, err
	}
	f, err = os.Open(filepath.Clean(filepath.Join(dir, "bots.jsonl")))
	if err != nil {
		return r, err
	}
	var rtt []float64
	s := bufio.NewScanner(f)
	for s.Scan() {
		var b botRecord
		if err = json.Unmarshal(s.Bytes(), &b); err != nil {
			break
		}
		if b.Version != SchemaVersion {
			err = errors.New("unsupported bot record version")
			break
		}
		if b.Kind == "disconnected" {
			r.DisconnectedBots = append(r.DisconnectedBots, b.Bot)
		}
		if b.Kind == "keepalive" {
			at, parseErr := strconv.ParseInt(b.MonotonicNS, 10, 64)
			if parseErr != nil {
				err = errors.New("invalid bot monotonic clock")
				break
			}
			if at >= raw.BotStartNS && at <= raw.BotEndNS {
				rtt = append(rtt, b.MS)
			}
		}
	}
	scanErr := s.Err()
	_ = f.Close()
	if err != nil {
		return r, err
	}
	if scanErr != nil {
		return r, scanErr
	}
	slices.Sort(r.DisconnectedBots)
	r.DisconnectedBots = slices.Compact(r.DisconnectedBots)
	if len(rtt) > 0 {
		r.KeepAliveRTT, err = Summarize(rtt)
		if err != nil {
			return r, err
		}
	}
	var pings []float64
	f, err = os.Open(filepath.Clean(filepath.Join(dir, "status-ping.jsonl")))
	if err != nil {
		return r, err
	}
	s = bufio.NewScanner(f)
	for s.Scan() {
		var record struct {
			MS float64 `json:"ms"`
		}
		if err = Decode(strings.NewReader(s.Text()), &record); err != nil {
			break
		}
		pings = append(pings, record.MS)
	}
	scanErr = s.Err()
	_ = f.Close()
	if err != nil {
		return r, err
	}
	if scanErr != nil {
		return r, scanErr
	}
	if len(pings) > 0 {
		r.StatusPing, err = Summarize(pings)
		if err != nil {
			return r, err
		}
	}
	if r.PregenSeconds > 0 {
		r.ChunksPerSecond = float64(r.GeneratedChunks) / r.PregenSeconds
	}
	if err = r.Validate(); err != nil {
		return r, err
	}
	return r, nil
}

func Run(ctx context.Context, root, configPath, variant string, p Profile, executor Executor) error {
	canonical, err := GetProfile(p.Name)
	if err != nil || canonical != p {
		return errors.New("invalid profile")
	}
	if p.halvoOnly() && variant != "halvod-default" {
		return fmt.Errorf("%s requires the single halvod-default variant", p.Name)
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return errors.New("run requires native Linux amd64")
	}
	if variant != "all" && !slices.Contains(Variants, variant) {
		return errors.New("unknown variant")
	}
	var config RunConfig
	f, err := os.Open(filepath.Clean(configPath))
	if err != nil {
		return err
	}
	err = Decode(f, &config)
	_ = f.Close()
	if err != nil {
		return err
	}
	if config.Version != SchemaVersion || config.MemoryMiB < 2048 || config.CPUPercent < 100 || config.CPUPercent%100 != 0 || config.CPUPercent > 6400 || config.DiskMiB < 4096 {
		return errors.New("invalid run configuration")
	}
	lock, err := LoadLock(filepath.Join(root, "artifacts.lock"))
	if err != nil {
		return err
	}
	lock.Artifacts = ProfileArtifacts(lock.Artifacts, p)
	for _, a := range lock.Artifacts {
		if a.Image == "" {
			if err = VerifyFile(filepath.Join(root, "downloads", a.ID), a.SHA256); err != nil {
				return err
			}
		}
	}
	if _, err = os.Stat(filepath.Join(root, "plugin", "build", "HalvoBenchProbe.jar")); err != nil {
		return errors.New("prepare must compile the probe first")
	}
	workParent := filepath.Join(root, "work")
	if err = os.MkdirAll(workParent, 0700); err != nil {
		return err
	}
	results := filepath.Join(root, "results")
	if err = os.MkdirAll(results, 0700); err != nil {
		return err
	}
	configAbs, err := filepath.Abs(configPath)
	if err != nil {
		return err
	}
	var wingsPaper, wingsVelocity int64
	if !p.halvoOnly() {
		wingsPaper, err = WingsMemory(config.MemoryMiB)
		if err != nil {
			return err
		}
		wingsVelocity, err = WingsMemory(1024)
		if err != nil {
			return err
		}
	}
	// The fixture owns host setup and raw collection. It receives only local CLI values,
	// never values returned by a server/egg/panel. All subprocess calls use argv lists.
	now := time.Now().UTC()
	batch := fmt.Sprintf("bench-%s-%09d", now.Format("20060102t150405"), now.Nanosecond())
	results, err = NewWorkspace(results, batch)
	if err != nil {
		return err
	}
	fmt.Printf("Raw benchmark batch: %s\n", results)
	for rep := 1; rep <= p.Repetitions; rep++ {
		for _, v := range Variants {
			if variant != "all" && variant != v {
				continue
			}
			id := fmt.Sprintf("%s-%s-%d", batch, v, rep)
			work, err := NewWorkspace(workParent, id)
			if err != nil {
				return err
			}
			dir, err := NewWorkspace(results, id)
			if err != nil {
				return err
			}
			_, err = executor.Output(ctx, "python3", filepath.Join(root, "fixture.py"), "--i-own-this-host", "--root", root, "--work", work, "--output", dir, "--config", configAbs, "--variant", v, "--profile", p.Name, "--repetition", fmt.Sprint(rep), "--id", id, "--batch", batch, "--sequence", fmt.Sprint((rep-1)*3+slices.Index(Variants, v)+1), "--wings-paper-memory", fmt.Sprint(wingsPaper), "--wings-velocity-memory", fmt.Sprint(wingsVelocity))
			if err != nil {
				return fmt.Errorf("%s failed; retained raw evidence in %s: %w", id, dir, err)
			}
			r, err := Collect(dir)
			if err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
			data, err := Encode(r)
			if err != nil {
				return err
			}
			if err = os.WriteFile(filepath.Join(dir, "result.json"), append(data, '\n'), 0600); err != nil {
				return err
			}
			if !r.Valid {
				return fmt.Errorf("%s aborted: %s", id, r.InvalidReason)
			}
			if err = RemoveWorkspace(workParent, id); err != nil {
				return err
			}
		}
	}
	return nil
}
