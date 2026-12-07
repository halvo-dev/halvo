package backups

import (
	"math"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
)

// Task: TASK-0452 AC-02
// Task: TASK-0452 AC-04
func TestComparisonVersionFloorAndBounds(t *testing.T) {
	for _, tc := range []struct {
		version   string
		supported bool
	}{
		{"0.91.99", false}, {"v0.92.0", true}, {"0.92.0-rc.1", false}, {"1.0.0", true}, {"dev", true}, {"unknown", true},
	} {
		if supportsComparison(tc.version) != tc.supported {
			t.Errorf("%s support", tc.version)
		}
	}
	base := &daemonv1.CompareBackupOutcome{Complete: true, OnlyInBackup: 1, Changed: 1, TypeChanged: 1, BackupBytes: 3, TopLevel: []*daemonv1.CompareTopLevel{{Name: "plugins", Directory: true, OnlyInBackup: 1, Changed: 1, TypeChanged: 1, BackupBytes: 3}}, JarsChanged: []string{"example.jar"}}
	if _, err := comparisonResult(base); err != nil {
		t.Fatal(err)
	}
	// Identical basenames may occur once under plugins/ and once under mods/.
	duplicates := proto.Clone(base).(*daemonv1.CompareBackupOutcome)
	duplicates.Changed = 2
	duplicates.JarsChanged = []string{"example.jar", "example.jar"}
	if _, err := comparisonResult(duplicates); err != nil {
		t.Fatal("sorted duplicate basenames are allowed by the contract", err)
	}
	for _, mutate := range []func(*daemonv1.CompareBackupOutcome){
		func(o *daemonv1.CompareBackupOutcome) { o.TopLevel[0].Name = "../escape" },
		func(o *daemonv1.CompareBackupOutcome) { o.TopLevel[0].Name = "\x1bhostile" },
		func(o *daemonv1.CompareBackupOutcome) { o.TopLevel[0].Name = strings.Repeat("a", 256) },
		func(o *daemonv1.CompareBackupOutcome) { o.TopLevel = append(o.TopLevel, o.TopLevel[0]) },
		func(o *daemonv1.CompareBackupOutcome) { o.TopLevel = make([]*daemonv1.CompareTopLevel, 33) },
		func(o *daemonv1.CompareBackupOutcome) { o.JarsChanged = []string{"../bad.jar"} },
		func(o *daemonv1.CompareBackupOutcome) { o.JarsChanged = []string{"z.jar", "a.jar"} },
		func(o *daemonv1.CompareBackupOutcome) { o.JarsChanged = make([]string, 33) },
		func(o *daemonv1.CompareBackupOutcome) { o.BackupBytes = math.MaxUint64 },
		func(o *daemonv1.CompareBackupOutcome) { o.OnlyInBackup = 1000001 },
		func(o *daemonv1.CompareBackupOutcome) { o.TypeChanged = 2 },
		func(o *daemonv1.CompareBackupOutcome) { o.TopLevel[0].CurrentBytes = 5 },
	} {
		o := proto.Clone(base).(*daemonv1.CompareBackupOutcome)
		mutate(o)
		if _, err := comparisonResult(o); err == nil {
			t.Errorf("accepted hostile outcome %v", o)
		}
	}
}

// Task: TASK-0452 AC-02
func FuzzComparisonOutcome(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0x08, 0x01})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 65537 {
			return
		}
		var o daemonv1.CompareBackupOutcome
		if proto.Unmarshal(data, &o) != nil {
			return
		}
		r, err := comparisonResult(&o)
		if err != nil {
			return
		}
		if r.Changed < r.TypeChanged || r.BackupBytes < 0 || len(r.TopLevel) > 32 {
			t.Fatal("accepted invalid result")
		}
	})
}
