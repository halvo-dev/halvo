package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
)

// daemonTimelineScript prints the node's update state and reconnect marker
// (both root-only JSON without secrets: the detail is redacted by the
// daemon) between markers, so the daemon update's phases can be timed
// (TASK-0284).
const daemonTimelineScript = `set -eu
for f in update-state.json update-reconnect.json; do
	echo "=== $f"
	cat "/var/lib/halvod/$f" 2>/dev/null || true
	echo
done
`

// daemonTimeline is the phase timeline of one daemon update run, read from
// update-state.json and update-reconnect.json on the node.
type daemonTimeline struct {
	Phase       string
	Prestaged   bool      // the run installed the pre-staged package (TASK-0291)
	Started     time.Time // the daemon accepted UpdateDaemon
	Fetched     time.Time // the package is in staging (downloaded or pre-staged)
	Installed   time.Time // dpkg -i finished
	Restarted   time.Time // the updater restarted halvod on the new package
	Reconnected time.Time // the new daemon's first authenticated Hello
	Ready       time.Time // reconnected and doctor --quick passed: the watch starts
	Deadline    time.Time // the reconnect deadline (check window)
	Settled     time.Time // the updater wrote the result
}

// parseDaemonTimeline reads the output of daemonTimelineScript. runID
// guards against a marker or state of another run.
func parseDaemonTimeline(out, runID string) (daemonTimeline, error) {
	var tl daemonTimeline
	sections := map[string]string{}
	name := ""
	for line := range strings.SplitSeq(out, "\n") {
		if n, ok := strings.CutPrefix(line, "=== "); ok {
			name = strings.TrimSpace(n)
			continue
		}
		if name != "" {
			sections[name] += line + "\n"
		}
	}
	var st struct {
		RunID         string    `json:"run_id"`
		Phase         string    `json:"phase"`
		Prestaged     bool      `json:"prestaged"`
		StartedAt     time.Time `json:"started_at"`
		UpdatedAt     time.Time `json:"updated_at"`
		FetchedAt     time.Time `json:"fetched_at"`
		InstalledAt   time.Time `json:"installed_at"`
		RestartedAt   time.Time `json:"restarted_at"`
		ReadyAt       time.Time `json:"ready_at"`
		CheckDeadline time.Time `json:"check_deadline"`
	}
	if err := json.Unmarshal([]byte(sections["update-state.json"]), &st); err != nil {
		return tl, fmt.Errorf("update-state.json: %w", err)
	}
	if st.RunID != runID {
		return tl, fmt.Errorf("update-state.json is run %q, want %q", st.RunID, runID)
	}
	tl = daemonTimeline{Phase: st.Phase, Prestaged: st.Prestaged, Started: st.StartedAt, Fetched: st.FetchedAt, Installed: st.InstalledAt,
		Restarted: st.RestartedAt, Ready: st.ReadyAt, Deadline: st.CheckDeadline, Settled: st.UpdatedAt}
	var r struct {
		RunID string    `json:"run_id"`
		At    time.Time `json:"at"`
	}
	// The marker is optional: a daemon that never reconnected wrote none.
	if json.Unmarshal([]byte(sections["update-reconnect.json"]), &r) == nil && r.RunID == runID {
		tl.Reconnected = r.At
	}
	return tl, nil
}

// String is the timeline as offsets from the start, for the report.
func (tl daemonTimeline) String() string {
	at := func(t time.Time) string {
		if t.IsZero() || tl.Started.IsZero() {
			return "-"
		}
		return "+" + t.Sub(tl.Started).Round(time.Second).String()
	}
	src := "downloaded"
	if tl.Prestaged {
		src = "pre-staged"
	}
	apply := "-"
	if !tl.Ready.IsZero() && !tl.Started.IsZero() {
		apply = tl.Ready.Sub(tl.Started).Round(100 * time.Millisecond).String()
	}
	return fmt.Sprintf("daemon timeline (%s package): fetch %s, verify+install %s, restart %s, reconnect %s, ready (doctor) %s, result %s (%s), reconnect deadline %s; apply until ready %s",
		src, at(tl.Fetched), at(tl.Installed), at(tl.Restarted), at(tl.Reconnected), at(tl.Ready), at(tl.Settled), tl.Phase, at(tl.Deadline), apply)
}

// panelTimelineScript prints the root helper's console lines of its last
// runs with precise timestamps (journald); they hold step names, versions
// and run IDs only (the helper redacts everything else).
const panelTimelineScript = `set -eu
journalctl -u halvo-update.service -o short-iso-precise --no-pager --since "-30min" | grep -F 'halvo update: ' || true
`

// panelTimeline is the step timeline of one panel run from the helper's
// journal lines (TASK-0291).
type panelTimeline struct {
	Steps     []panelMark
	Prestaged bool
	Ready     time.Time // health passed, maintenance off: the panel answers
}

