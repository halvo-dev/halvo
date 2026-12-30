package infra

import (
	"testing"
	"time"
)

// Only a node whose last Hello spoke v1.13 supports DeleteServerFiles.
//
// Task: TASK-0622 AC-04
func TestSupportsDeleteFiles(t *testing.T) {
	now := time.Now()
	node := func(version string, seen *time.Time) Node { return Node{ContractVersion: &version, LastSeenAt: seen} }
	for _, v := range []string{"v1.13", "v1.12", "v1.11", "v1.10", "v1.9", "v1.99", ""} {
		if got := node(v, &now).SupportsDeleteFiles(); got != (v == "v1.13") {
			t.Errorf("%q: %v", v, got)
		}
	}
	if node("v1.13", nil).SupportsDeleteFiles() || (Node{LastSeenAt: &now}).SupportsDeleteFiles() {
		t.Error("a node without a Hello supports deletions")
	}
	if n := node("v1.13", &now); !n.KnowsContainerSettings() || !n.SupportsUploadSFTP() {
		t.Error("v1.13 does not include the older minors")
	}
}
