package activity

import (
	"slices"
	"strconv"
	"testing"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
)

// SPEC-0012 D54: node:runtime_vulnerable is a node-scope event with the
// matched advisory IDs (at most 20 listed) and their count; an empty set
// (fixed) is a valid event too.
func TestRuntimeVulnerableEvent(t *testing.T) {
	many := make([]string, 25)
	for i := range many {
		many[i] = "CVE-2025-" + strconv.Itoa(31100+i)
	}
	for _, ids := range [][]string{{"CVE-2025-31133", "CVE-2025-52565", "CVE-2025-52881"}, {}, many} {
		ev, err := RuntimeVulnerable(time.Now(), ids)
		if err != nil {
			t.Fatalf("%d IDs: %v", len(ids), err)
		}
		if ev.GetEvent() != string(gen.NodeRuntimeVulnerable) || !NodeEvent(gen.NodeRuntimeVulnerable) || ev.GetServerId() != "" || ev.GetUserId() != "" {
			t.Fatalf("event = %v", ev)
		}
		values, err := Values(ev)
		if err != nil {
			t.Fatal(err)
		}
		listed, _ := values["advisories"].([]string)
		if values["advisory_count"] != int64(len(ids)) || !slices.Equal(listed, ids[:min(len(ids), 20)]) {
			t.Fatalf("values = %v", values)
		}
		if err := Check(ev); err != nil {
			t.Fatalf("Check: %v", err)
		}
	}
}
