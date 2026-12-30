package servers_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

func renamed(context.Context, pgx.Tx, bool) error { return nil }

const readTagNodes = "SELECT node_id FROM infra.node_tags WHERE tag = $1"

// A rename reaches every node with the tag or none of them, and its caller
// needs the permission on each of these nodes.
//
// Task: TASK-0529 (S-01, SPEC-0016 A22)
func TestAttackRenameNodeTag(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	a := w.node("a", 4096, []string{"eu", "fast"}, "192.0.2.1", "25565").NodeID
	b := w.node("b", 4096, []string{"eu"}, "192.0.2.2", "25565").NodeID
	c := w.node("c", 4096, []string{"us"}, "192.0.2.3", "25565").NodeID
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	before := map[string][]string{a: {"eu", "fast"}, b: {"eu"}, c: {"us"}}
	reader := delegate(t, w.p, w.root, "reader", allNodes(), "admin.nodes.read")
	limited := delegate(t, w.p, w.root, "limited", onNodes(a), "admin.nodes.manage")
	broken := errors.New("broken")
	for _, tc := range []struct {
		what string
		err  error
		code apierrors.Code
	}{
		{what: "without the permission", err: s.RenameNodeTag(t.Context(), reader, "eu", "europe", renamed), code: apierrors.Forbidden},
		{what: "with a grant for one of the two nodes", err: s.RenameNodeTag(t.Context(), limited, "eu", "europe", renamed), code: apierrors.Forbidden},
		{what: "a tag without a node and a grant for one node", err: s.RenameNodeTag(t.Context(), limited, "none", "europe", renamed), code: apierrors.Forbidden},
		{what: "a tag of another node", err: s.RenameNodeTag(t.Context(), root, "eu", "us", renamed), code: apierrors.Conflict},
		{what: "no tag", err: s.RenameNodeTag(t.Context(), root, "eu", "Not A Tag", renamed), code: apierrors.ValidationFailed},
	} {
		wantProblem(t, tc.what, tc.err, tc.code)
		w.wantTags(tc.what, before)
	}
	if err := s.RenameNodeTag(t.Context(), root, "eu", "europe", func(context.Context, pgx.Tx, bool) error { return broken }); !errors.Is(err, broken) {
		t.Errorf("the error of the caller: %v", err)
	}
	w.wantTags("after an error of the caller", before)

	events := len(activitytest.Events(t, w.p.Pool, genactivity.AdminNodeUpdate))
	if err := s.RenameNodeTag(t.Context(), limited, "fast", "nvme", renamed); err != nil {
		t.Fatalf("on the only node of the tag: %v", err)
	}
	if err := s.RenameNodeTag(t.Context(), root, "eu", "europe", renamed); err != nil {
		t.Fatal(err)
	}
	w.wantTags("renamed", map[string][]string{a: {"europe", "nvme"}, b: {"europe"}, c: {"us"}})
	if n := len(activitytest.Events(t, w.p.Pool, genactivity.AdminNodeUpdate)); n != events+3 {
		t.Errorf("%d events, want one for each of the 3 changed nodes", n-events)
	}
	ran := false
	if err := s.RenameNodeTag(t.Context(), root, "us", "us", func(_ context.Context, _ pgx.Tx, merged bool) error { ran = !merged; return nil }); err != nil || !ran {
		t.Errorf("an unchanged name: %v, ran %t", err, ran)
	}
	if n := len(activitytest.Events(t, w.p.Pool, genactivity.AdminNodeUpdate)); n != events+3 {
		t.Error("an unchanged name records an event")
	}
}

