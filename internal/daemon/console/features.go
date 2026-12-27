package console

import (
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/egg"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
)

// featureBudget bounds the bytes matched per second and server (TASK-0122
// review F3): detection runs before the output throttle, so a flood of
// near-miss lines costs at most this much matching. It is far above any
// real crash output; a server above it only hides its own features.
const featureBudget = 16 << 20

// Bounds of a captured sign-in code (SPEC-0013 D35(2)).
const (
	// codeInterval is the least time between two events with a code.
	codeInterval = 30 * time.Second
	// maxCodes bounds the distinct codes of one server start.
	maxCodes = 20
	// codeLifetime is how long after its detection a code is still sent.
	codeLifetime = 15 * time.Minute
)

// features is the egg feature detection of one server start (SPEC-0013 D10,
// D11, D34, P-UI-04): the ids the start enables that have not matched yet
// and the ids it detected, in detection order. A capture feature stays
// pending and has its state in codes. The Pipeline mutex guards it.
type features struct {
	start    string
	pending  []ws.ServerFeatureDetectedFeature
	detected []ws.ServerFeatureDetectedFeature
	budget   Bucket
	codes    codes
}

// codes are the sign-in codes one server start printed (SPEC-0013 D35). A
// code is a secret for its lifetime: it goes to the console clients and
// nowhere else, never into a log, an error or a report (S-13).
type codes struct {
	// sent are the codes of this start that had their event, latest is the
	// newest of them and what a late subscriber gets.
	sent   []string
	latest code
	// held is a newer code that waits for the end of codeInterval.
	held code
	// next is the earliest time of the next event.
	next time.Time
}

type code struct {
	feature ws.ServerFeatureDetectedFeature
	value   string
	at      time.Time // when the line was detected
}

func (c code) alive(now time.Time) bool {
	return c.value != "" && now.Sub(c.at) < codeLifetime
}

func (c code) event() ws.ServerFeatureDetected {
	return ws.ServerFeatureDetected{Feature: c.feature, Params: &ws.ServerFeatureDetectedParams{UserCode: c.value}}
}

// add takes a detected code: a new one replaces the held one. The interval
// only bounds events, so without a client (watched is false, also while the
// history is replayed) it does not hold a code back.
func (c *codes) add(found code, watched bool) {
	if len(c.sent) >= maxCodes || slices.Contains(c.sent, found.value) {
		return
	}
	if c.held.alive(found.at) && c.held.value == found.value {
		return // detected again: its lifetime still counts from the first time
	}
	c.held = found
	if !watched {
		c.next = time.Time{}
	}
}

// due moves the held code to latest once its event may be sent.
func (c *codes) due(now time.Time) (ws.ServerFeatureDetected, bool) {
	if !c.held.alive(now) || now.Before(c.next) {
		return ws.ServerFeatureDetected{}, false
	}
	c.latest, c.held = c.held, code{}
	c.sent = append(c.sent, c.latest.value)
	c.next = now.Add(codeInterval)
	return c.latest.event(), true
}

// publishDueCode sends the held code when its time has come. Every console
// line, stats sample and new subscriber asks, so it needs no timer. Callers
// hold p.mu.
func (p *Pipeline) publishDueCode(now time.Time) {
	if event, ok := p.features.codes.due(now); ok {
		p.publish(event, now)
	}
}

// detectedEvents are the events a new subscriber starts with (D34): every
// detected feature and the latest code while it is alive (D35(2)). Callers
// hold p.mu.
func (p *Pipeline) detectedEvents(now time.Time) []ws.ServerFeatureDetected {
	events := make([]ws.ServerFeatureDetected, 0, len(p.features.detected)+1)
	for _, id := range p.features.detected {
		events = append(events, ws.ServerFeatureDetected{Feature: id})
	}
	if latest := p.features.codes.latest; latest.alive(now) {
		events = append(events, latest.event())
	}
	return events
}

