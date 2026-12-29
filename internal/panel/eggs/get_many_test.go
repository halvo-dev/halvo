package eggs_test

import (
	"slices"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Several eggs in one read: with definitions and server counts, for a holder
// of admin.eggs.read only, and never more than the limit.
//
// Task: TASK-0529 (S-01, S-07)
func TestAttackGetManyEggs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	root := paneltest.Subject(e.root)
	used, free := e.p.CreateEgg(e.root, format.TestServer()).ID, e.p.CreateEgg(e.root, format.TestServer()).ID
	node := e.p.EnrollNode("eggs")
	node.MustHello(t)
	e.server(node.NodeID, used, "hello")

	got, err := e.p.App.Eggs.GetMany(t.Context(), root, []string{used, free, ids.New(ids.Egg)})
	if err != nil || len(got) != 2 {
		t.Fatalf("%d eggs: %v", len(got), err)
	}
	for id, servers := range map[string]int64{used: 1, free: 0} {
		one, err := e.p.App.Eggs.Get(t.Context(), root, id)
		if err != nil {
			t.Fatal(err)
		}
		a, errA := format.Canonical(one.Definition)
		b, errB := format.Canonical(got[id].Definition)
		if errA != nil || errB != nil || string(a) != string(b) || got[id].Version != one.Version || got[id].ServerCount != servers {
			t.Errorf("egg %s: %+v, want %+v", id, got[id], one)
		}
	}
	if got, err := e.p.App.Eggs.GetMany(t.Context(), root, nil); err != nil || len(got) != 0 {
		t.Errorf("no IDs: %v %v", got, err)
	}
	if got, err := e.p.App.Eggs.GetMany(t.Context(), root, slices.Repeat([]string{used}, eggs.MaxEggsPerRead+1)); err != nil || len(got) != 1 {
		t.Errorf("one egg many times: %d eggs, %v", len(got), err)
	}
	many := make([]string, eggs.MaxEggsPerRead+1)
	for i := range many {
		many[i] = ids.New(ids.Egg)
	}
	if _, err := e.p.App.Eggs.GetMany(t.Context(), root, many); problem.CodeOf(err) != apierrors.ValidationFailed {
		t.Errorf("more than the limit: %v", err)
	}
	if _, err := e.p.App.Eggs.GetMany(t.Context(), paneltest.Subject(e.p.CreateUser("nobody", false)), []string{used}); problem.CodeOf(err) != apierrors.Forbidden {
		t.Errorf("without the permission: %v", err)
	}
}
