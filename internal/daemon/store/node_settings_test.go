package store

import (
	"math"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

func TestNodeSettingsRevisionPersistsFullUint64AndRejectsStale(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	for _, revision := range []uint64{1, math.MaxUint64, 2} {
		if err := s.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{SettingsRevision: revision}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetAppliedSettingsRevision(t.Context(), math.MaxUint64); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = openTest(t, dir, 1)
	settings, err := s.NodeSettings(t.Context())
	if err != nil || settings.GetSettingsRevision() != math.MaxUint64 {
		t.Fatal(settings, err)
	}
	if revision, err := s.AppliedSettingsRevision(t.Context()); err != nil || revision != math.MaxUint64 {
		t.Fatal(revision, err)
	}
	// Resetting the physical boot baseline cannot reset the desired fence.
	if err := s.SetAppliedSettingsRevision(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{SettingsRevision: 3}); err != nil {
		t.Fatal(err)
	}
	settings, err = s.NodeSettings(t.Context())
	if err != nil || settings.GetSettingsRevision() != math.MaxUint64 {
		t.Fatal(settings, err)
	}
}
