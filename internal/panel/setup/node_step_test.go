package setup_test

import (
	"context"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/setup"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TASK-0216 (audit J-05, SPEC-0012 D20(8)): the node step completes only
// once a node has enrolled; a node that was only created is not enough.
// Skipping stays possible.
func TestSetupNodeStepNeedsAnEnrolledNode(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	svc := newService(t, p, setup.Deps{})
	issued, _, err := svc.IssueCode(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	tok := session(t, svc, issued)
	doneUntilAdmin(t, svc, tok)
	if _, err := svc.UpdateStep(ctx, tok, setup.StepAdmin, setup.StepInput{Username: "boss", Email: "boss@example.com",
		Password: secret.New("correct horse battery staple")}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []setup.Step{setup.StepMail, setup.StepRecovery, setup.StepMasterKey, setup.StepBackupTarget} {
		if _, err := svc.UpdateStep(ctx, tok, step, setup.StepInput{Skip: true}); err != nil {
			t.Fatalf("skip %s: %v", step, err)
		}
	}

	if _, err := svc.UpdateStep(ctx, tok, setup.StepNode, setup.StepInput{}); code(t, err) != apierrors.Conflict {
		t.Fatalf("node step without any node: %v", err)
	}
	node, _, err := p.App.Infra.CreateNode(ctx, "local", "https://panel.example.com:8443")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateStep(ctx, tok, setup.StepNode, setup.StepInput{}); code(t, err) != apierrors.Conflict {
		t.Fatalf("node step with a node that never connected: %v", err)
	}
	if _, err := p.Pool.Exec(ctx, `UPDATE infra.nodes SET enrolled_at = now(), enrollment_epoch = 1, public_key = decode(repeat('ab', 32), 'hex') WHERE id = $1`, node.ID); err != nil {
		t.Fatal(err)
	}
	res, err := svc.UpdateStep(ctx, tok, setup.StepNode, setup.StepInput{})
	if err != nil {
		t.Fatalf("node step after the node enrolled: %v", err)
	}
	if res.State.Current == nil || *res.State.Current != setup.StepEggs {
		t.Fatalf("current step %v", res.State.Current)
	}
}

func TestSetupNodeStepSkipNeedsNoNode(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	svc := newService(t, p, setup.Deps{})
	issued, _, err := svc.IssueCode(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	tok := session(t, svc, issued)
	doneUntilAdmin(t, svc, tok)
	if _, err := svc.UpdateStep(ctx, tok, setup.StepAdmin, setup.StepInput{Username: "boss", Email: "boss@example.com",
		Password: secret.New("correct horse battery staple")}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []setup.Step{setup.StepMail, setup.StepRecovery, setup.StepMasterKey, setup.StepBackupTarget, setup.StepNode} {
		if _, err := svc.UpdateStep(ctx, tok, step, setup.StepInput{Skip: true}); err != nil {
			t.Fatalf("skip %s: %v", step, err)
		}
	}
}