// Task: TASK-0529 (S-01, SPEC-0016 A21, A23)
func TestAttackChangeUnusedNodeTag(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	a := w.node("a", 4096, []string{"eu"}, "192.0.2.1", "25565").NodeID
	s := w.p.App.Servers
	limited := delegate(t, w.p, w.root, "limited", onNodes(a), "admin.nodes.manage")
	ran := 0
	run := func(context.Context, pgx.Tx) error { ran++; return nil }
	wantProblem(t, "a grant for one node", s.ChangeUnusedNodeTag(t.Context(), limited, "new", run), apierrors.Forbidden)
	if err := s.ChangeUnusedNodeTag(t.Context(), paneltest.Subject(w.root), "eu", run); !errors.Is(err, servers.ErrTagTaken) {
		t.Errorf("a tag of a node: %v", err)
	}
	wantProblem(t, "no tag", s.ChangeUnusedNodeTag(t.Context(), paneltest.Subject(w.root), "Not A Tag", run), apierrors.ValidationFailed)
	if ran != 0 {
		t.Errorf("ran %d times after a refusal", ran)
	}
	if err := s.ChangeUnusedNodeTag(t.Context(), paneltest.Subject(w.root), "new", run); err != nil || ran != 1 {
		t.Errorf("an unused tag: %v, ran %d times", err, ran)
	}
}

// The new name is refused only for a node that the caller may read. A tag of
// another node is not told apart from a free name: the two tags become one, and
// the caller of the function learns that newTag is not only its own.
//
// Task: TASK-0529 (S-01, SPEC-0016 A22)
func TestAttackRenameNodeTagTellsNoForeignTag(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	mine := w.node("mine", 4096, []string{"eu", "fast"}, "192.0.2.1", "25565").NodeID
	other := w.node("other", 4096, []string{"customer-x"}, "192.0.2.2", "25565").NodeID
	s := w.p.App.Servers
	limited := delegate(t, w.p, w.root, "limited", onNodes(mine), "admin.nodes.manage")
	rename := func(tag, newTag string) (merged bool, err error) {
		err = s.RenameNodeTag(t.Context(), limited, tag, newTag, func(_ context.Context, _ pgx.Tx, m bool) error { merged = m; return nil })
		return merged, err
	}
	_, err := rename("eu", "fast")
	wantProblem(t, "a tag of the own node", err, apierrors.Conflict)
	if merged, err := rename("eu", "customer-y"); err != nil || merged {
		t.Errorf("a free name: %v, merged %t", err, merged)
	}
	if merged, err := rename("customer-y", "customer-x"); err != nil || !merged {
		t.Errorf("a tag of a hidden node: %v, merged %t", err, merged)
	}
	w.wantTags("renamed", map[string][]string{mine: {"customer-x", "fast"}, other: {"customer-x"}})
	wantProblem(t, "for an admin who sees both", s.RenameNodeTag(t.Context(), paneltest.Subject(w.root), "fast", "customer-x", renamed), apierrors.Conflict)
}

// The permission is decided before the locks, so that nobody without it makes
// others wait, and again under them.
//
// Task: TASK-0529 (S-01)
func TestAttackRenameNodeTagDecidesTwice(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	a := w.node("a", 4096, []string{"eu"}, "192.0.2.1", "25565").NodeID
	b := w.node("b", 4096, []string{"us"}, "192.0.2.2", "25565").NodeID
	limited := delegate(t, w.p, w.root, "limited", onNodes(a), "admin.nodes.manage")
	tx, err := w.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := w.p.App.Infra.LockTagNames(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- w.p.App.Servers.RenameNodeTag(context.Background(), limited, "us", "usa", renamed)
	}()
	wantProblem(t, "while another one holds the lock", paneltest.Outcome(t, done), apierrors.Forbidden)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	s, ready, release := pausedService(t, w.p, "infra.node_tags.names")
	go func() {
		done <- s.RenameNodeTag(authz.WithGrantCache(context.Background()), limited, "eu", "europe", renamed)
	}()
	paneltest.Wait(t, ready)
	if _, err := w.p.App.Roles.AssignRoles(t.Context(), paneltest.Subject(w.root), limited.UserID, []string{}); err != nil {
		t.Fatal(err)
	}
	close(release)
	wantProblem(t, "revoked meanwhile", paneltest.Outcome(t, done), apierrors.Forbidden)
	w.wantTags("refused", map[string][]string{a: {"eu"}, b: {"us"}})
}

