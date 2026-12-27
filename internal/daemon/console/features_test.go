package console

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/halvo/halvo/gen/egg"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
)

var allFeatures = []ws.ServerFeatureDetectedFeature{
	ws.ServerFeatureDetectedFeatureEula,
	ws.ServerFeatureDetectedFeatureJavaVersion,
	ws.ServerFeatureDetectedFeatureGslToken,
	ws.ServerFeatureDetectedFeaturePidLimit,
	ws.ServerFeatureDetectedFeatureSteamDiskSpace,
	ws.ServerFeatureDetectedFeatureHytaleOauth,
}

type featureVector struct {
	Line     string   `yaml:"line"`
	Wrap     string   `yaml:"wrap"`
	Progress string   `yaml:"progress"`
	PadBytes int      `yaml:"pad_bytes"`
	Matches  []string `yaml:"matches"`
	Params   struct {
		UserCode string `yaml:"user_code"`
	} `yaml:"params"`
}

// raw builds the console line of a vector as the contract describes it.
func (v featureVector) raw(t *testing.T) string {
	line := v.Line
	switch v.Wrap {
	case "":
	case "sgr":
		line = "\x1b[33;1m" + line + "\x1b[0m"
	default:
		t.Fatalf("unknown wrap %q", v.Wrap)
	}
	if v.Progress != "" {
		line = v.Progress + "\r" + line
	}
	return strings.Repeat("x", v.PadBytes) + line
}

func loadFeatureVectors(t *testing.T) []featureVector {
	t.Helper()
	b, err := os.ReadFile("../../../contracts/egg/features.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		MaxLineBytes int             `yaml:"max_line_bytes"`
		Vectors      []featureVector `yaml:"vectors"`
	}
	if err = yaml.Unmarshal(b, &contract); err != nil {
		t.Fatal(err)
	}
	if contract.MaxLineBytes != egg.FeatureMaxLineBytes || len(contract.Vectors) == 0 {
		t.Fatal("contract and gen/egg disagree", contract.MaxLineBytes, len(contract.Vectors))
	}
	return contract.Vectors
}

// detected drains queue and returns the feature_detected ids in order; it
// fails on any message other than output and feature_detected.
func detected(t *testing.T, queue <-chan ws.ServerMessage) []ws.ServerFeatureDetectedFeature {
	t.Helper()
	var got []ws.ServerFeatureDetectedFeature
	for len(queue) > 0 {
		switch m := (<-queue).(type) {
		case ws.ServerFeatureDetected:
			if err := m.Validate(); err != nil {
				t.Fatal(err)
			}
			if (m.Params != nil) != (m.Feature == ws.ServerFeatureDetectedFeatureHytaleOauth) {
				t.Fatalf("params of %s: %v", m.Feature, m.Params)
			}
			got = append(got, m.Feature)
		case ws.ServerOutput:
		default:
			t.Fatalf("unexpected message %#v", m)
		}
	}
	return got
}

func sorted(ids []ws.ServerFeatureDetectedFeature) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string(id)
	}
	slices.Sort(out)
	return out
}

// AC-03: every contract vector through the pipeline (line bound,
// normalization, case-sensitive fixed patterns, the SteamCMD anchor), with
// all five ids enabled, through Scan as the console reads output.
// AC: SPEC-0013 AC-03
func TestFeatureVectorsThroughPipeline(t *testing.T) {
	for i, v := range loadFeatureVectors(t) {
		p := NewPipeline(nil)
		_, _, queue, release := p.Subscribe()
		p.Features("start", allFeatures)
		if err := p.Scan(strings.NewReader(v.raw(t)+"\n"), nil, nil); err != nil {
			t.Fatal(err)
		}
		want := slices.Clone(v.Matches)
		slices.Sort(want)
		if got := sorted(detected(t, queue)); !slices.Equal(got, want) {
			t.Errorf("vector %d %q: detected %v, want %v", i, v.Line, got, want)
		}
		release()
	}
}

