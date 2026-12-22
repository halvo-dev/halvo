package console

import (
	"slices"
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

// features is the egg feature detection of one server start (SPEC-0013 D10,
// D11, D34, P-UI-04): the ids the start enables that have not matched yet
// and the ids it detected, in detection order. The Pipeline mutex guards it.
type features struct {
	start    string
	pending  []ws.ServerFeatureDetectedFeature
	detected []ws.ServerFeatureDetectedFeature
	budget   Bucket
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
// the byte budget is not matched. Callers hold p.mu.
func (p *Pipeline) detectFeatures(line string, now time.Time) []ws.ServerFeatureDetectedFeature {
	if len(p.features.pending) == 0 || !p.features.budget.AllowN(now, float64(min(len(line), egg.FeatureMaxLineBytes))) {
		return nil
	}
	line = egg.FeatureLine(line)
	var matched []ws.ServerFeatureDetectedFeature
	p.features.pending = slices.DeleteFunc(p.features.pending, func(id ws.ServerFeatureDetectedFeature) bool {
		for _, pattern := range featurePatterns[id] {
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
