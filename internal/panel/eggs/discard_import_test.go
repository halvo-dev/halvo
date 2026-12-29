package eggs_test

import (
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// A discarded preview no longer counts against the open ones, and only its
// creator can discard it.
//
// Task: TASK-0529 (S-01)
func TestAttackDiscardImport(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s, root, other := e.p.App.Eggs, paneltest.Subject(e.root), paneltest.Subject(e.p.CreateUser("other-admin", true))
	preview, err := s.ImportContent(t.Context(), root, []byte(`{"meta":{"version":"PTDL_v2"}}`))
	if err != nil || preview.ErrorCount == 0 {
		t.Fatalf("%+v %v", preview, err)
	}
	if err := s.DiscardImport(t.Context(), paneltest.Subject(e.p.CreateUser("nobody", false)), preview.ID); problem.CodeOf(err) != apierrors.Forbidden {
		t.Errorf("without the permission: %v", err)
	}
	if err := s.DiscardImport(t.Context(), other, preview.ID); err != nil {
		t.Errorf("the preview of another user is like none: %v", err)
	}
	if _, err := s.GetImport(t.Context(), root, preview.ID); err != nil {
		t.Fatalf("after the attempt of another user: %v", err)
	}
	if err := s.DiscardImport(t.Context(), root, preview.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Confirm(t.Context(), root, preview.ID, eggs.ConfirmInput{}); problem.CodeOf(err) != apierrors.NotFound {
		t.Errorf("a discarded preview: %v", err)
	}
	var open int
	if err := e.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM eggs.import_previews`).Scan(&open); err != nil || open != 0 {
		t.Errorf("%d previews left, %v", open, err)
	}
}