// The pipeline's single normalization pass decides exactly as gen/egg
// MatchFeature for every id, on the vectors and on escape-heavy lines.
func TestFeatureMatchEqualsGenEgg(t *testing.T) {
	lines := []string{
		"\x1b\x1b[0m[0mYou need to agree to the EULA in order to run the server",
		"Error! App '\x1b[0m740' state is 0x202",
		"\x1b[31mError! App '740' Not enough disk space\x1b",
		"x\rError! App '740' state is 0x202\r",
		"Unsupported\x1b[ClassVersionError",
		"pthread_create\x1b[1;2 mfailed",
		strings.Repeat("\x1b[0m", 900) + "No server login token",
	}
	for _, v := range loadFeatureVectors(t) {
		lines = append(lines, v.raw(t))
	}
	if len(featurePatterns) != len(allFeatures) {
		t.Fatal("pattern index", len(featurePatterns))
	}
	for _, line := range lines {
		for _, id := range allFeatures {
			p := NewPipeline(nil)
			p.Features("start", []ws.ServerFeatureDetectedFeature{id})
			now := time.Now()
			got := len(p.detectFeatures(line, now, now)) == 1
			if _, _, captures := egg.FeatureCapture(string(id), line); captures {
				_, got = p.features.codes.due(now)
			}
			if want := egg.MatchFeature(string(id), line); got != want {
				t.Errorf("%s on %q: pipeline %v, gen/egg %v", id, line, got, want)
			}
		}
	}
}

// AC-03: only the ids the start enables are matched; an unknown or
// unspecified ServerSpec.features value is ignored, never refused.
// AC: SPEC-0013 AC-03
func TestFeatureOnlyEnabledIDs(t *testing.T) {
	ids := FeatureIDs([]daemonv1.EggFeature{daemonv1.EggFeature_EGG_FEATURE_UNSPECIFIED, daemonv1.EggFeature(99), daemonv1.EggFeature_EGG_FEATURE_EULA, daemonv1.EggFeature_EGG_FEATURE_EULA})
	if !slices.Equal(ids, []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureEula, ws.ServerFeatureDetectedFeatureEula}) {
		t.Fatal("unknown values not ignored", ids)
	}
	if got := FeatureIDs(nil); len(got) != 0 {
		t.Fatal(got)
	}
	for v, id := range featureIDs {
		if !id.Valid() || !slices.Contains(allFeatures, id) || v == daemonv1.EggFeature_EGG_FEATURE_UNSPECIFIED {
			t.Fatal("bad mapping", v, id)
		}
	}
	if len(featureIDs) != len(allFeatures) || len(egg.FeaturePatterns()) != len(allFeatures) {
		t.Fatal("a feature id is not mapped")
	}
	p := NewPipeline(nil)
	_, _, queue, release := p.Subscribe()
	defer release()
	p.Features("start", append(ids, "fly", ""))
	p.Line("java.lang.UnsupportedClassVersionError: Main")
	p.Line("pthread_create failed")
	if got := detected(t, queue); len(got) != 0 {
		t.Fatal("matched an id the server does not enable", got)
	}
	p.Line("You need to agree to the EULA in order to run the server")
	if got := detected(t, queue); !slices.Equal(got, []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureEula}) {
		t.Fatal("duplicate id emitted twice or not at all", got)
	}
	// Without Features (no egg feature enabled) nothing is ever matched.
	none := NewPipeline(nil)
	_, _, quiet, closeQuiet := none.Subscribe()
	defer closeQuiet()
	none.Line("You need to agree to the EULA in order to run the server")
	if got := detected(t, quiet); len(got) != 0 {
		t.Fatal(got)
	}
	var nilPipeline *Pipeline
	nilPipeline.Features("start", allFeatures)
}

// AC-03: one event per feature per start, to every console client; arming
// the same start again (a re-attach replaying history) keeps what matched, a
// new start re-arms.
// AC: SPEC-0013 AC-03
func TestFeatureOncePerStart(t *testing.T) {
	p := NewPipeline(nil)
	_, _, a, releaseA := p.Subscribe()
	defer releaseA()
	_, _, b, releaseB := p.Subscribe()
	defer releaseB()
	const eula = "[12:00:01] [main/WARN]: You need to agree to the EULA in order to run the server."
	p.Features("c1@t1", allFeatures)
	for range 3 {
		p.Line(eula)
	}
	want := []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureEula}
	if got := detected(t, a); !slices.Equal(got, want) {
		t.Fatal("client a", got)
	}
	if got := detected(t, b); !slices.Equal(got, want) {
		t.Fatal("client b", got)
	}
	p.Features("c1@t1", allFeatures)
	p.Line(eula)
	if got := detected(t, a); len(got) != 0 {
		t.Fatal("re-attach to the same start emitted again", got)
	}
	p.Features("c1@t2", allFeatures)
	p.Line(eula)
	p.Line(eula)
	if got := detected(t, a); !slices.Equal(got, want) {
		t.Fatal("a new start did not re-arm", got)
	}
	// A new start that no longer enables the id never matches it.
	p.Features("c1@t3", nil)
	p.Line(eula)
	if got := detected(t, a); len(got) != 0 {
		t.Fatal(got)
	}
}

