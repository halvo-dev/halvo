//go:build halvo_evidence

package main

import (
	"testing"

	"github.com/halvo/halvo/tools/internal/notes"
)

// Run explicitly after the real VM evidence has been copied into this tree.
// It exercises results mode for AC-09 without inventing unrelated CI results.
func TestCandidateFreshVMEvidence(t *testing.T) {
	notes.Require(t, "../..", "specs")
	cfg, _ := ResolveInternal(DefaultConfig("../.."))
	report, err := Check(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Errors) != 0 {
		t.Fatalf("static errors: %v", report.Errors)
	}

	// Other ACs have no CI result bundles here. Validate their declarations
	// above, then require only the real fresh-VM verdict in results mode.
	cfg.Results = t.TempDir()
	report, err = Check(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, verdict := range report.Verdicts {
		if verdict.AC.ID.String() == "SPEC-0012 AC-09" {
			if verdict.State != Covered {
				t.Fatalf("SPEC-0012 AC-09: %s (%v)", verdict.State, verdict.Why)
			}
			t.Log("results mode: SPEC-0012 AC-09 covered by candidate-matched D24 fresh-vm evidence")
			return
		}
	}
	t.Fatal("SPEC-0012 AC-09 not found")
}
