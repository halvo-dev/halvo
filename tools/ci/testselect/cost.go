package main

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// recordedTimes are measured seconds of whole CI jobs and of single Go
// packages. They split the Go shards (TestShardsAreBalanced) and estimate
// what a plan costs. `testselect times` renews the packages from a job log.
type recordedTimes struct {
	Source string `json:"source"`
	// Parallel is the -p of the shards; ShardSetup the seconds of a shard
	// before its first test, with the compiler's share.
	Parallel   int              `json:"parallel"`
	ShardSetup int              `json:"shardSetup"`
	Every      map[string]int   `json:"every"`    // jobs of every pull request
	Jobs       map[string][]int `json:"jobs"`     // planned jobs, one entry per matrix leg
	Packages   map[string]int   `json:"packages"` // directories, race build, uncached
}

//go:embed times.json
var timesFile []byte

func loadTimes() (recordedTimes, error) {
	var t recordedTimes
	d := json.NewDecoder(strings.NewReader(string(timesFile)))
	d.DisallowUnknownFields()
	if err := d.Decode(&t); err != nil {
		return t, fmt.Errorf("times.json: %w", err)
	}
	if t.Parallel < 1 {
		return t, errors.New("times.json: parallel must be at least 1")
	}
	return t, nil
}

// shardPatterns returns the patterns of a job that runs a Go shard.
func shardPatterns(job string) []string {
	if !strings.HasPrefix(job, "go-tests-") {
		return nil
	}
	for _, j := range goJobs {
		if j.Job == job {
			return j.Patterns
		}
	}
	return nil
}

// shardSeconds estimates one shard; a nil selection means every package.
func (t recordedTimes) shardSeconds(patterns []string, selected map[string]string) int {
	sum := 0
	for dir, seconds := range t.Packages {
		if _, ok := selected[dir]; matchPackages(patterns, dir) && (selected == nil || ok) {
			sum += seconds
		}
	}
	return t.ShardSetup + sum/t.Parallel
}

// runnerMinutes estimates a ready pull request with this plan. Every job
// counts whole minutes, as GitHub bills them. A job that runs a part of its
// packages counts in full, except for the three shards.
func (t recordedTimes) runnerMinutes(plan jobPlan) int {
	minutes := 0
	add := func(seconds int) { minutes += int(math.Ceil(float64(seconds) / 60)) }
	for _, seconds := range t.Every {
		add(seconds)
	}
	for job, planned := range plan.Jobs {
		if !planned {
			continue
		}
		if patterns := shardPatterns(job); patterns != nil {
			add(t.shardSeconds(patterns, plan.Tests))
			continue
		}
		for _, seconds := range t.Jobs[job] {
			add(seconds)
		}
	}
	return minutes
}

// shardDrift warns when a full shard no longer takes the recorded time: then
// the split rests on old numbers. It never fails a run.
func shardDrift(job string, took time.Duration, t recordedTimes) string {
	patterns := shardPatterns(job)
	if patterns == nil {
		return ""
	}
	want := t.shardSeconds(patterns, nil)
	if got := took.Seconds() / float64(want); got > 0.6 && got < 1.4 {
		return ""
	}
	return fmt.Sprintf("::warning title=Go shard times::%s took %.0f s, tools/ci/testselect/times.json expects about %d s. Renew the file with `testselect times` and check the split (docs/dev/ci-selection.md).", job, took.Seconds(), want)
}

var packageTime = regexp.MustCompile(`\sok\s+github\.com/halvo/halvo/(\S+)\s+([0-9.]+)s(?:\s|$)`)

// timesCommand prints times.json with the package times of one or more logs
// of full runs (`gh run view <id> --log`), the median per package: one slow
// runner then does not move the split.
func timesCommand(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("times", flag.ContinueOnError)
	source := fs.String("source", "", "where the logs come from: run IDs and date")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 || *source == "" {
		return errors.New("usage: testselect times -source '<run IDs, date>' <log files>")
	}
	t, err := loadTimes()
	if err != nil {
		return err
	}
	measured := map[string][]float64{}
	for _, name := range fs.Args() {
		if err := readPackageTimes(name, measured); err != nil {
			return err
		}
	}
	if len(measured) < 100 {
		return fmt.Errorf("the logs hold only %d package times; a full run has more", len(measured))
	}
	t.Source, t.Packages = *source, map[string]int{}
	for dir, seconds := range measured {
		if s := int(math.Round(median(seconds))); s > 0 {
			t.Packages[dir] = s
		}
	}
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s\n", data)
	return err
}

func median(values []float64) float64 {
	sorted := slices.Sorted(slices.Values(values))
	half := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[half]
	}
	return (sorted[half-1] + sorted[half]) / 2
}

func readPackageTimes(name string, measured map[string][]float64) error {
	f, err := os.Open(name) //nolint:gosec // the caller's log file
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 16<<20)
	for lines.Scan() {
		// Tagged suites run a part of a package's tests.
		if !strings.Contains(lines.Text(), "go tests (") {
			continue
		}
		// tools/release is a module of its own, in the job go-release.
		if m := packageTime.FindStringSubmatch(lines.Text()); m != nil && m[1] != "tools/release" && !strings.HasPrefix(m[1], "tools/release/") {
			seconds, err := strconv.ParseFloat(m[2], 64)
			if err != nil {
				return err
			}
			measured[m[1]] = append(measured[m[1]], seconds)
		}
	}
	return lines.Err()
}

// shardLoads returns the package seconds of each shard, in job order.
func (t recordedTimes) shardLoads() (names []string, seconds []int) {
	loads := map[string]int{}
	for _, job := range goJobs {
		if patterns := shardPatterns(job.Job); patterns != nil {
			loads[job.Job] = (t.shardSeconds(patterns, nil) - t.ShardSetup) * t.Parallel
		}
	}
	names = slices.Sorted(maps.Keys(loads))
	for _, name := range names {
		seconds = append(seconds, loads[name])
	}
	return names, seconds
}