// Features arms the egg feature detection for the server start start (a
// key unique per container start) with the ids its ServerSpec.features
// enables. Unknown or duplicate ids are ignored. Arming the same start again
// keeps what already matched, so a re-attach to the running container (a
// history replay) never emits a feature twice; a new start re-arms every id
// and clears the detected set (D34). An empty start disarms and clears (the
// old container is gone, the next start has not begun). Nil has no
// detection.
func (p *Pipeline) Features(start string, ids []ws.ServerFeatureDetectedFeature) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if start == "" {
		p.features = features{}
		return
	}
	if p.features.start == start {
		return
	}
	pending := make([]ws.ServerFeatureDetectedFeature, 0, len(ids))
	for _, id := range ids {
		if id.Valid() && !slices.Contains(pending, id) {
			pending = append(pending, id)
		}
	}
	p.features = features{start: start, pending: pending, budget: NewBucket(featureBudget, featureBudget, p.now())}
}

// detectFeatures moves the pending ids the raw line (without its line
// terminator) matches to the detected set and returns them. The line is
// normalized once by gen/egg FeatureLine (the contract's 4 KiB bound, last
// carriage-return segment, ANSI CSI dropped) and checked against the fixed,
// case-sensitive patterns of gen/egg (S-12) by the contract's rule: the
// normalized line starts with Prefix and contains Contains. The contract
// vectors pin it to gen/egg MatchFeature (features_test.go). A line beyond
// the byte budget is not matched. A match of a capture pattern is not in the
// result: its code waits in p.features.codes for publishDueCode. Callers hold
// p.mu.
func (p *Pipeline) detectFeatures(line string, now time.Time) []ws.ServerFeatureDetectedFeature {
	if len(p.features.pending) == 0 || !p.features.budget.AllowN(now, float64(min(len(line), egg.FeatureMaxLineBytes))) {
		return nil
	}
	line = egg.FeatureLine(line)
	var matched []ws.ServerFeatureDetectedFeature
	p.features.pending = slices.DeleteFunc(p.features.pending, func(id ws.ServerFeatureDetectedFeature) bool {
		for _, pattern := range featurePatterns[id] {
			if pattern.Capture != "" {
				if value, ok := egg.FeatureCaptureCode(line, pattern.Contains); ok {
					p.features.codes.add(code{feature: id, value: strings.Clone(value), at: now}, len(p.clients) > 0)
					return false
				}
				continue
			}
			if pattern.Matches(line) {
				matched = append(matched, id)
				return true
			}
		}
		return false
	})
	p.features.detected = append(p.features.detected, matched...)
	return matched
}

// featurePatterns indexes gen/egg's patterns by feature id.
var featurePatterns = func() map[ws.ServerFeatureDetectedFeature][]egg.FeaturePattern {
	patterns := map[ws.ServerFeatureDetectedFeature][]egg.FeaturePattern{}
	for _, set := range egg.FeaturePatterns() {
		patterns[ws.ServerFeatureDetectedFeature(set.ID)] = set.Patterns
	}
	return patterns
}()

// FeatureIDs maps ServerSpec.features to the feature_detected ids. A value
// the daemon does not know, and UNSPECIFIED, is ignored (never matched,
// never refused).
func FeatureIDs(values []daemonv1.EggFeature) []ws.ServerFeatureDetectedFeature {
	ids := make([]ws.ServerFeatureDetectedFeature, 0, len(values))
	for _, v := range values {
		if id, ok := featureIDs[v]; ok {
			ids = append(ids, id)
		}
	}
	return ids
}

var featureIDs = map[daemonv1.EggFeature]ws.ServerFeatureDetectedFeature{
	daemonv1.EggFeature_EGG_FEATURE_EULA:             ws.ServerFeatureDetectedFeatureEula,
	daemonv1.EggFeature_EGG_FEATURE_JAVA_VERSION:     ws.ServerFeatureDetectedFeatureJavaVersion,
	daemonv1.EggFeature_EGG_FEATURE_GSL_TOKEN:        ws.ServerFeatureDetectedFeatureGslToken,
	daemonv1.EggFeature_EGG_FEATURE_PID_LIMIT:        ws.ServerFeatureDetectedFeaturePidLimit,
	daemonv1.EggFeature_EGG_FEATURE_STEAM_DISK_SPACE: ws.ServerFeatureDetectedFeatureSteamDiskSpace,
	daemonv1.EggFeature_EGG_FEATURE_HYTALE_OAUTH:     ws.ServerFeatureDetectedFeatureHytaleOauth,
}