// Two renames to the same name would merge two tags: the second one waits for
// the first and is refused.
//
// Task: TASK-0529
func TestRenameNodeTagTwiceToTheSameName(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	a := w.node("a", 4096, []string{"eu"}, "192.0.2.1", "25565").NodeID
	b := w.node("b", 4096, []string{"us"}, "192.0.2.2", "25565").NodeID
	root := paneltest.Subject(w.root)
	s, ready, release := pausedService(t, w.p, "UPDATE infra.node_tags SET tag")
	errFirst, errSecond := raceNodeLock(t, w.p, ready, release,
		func() error { return s.RenameNodeTag(context.Background(), root, "eu", "one", renamed) },
		func() error { return w.p.App.Servers.RenameNodeTag(context.Background(), root, "us", "one", renamed) })
	if errFirst != nil || !errors.Is(errSecond, servers.ErrTagTaken) {
		t.Fatalf("first: %v, second: %v", errFirst, errSecond)
	}
	w.wantTags("after both", map[string][]string{a: {"one"}, b: {"us"}})
}

// A change of a node's tags and a rename wait for each other at the node row.
// Neither of them loses what the other one wrote, and the rename does not miss
// a node that got the tag while it waited.
//
// Task: TASK-0529
func TestRenameNodeTagVersusNodeSettings(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	a := w.node("a", 4096, []string{"eu"}, "192.0.2.1", "25565").NodeID
	b := w.node("b", 4096, []string{"us"}, "192.0.2.2", "25565").NodeID
	root := paneltest.Subject(w.root)
	settings := func(s *servers.Service, node string, tags ...string) error {
		_, err := s.UpdateNodeSettings(context.Background(), root, node, servers.SettingsUpdate{Tags: &tags})
		return err
	}

	// The settings hold node a: the rename waits and keeps the added tag.
	s, ready, release := pausedService(t, w.p, "DELETE FROM infra.node_tags")
	errSettings, errRename := raceNodeLock(t, w.p, ready, release,
		func() error { return settings(s, a, "eu", "fast") },
		func() error {
			return w.p.App.Servers.RenameNodeTag(context.Background(), root, "eu", "europe", renamed)
		})
	if errSettings != nil || errRename != nil {
		t.Fatalf("settings: %v, rename: %v", errSettings, errRename)
	}
	w.wantTags("settings first", map[string][]string{a: {"europe", "fast"}, b: {"us"}})

	// Node b gets the tag after the rename has read who carries it.
	s, ready, release = pausedServiceAt(t, w.p, readTagNodes, 2)
	errRename, errSettings = raceNodeLock(t, w.p, ready, release,
		func() error { return s.RenameNodeTag(context.Background(), root, "europe", "eu", renamed) },
		func() error { return settings(w.p.App.Servers, b, "europe", "us") })
	if errSettings != nil || errRename != nil {
		t.Fatalf("settings: %v, rename: %v", errSettings, errRename)
	}
	w.wantTags("a node joins", map[string][]string{a: {"eu", "fast"}, b: {"eu", "us"}})
}

// The nodes are locked in ID order, like by every other transaction that
// reaches several nodes.
//
// Task: TASK-0529
func TestRenameNodeTagLocksNodesInOrder(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	a := w.node("a", 4096, []string{"eu"}, "192.0.2.1", "25565").NodeID
	b := w.node("b", 4096, []string{"eu"}, "192.0.2.2", "25565").NodeID
	nodes := []string{a, b}
	slices.Sort(nodes)
	s, ready, release := pausedServiceAt(t, w.p, "-- name: LockNode ", 2)
	errRename, errShare := raceNodeLock(t, w.p, ready, release,
		func() error {
			return s.RenameNodeTag(context.Background(), paneltest.Subject(w.root), "eu", "europe", renamed)
		},
		func() error {
			return pgx.BeginFunc(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
				return w.p.App.Infra.LockNodesShare(context.Background(), tx, []string{nodes[1], nodes[0]})
			})
		})
	if errRename != nil || errShare != nil {
		t.Fatalf("rename: %v, the other: %v", errRename, errShare)
	}
	w.wantTags("renamed", map[string][]string{a: {"europe"}, b: {"europe"}})
}
