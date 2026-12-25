package infra

import (
	"testing"
	"time"
)

// No node supports DeleteServerFiles until v1.13 is negotiated; then only a
// node whose last Hello spoke it does.
//
// Task: TASK-0622 AC-04
func TestSupportsDeleteFiles(t *testing.T) {
	now := time.Now()
	node := func(version string, seen *time.Time) Node { return Node{ContractVersion: &version, LastSeenAt: seen} }
	versions := []string{"v1.13", "v1.12", "v1.11", "v1.10", "v1.9", "v1.99", ""}
	for _, v := range versions {
		if node(v, &now).SupportsDeleteFiles() {
			t.Errorf("a %q node supports deletions although v1.13 is not negotiated", v)
		}
	}
	previous := SupportedContractVersions
	t.Cleanup(func() { SupportedContractVersions = previous })
	SupportedContractVersions = append([]string{DeleteFilesContractVersion}, previous...)
	for _, v := range versions {
		if got := node(v, &now).SupportsDeleteFiles(); got != (v == "v1.13") {
			t.Errorf("%q: %v", v, got)
		}
	}
	if node("v1.13", nil).SupportsDeleteFiles() || (Node{LastSeenAt: &now}).SupportsDeleteFiles() {
		t.Error("a node without a Hello supports deletions")
	}
	if n := node("v1.13", &now); !n.Current() || !n.SupportsUploadSFTP() {
		t.Error("v1.13 does not include the older minors")
	}
}