type panelMark struct {
	Step string
	At   time.Time
}

// parsePanelTimeline reads the lines of runID from panelTimelineScript.
func parsePanelTimeline(out, runID string) (panelTimeline, error) {
	var tl panelTimeline
	for line := range strings.SplitSeq(out, "\n") {
		ts, rest, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || !strings.Contains(rest, "halvo update: run "+runID+" ") {
			continue
		}
		at, err := time.Parse("2006-01-02T15:04:05.999999-07:00", ts)
		if err != nil {
			if at, err = time.Parse("2006-01-02T15:04:05.999999-0700", ts); err != nil {
				continue
			}
		}
		msg := rest[strings.Index(rest, "halvo update: run "+runID+" ")+len("halvo update: run "+runID+" "):]
		switch {
		case strings.HasPrefix(msg, "step "):
			tl.Steps = append(tl.Steps, panelMark{strings.TrimPrefix(msg, "step "), at})
		case strings.HasPrefix(msg, "joins the pre-stage"):
			tl.Steps = append(tl.Steps, panelMark{"joins the pre-stage", at})
		case strings.HasPrefix(msg, "uses the pre-staged package"):
			tl.Prestaged = true
			tl.Steps = append(tl.Steps, panelMark{"pre-staged package", at})
		case strings.HasPrefix(msg, "downloads "):
			tl.Steps = append(tl.Steps, panelMark{"download", at})
		case strings.HasPrefix(msg, "verified the package"):
			tl.Steps = append(tl.Steps, panelMark{"verified", at})
		case strings.HasPrefix(msg, "ready"):
			tl.Ready = at
			tl.Steps = append(tl.Steps, panelMark{"ready", at})
		}
	}
	if len(tl.Steps) == 0 {
		return tl, fmt.Errorf("no helper lines of run %s", runID)
	}
	return tl, nil
}

// String is the timeline as offsets from the first step; created is the
// run's request time (zero to leave out the apply time).
func (tl panelTimeline) String(created time.Time) string {
	start := tl.Steps[0].At
	parts := make([]string, 0, len(tl.Steps))
	for _, m := range tl.Steps {
		parts = append(parts, fmt.Sprintf("%s +%s", m.Step, m.At.Sub(start).Round(100*time.Millisecond)))
	}
	src := "downloaded"
	if tl.Prestaged {
		src = "pre-staged"
	}
	s := fmt.Sprintf("panel timeline (%s package): %s", src, strings.Join(parts, ", "))
	if !tl.Ready.IsZero() {
		s += fmt.Sprintf("; helper start until the panel answers %s", tl.Ready.Sub(start).Round(100*time.Millisecond))
		if !created.IsZero() {
			// TASK-0301: the gap before the helper's first line is time
			// the request waited (e.g. behind a running pre-stage).
			s += fmt.Sprintf(", request until the helper starts %s, request until the panel answers %s",
				start.Sub(created).Round(100*time.Millisecond), tl.Ready.Sub(created).Round(100*time.Millisecond))
		}
	}
	return s
}

// notePanelTimeline adds the helper's step timeline of run to the report;
// like noteDaemonTimeline it only reports.
func (f *flow) notePanelTimeline(ctx context.Context, run openapi.UpdateRun) {
	out, err := f.vm.must(ctx, "panel update timeline", panelTimelineScript, time.Minute)
	if err == nil {
		var tl panelTimeline
		if tl, err = parsePanelTimeline(out, run.Id); err == nil {
			s := tl.String(run.CreatedAt)
			if fin := run.FinishedAt; fin != nil {
				s += fmt.Sprintf("; panel run %s from request to finish (with the stability watch)", fin.Sub(run.CreatedAt).Round(time.Second))
			}
			f.report.notef("%s", s)
			f.noteDpkg(ctx)
			f.notePanelStop(ctx)
			return
		}
	}
	f.report.notef("panel timeline not read: %v", err)
}

// panelStopScript prints the panel's own lines about its last stops and
// starts (TASK-0301: how long the old process took to stop on the
// helper's restart); they hold durations and counts only.
const panelStopScript = `set -eu
journalctl -u halvo.service -o short-iso-precise --no-pager --since "-30min" | grep -E 'Stopping|Stopped|Started|panel HTTP server stopped|panel jobs stopped|panel listening' | tail -8 || true
`

// notePanelStop adds the panel service's stop and start lines.
func (f *flow) notePanelStop(ctx context.Context) {
	out, err := f.vm.must(ctx, "panel stop timeline", panelStopScript, time.Minute)
	if err != nil {
		f.report.notef("panel stop lines not read: %v", err)
		return
	}
	f.report.notef("panel stop/start: %s", strings.Join(strings.Fields(strings.ReplaceAll(out, "\n", " ; ")), " "))
}