// SPEC-0013 D34: a client that subscribes later in the same start, or
// reconnects, gets one feature_detected per detected feature at the head of
// its live queue (sent right after the backlog), then only live events; the
// next start clears the set.
func TestFeatureLateSubscriberAndReconnect(t *testing.T) {
	p := NewPipeline(nil)
	p.Features("c1@t1", allFeatures)
	const eula = "You need to agree to the EULA in order to run the server"
	p.Line(eula)
	p.Line("pthread_create failed")
	p.Line(eula)
	want := []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureEula, ws.ServerFeatureDetectedFeaturePidLimit}
	for i := range 2 { // a late subscriber, then a reconnect
		_, backlog, queue, release := p.Subscribe()
		if len(backlog) != []int{3, 5}[i] {
			t.Fatal("backlog", backlog)
		}
		if len(queue) != len(want) {
			t.Fatal("queue does not start with the detected set only", len(queue))
		}
		if got := detected(t, queue); !slices.Equal(got, want) {
			t.Fatal("late subscriber", i, got)
		}
		p.Line(eula) // already detected: never again
		if i == 0 {
			p.Line("No server login token specified")
			if got := detected(t, queue); !slices.Equal(got, []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureGslToken}) {
				t.Fatal("live event", got)
			}
			want = append(want, ws.ServerFeatureDetectedFeatureGslToken)
		} else if got := detected(t, queue); len(got) != 0 {
			t.Fatal(got)
		}
		release()
		if i == 0 {
			p.Features("c1@t1", allFeatures) // a re-attach keeps the set
		}
	}
	// The same pipeline's next start, and a disarm, clear the set.
	for _, start := range []string{"c1@t2", ""} {
		p.Features(start, allFeatures)
		_, _, queue, release := p.Subscribe()
		if got := detected(t, queue); len(got) != 0 {
			t.Fatal("the next start kept the old set", start, got)
		}
		release()
	}
	p.Line(eula)
	_, _, queue, release := p.Subscribe()
	defer release()
	if got := detected(t, queue); len(got) != 0 {
		t.Fatal("a disarmed pipeline matched", got)
	}
}

// SPEC-0013 D34 (review F4): an event dropped by a full subscriber queue is
// not resent on that queue, but the client gets it when it reconnects.
func TestFeatureFullQueueThenReconnect(t *testing.T) {
	now := time.Now()
	p := NewPipeline(func() time.Time { return now })
	p.Features("start", allFeatures)
	_, _, slow, closeSlow := p.Subscribe()
	for i := 0; i < cap(slow); i++ {
		p.Line("fill")
	}
	p.Line("Invalid server login token")
	if got := detected(t, slow); len(got) != 0 {
		t.Fatal("a full queue took the event", got)
	}
	closeSlow()
	_, _, queue, release := p.Subscribe()
	defer release()
	if got := detected(t, queue); !slices.Equal(got, []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureGslToken}) {
		t.Fatal("reconnect did not deliver the dropped event", got)
	}
}

// Review F3: matching is bounded per server by a byte budget; a line beyond
// it is not matched, and the budget refills.
func TestFeatureByteBudget(t *testing.T) {
	now := time.Now()
	p := NewPipeline(func() time.Time { return now })
	p.Features("start", allFeatures)
	line := strings.Repeat("a", 2*egg.FeatureMaxLineBytes) // charged 4 KiB
	for i := 0; i < featureBudget/egg.FeatureMaxLineBytes; i++ {
		p.Line(line)
	}
	_, _, queue, release := p.Subscribe()
	defer release()
	p.Line("pthread_create failed")
	if got := detected(t, queue); len(got) != 0 {
		t.Fatal("matched beyond the budget", got)
	}
	now = now.Add(time.Second)
	p.Line("pthread_create failed")
	if got := detected(t, queue); !slices.Equal(got, []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeaturePidLimit}) {
		t.Fatal("budget did not refill", got)
	}
}