// noteDpkg adds dpkg's own step times of the last package changes (the
// install step of an update is dpkg -i; its log has a line per unpack,
// configure and trigger).
func (f *flow) noteDpkg(ctx context.Context) {
	out, err := f.vm.must(ctx, "dpkg log", "set -eu\ngrep -E ' (startup|unpack|configure|trigproc|status installed) ' /var/log/dpkg.log | grep -E 'halvo|startup archives' | tail -12 || true\n", time.Minute)
	if err != nil {
		f.report.notef("dpkg log not read: %v", err)
		return
	}
	f.report.notef("dpkg.log: %s", strings.Join(strings.Fields(strings.ReplaceAll(out, "\n", " ; ")), " "))
}

// prestageDiagnosis prints what explains a missing pre-stage: the
// daemon's and the helper's log lines about it, the caches and free disk.
const prestageDiagnosis = `set -u
journalctl -u halvod --no-pager -o cat --since "-10min" | grep -iE 'pre-stag|self-update|release' | tail -8 || true
journalctl -u halvo-update.service --no-pager -o cat --since "-10min" | grep -iE 'pre-stag|stage request' | tail -4 || true
systemctl show halvod -p Environment --no-pager || true
ls -la /var/lib/halvod/cache /var/lib/halvo-update/private/cache 2>&1 | tail -12
df -h /var/lib/halvod | tail -1
`

// waitPrestaged waits until the guest holds the pre-staged package of
// version at path (TASK-0291: the panel helper's or the daemon's cache) and
// notes how long that took. required makes a missing package a failure
// (the fresh-VM flow, whose daemons pre-stage every 20 s); otherwise it is
// only noted and the update downloads the package. Without required it
// still waits (up to the same limit) while a pre-stage is in progress (a
// partial download next to path, or unit activating), so the update of an
// existing host measures the apply of a pre-staged package rather than a
// request queued behind the running pre-stage (TASK-0301); with nothing in
// progress it gives up after 5 s.
func (f *flow) waitPrestaged(ctx context.Context, what, path, unit string, required bool) error {
	start := time.Now()
	const limit = 4 * time.Minute
	script := prestageProbe(path, unit)
	var last string
	idleSince, busy := start, false
	err := poll(ctx, limit, func() (bool, error) {
		out, err := f.vm.must(ctx, what+" pre-staged", script, time.Minute)
		if err != nil {
			return retry(&last, err)
		}
		switch strings.TrimSpace(out) {
		case "staged":
			return true, nil
		case "busy":
			busy, idleSince = true, time.Now()
			return false, nil
		}
		if !required && time.Since(idleSince) > 5*time.Second {
			return false, errNotPrestaged
		}
		return false, nil
	})
	if err != nil {
		diag, _ := f.vm.must(ctx, what+" pre-stage diagnosis", prestageDiagnosis, time.Minute)
		f.report.notef("%s pre-stage diagnosis: %s", what, strings.Join(strings.Fields(strings.ReplaceAll(diag, "\n", " ; ")), " "))
		if required {
			return fmt.Errorf("%s was not pre-staged within %s: %w", what, limit, err)
		}
		f.report.notef("%s not pre-staged (a pre-stage was in progress: %v); the update downloads it", what, busy)
		return nil
	}
	f.report.notef("%s pre-staged and verified (waited %s)", what, time.Since(start).Round(time.Second))
	return nil
}

// errNotPrestaged ends an optional wait for a pre-stage that is not in
// progress.
var errNotPrestaged = errors.New("no pre-stage in progress")

// prestageProbe prints staged (path exists), busy (path.part exists or
// unit is activating) or missing.
func prestageProbe(path, unit string) string {
	s := fmt.Sprintf("set -u\nif test -f %s; then echo staged; exit 0; fi\nif test -e %s; then echo busy; exit 0; fi\n", shellQuote(path), shellQuote(path+".part"))
	if unit != "" {
		s += fmt.Sprintf("if test \"$(systemctl show -p ActiveState --value -- %s 2>/dev/null)\" = activating; then echo busy; exit 0; fi\n", shellQuote(unit))
	}
	return s + "echo missing\n"
}

// noteDaemonTimeline adds the node's phase timeline of run to the report.
// It only reports: a missing or unreadable state is noted, never a failure.
func (f *flow) noteDaemonTimeline(ctx context.Context, run openapi.UpdateRun) {
	out, err := f.vm.must(ctx, "daemon update timeline", daemonTimelineScript, time.Minute)
	if err == nil {
		var tl daemonTimeline
		if tl, err = parseDaemonTimeline(out, run.Id); err == nil {
			s := tl.String()
			if fin := run.FinishedAt; fin != nil {
				s += fmt.Sprintf("; panel run %s from request to finish", fin.Sub(run.CreatedAt).Round(time.Second))
			}
			f.report.notef("%s", s)
			return
		}
	}
	f.report.notef("daemon timeline not read: %v", err)
}