// The event follows its line, carries only the id and is emitted even when
// the throttle drops the line (detection before the throttle, like
// readiness). The pipeline only emits; it has no action to take (T-E01).
func TestFeatureOrderAndThrottle(t *testing.T) {
	now := time.Now()
	p := NewPipeline(func() time.Time { return now })
	_, _, queue, release := p.Subscribe()
	defer release()
	p.Features("start", allFeatures)
	p.Line("pthread_create failed (EAGAIN)")
	if out, ok := (<-queue).(ws.ServerOutput); !ok || out.Lines[0] != "pthread_create failed (EAGAIN)" {
		t.Fatal("line not first", out)
	}
	if ev, ok := (<-queue).(ws.ServerFeatureDetected); !ok || ev.Feature != ws.ServerFeatureDetectedFeaturePidLimit {
		t.Fatal("event not after the line", ev)
	}
	b, err := ws.EncodeServerMessage(ws.ServerFeatureDetected{Feature: ws.ServerFeatureDetectedFeaturePidLimit})
	if err != nil || string(b) != `{"type":"feature_detected","feature":"pid_limit"}` {
		t.Fatal(string(b), err)
	}
	release()
	for i := 0; i < 5000; i++ {
		p.Line("fill")
	}
	_, _, queue, release = p.Subscribe()
	defer release()
	p.Line("No server login token specified")
	got := []ws.ServerMessage{}
	for len(queue) > 0 {
		got = append(got, <-queue)
	}
	// The new subscriber first gets the already detected pid_limit (D34).
	if len(got) != 2 || got[0] != (ws.ServerFeatureDetected{Feature: ws.ServerFeatureDetectedFeaturePidLimit}) || got[1] != (ws.ServerFeatureDetected{Feature: ws.ServerFeatureDetectedFeatureGslToken}) {
		t.Fatalf("throttled line hid the feature: %#v", got)
	}
}

// AC-03: the line bound holds for overlong console lines read by Scan (the
// 64 KiB read buffer drains the rest, which is never matched as a new line).
// AC: SPEC-0013 AC-03
func TestFeatureLineBoundThroughScan(t *testing.T) {
	p := NewPipeline(nil)
	_, _, queue, release := p.Subscribe()
	defer release()
	p.Features("start", allFeatures)
	input := strings.Repeat("x", 4069) + "UnsupportedClassVersionError" + strings.Repeat("y", 70000) + "You need to agree to the EULA in order to run the server\n" +
		strings.Repeat("x", 4068) + "UnsupportedClassVersionError\n"
	if err := p.Scan(strings.NewReader(input), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := detected(t, queue); !slices.Equal(got, []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureJavaVersion}) {
		t.Fatal("line bound", got)
	}
}

// BenchmarkFeatureMatch measures console line throughput without features
// (the baseline: no egg enables one) and with every id armed and no match
// (every line is checked against all patterns). "admitted" advances the
// clock 1 ms per line (below the throttle and the byte budget); "flood"
// keeps it still, so after warm-up the throttle drops every line and the
// byte budget skips matching (the cost of a flooding server). "nearmiss" is
// a 4 KiB line of pattern prefixes, the most expensive line to match. It
// records numbers only; there is no timing assertion (AGENTS.md §8).
func BenchmarkFeatureMatch(b *testing.B) {
	nearmiss := ""
	for len(nearmiss) < egg.FeatureMaxLineBytes {
		nearmiss += "Error! App 'You need to agree Unsupported has been compiled Invalid server No server unable to create pthread_create "
	}
	lines := map[string]string{
		"short":    "[12:00:01] [Server thread/INFO]: Player123 joined the game",
		"sgr":      "\x1b[33;1m[12:00:01] [Server thread/WARN]: Can't keep up! Is the server overloaded? Running 2034ms or 40 ticks behind\x1b[0m",
		"4KiB":     strings.Repeat("a", 4096),
		"nearmiss": nearmiss[:egg.FeatureMaxLineBytes],
		"64KiB":    strings.Repeat("a", 65536),
	}
	for _, clock := range []string{"admitted", "flood"} {
		for _, name := range []string{"short", "sgr", "4KiB", "nearmiss", "64KiB"} {
			line := lines[name]
			for _, mode := range []string{"off", "all"} {
				b.Run(clock+"/"+name+"/"+mode, func(b *testing.B) {
					tick := time.Unix(0, 0)
					step := time.Millisecond
					if clock == "flood" {
						step = 0
					}
					p := NewPipeline(func() time.Time { tick = tick.Add(step); return tick })
					_, _, queue, release := p.Subscribe()
					defer release()
					if mode == "all" {
						p.Features("start", allFeatures)
					}
					if clock == "flood" {
						for i := 0; i < 4000+featureBudget/egg.FeatureMaxLineBytes; i++ {
							p.Line(lines["4KiB"])
						}
					}
					b.SetBytes(int64(len(line)))
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						p.Line(line)
						select {
						case <-queue:
						default:
						}
					}
				})
			}
		}
	}
}
