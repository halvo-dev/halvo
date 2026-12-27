package authz

import (
	"context"
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/shared/ids"
)

// fixedGrants answers every subject with base (the fake grant sets a test
// injects): a key subject must still get only the narrowed set.
type fixedGrants struct{ base []permissions.Permission }

func (f fixedGrants) Grants(_ context.Context, s Subject, _ Resource) ([]permissions.Permission, error) {
	if s.Key != nil {
		return nil, nil // Check must ask for the owner, never the key subject
	}
	return slices.Clone(f.base), nil
}

// SPEC-0009 AC-10 (D16, D17, D20, D24; SPEC-0010 D25): an API key's
// grants are its scopes ∩ the user's (creator's) current grants in the
// key's scope only; a key subject is never a root admin; an application
// key holds nothing once its creator lacks admin.api_keys.manage.
// AC: SPEC-0009 AC-10
func TestAttackApiKeySubjectGrants(t *testing.T) {
	ctx := context.Background()
	w := newWorld(string(permissions.ServerFilesRead), string(permissions.ServerConsoleRead))
	a := New(w.g)
	server := Server(w.serverID, w.owner)
	key := ids.New(ids.Key)

	has := func(s Subject, p permissions.Permission, r Resource) bool { return a.Has(ctx, s, p, r) }

	// Account key of the owner: every server permission without scopes,
	// the scopes with them; never an admin permission.
	all := NewKeySubject(w.owner, key, AccountKey, nil, false)
	if all.RootAdmin || all.Key.ID() != key || all.Key.Kind() != AccountKey {
		t.Fatalf("subject %+v", all)
	}
	for _, p := range serverKeys {
		if !has(all, p, server) {
			t.Errorf("owner key without scopes lacks %s", p)
		}
	}
	scoped := NewKeySubject(w.owner, key, AccountKey, []string{string(permissions.ServerFilesRead), string(permissions.AdminNodesRead)}, false)
	for _, p := range serverKeys {
		if got := has(scoped, p, server); got != (p == permissions.ServerFilesRead) {
			t.Errorf("scoped owner key: %s = %v", p, got)
		}
	}
	// A subuser's key: scopes ∩ the stored grants.
	sub := NewKeySubject(w.sub, key, AccountKey, []string{string(permissions.ServerFilesRead), string(permissions.ServerFilesUpdate)}, false)
	if !has(sub, permissions.ServerFilesRead, server) || has(sub, permissions.ServerFilesUpdate, server) || has(sub, permissions.ServerConsoleRead, server) {
		t.Error("subuser key is not scopes ∩ grants")
	}
	// A stranger's key holds nothing; a root admin's account key holds the
	// server permissions of the root (on every server) ∩ scopes, never an
	// admin permission and never a root bypass.
	if has(NewKeySubject(w.ns, key, AccountKey, nil, false), permissions.ServerDetailsRead, server) {
		t.Error("stranger key")
	}
	rootKey := NewKeySubject(w.root, key, AccountKey, nil, true)
	if !has(rootKey, permissions.ServerFilesRead, server) || rootKey.RootAdmin {
		t.Error("root account key on a foreign server")
	}
	for _, p := range adminKeys {
		if has(rootKey, p, Admin()) {
			t.Errorf("a root admin's account key holds %s", p)
		}
	}
	if has(rootKey, permissions.ServerFilesRead, ServerState(w.serverID, w.owner, false, true)) {
		t.Error("a key outlives the server's deletion state")
	}

	// Application keys: the creator's admin grants ∩ scopes, admin scope
	// only; a non-root creator (no roles yet, D24) holds nothing.
	app := NewKeySubject(w.root, key, ApplicationKey, []string{string(permissions.AdminNodesRead), string(permissions.AdminApiKeysManage)}, true)
	for _, p := range adminKeys {
		// admin.api_keys.manage implies admin.api_keys.read (SPEC-0010 D3,
		// D30): the scope is expanded before the intersection.
		want := p == permissions.AdminNodesRead || p == permissions.AdminApiKeysManage || p == permissions.AdminApiKeysRead
		if has(app, p, Admin()) != want {
			t.Errorf("application key: %s", p)
		}
	}
	if has(app, permissions.ServerFilesRead, server) || app.RootAdmin {
		t.Error("an application key acts on servers or as root")
	}
	if has(NewKeySubject(w.owner, key, ApplicationKey, []string{string(permissions.AdminNodesRead), string(permissions.AdminApiKeysManage)}, false), permissions.AdminNodesRead, Admin()) {
		t.Error("a non-root creator's application key holds an admin permission")
	}
	if has(NewKeySubject(w.root, key, ApplicationKey, nil, true), permissions.AdminNodesRead, Admin()) {
		t.Error("an application key without scopes holds something")
	}
	if has(NewKeySubject(w.root, key, KeyKind("other"), nil, true), permissions.ServerFilesRead, server) {
		t.Error("an unknown key kind holds something")
	}

	// D20: the creator losing admin.api_keys.manage ends the application
	// key, also with another source; the source is asked for the owner,
	// not the key subject.
	creator := fixedGrants{base: []permissions.Permission{permissions.AdminNodesRead}}
	if New(creator).Has(ctx, app, permissions.AdminNodesRead, Admin()) {
		t.Error("the creator lacks admin.api_keys.manage, the key still acts")
	}
	creator.base = append(creator.base, permissions.AdminApiKeysManage)
	if !New(creator).Has(ctx, app, permissions.AdminNodesRead, Admin()) || New(creator).Has(ctx, app, permissions.AdminUsersManage, Admin()) {
		t.Error("fake source: not scopes ∩ creator grants")
	}
	// M1Grants and the direct set computation (the subuser granting rule)
	// narrow the same way.
	if held, _ := (M1Grants{}).Grants(ctx, scoped, server); !slices.Equal(held, []permissions.Permission{permissions.ServerFilesRead}) {
		t.Errorf("M1Grants: %v", held)
	}
	if held, _ := grantsFor(ctx, w.db, w.g.logger, scoped, server); !slices.Equal(held, []permissions.Permission{permissions.ServerFilesRead}) {
		t.Errorf("grantsFor: %v", held)
	}
	if o := OwnerSubject(app); o.Key != nil || !o.RootAdmin || o.UserID != w.root {
		t.Errorf("owner %+v", o)
	}
	if o := OwnerSubject(Subject{UserID: w.owner}); o.UserID != w.owner || o.Key != nil {
		t.Errorf("owner of a session subject %+v", o)
	}
	// The per-request cache keys on the owner subject: a key subject and
	// the owner's own requests share it, two keys never mix their scopes.
	cctx := WithGrantCache(ctx)
	if !a.Has(cctx, all, permissions.ServerConsoleRead, server) || a.Has(cctx, scoped, permissions.ServerConsoleRead, server) {
		t.Error("cache mixed two keys of one owner")
	}
}

// rv0084 finding 2 (SPEC-0009 D17; SPEC-0010 D3, D30): an application key's
// scopes are expanded under the catalog implications before the
// intersection with the creator's current grants — a manage-only key holds
// the implied read — and the intersection is never expanded: a creator who
// holds the manage key but not the read key gives the key no read.
func TestAttackApiKeyScopeImplications(t *testing.T) {
	ctx := context.Background()
	manageOnly := NewKeySubject("creator", ids.New(ids.Key), ApplicationKey,
		[]string{string(permissions.AdminNodesManage), string(permissions.AdminServersSuspend), string(permissions.AdminApiKeysManage)}, true)
	a := New(nil)
	for _, p := range []permissions.Permission{permissions.AdminNodesManage, permissions.AdminNodesRead, permissions.AdminServersSuspend, permissions.AdminServersRead} {
		if err := a.Check(ctx, manageOnly, p, Admin()); err != nil {
			t.Errorf("manage-only key, root creator: %s: %v", p, err)
		}
	}
	if a.Has(ctx, manageOnly, permissions.AdminUsersRead, Admin()) {
		t.Error("an implication of a scope the key does not have")
	}
	// The creator holds admin.nodes.manage (and admin.api_keys.manage)
	// but not admin.nodes.read: the key gets manage, never the read.
	creator := fixedGrants{base: []permissions.Permission{permissions.AdminNodesManage, permissions.AdminApiKeysManage}}
	b := New(creator)
	if !b.Has(ctx, manageOnly, permissions.AdminNodesManage, Admin()) || b.Has(ctx, manageOnly, permissions.AdminNodesRead, Admin()) {
		t.Error("the intersection was expanded beyond the creator's grants")
	}
	// A read-only scope never implies the manage key.
	readOnly := NewKeySubject("creator", ids.New(ids.Key), ApplicationKey, []string{string(permissions.AdminNodesRead)}, true)
	if a.Has(ctx, readOnly, permissions.AdminNodesManage, Admin()) || !a.Has(ctx, readOnly, permissions.AdminNodesRead, Admin()) {
		t.Error("a read scope")
	}
}

// TASK-0537: only an application key has a creator to ask, who is the plain
// account and never a key.
func TestKeyCreator(t *testing.T) {
	user, key := ids.New(ids.User), ids.New(ids.Key)
	for _, root := range []bool{true, false} {
		got, ok := NewKeySubject(user, key, ApplicationKey, []string{string(permissions.AdminNodesPower)}, root).Creator()
		if want := (Subject{UserID: user, RootAdmin: root}); !ok || got != want {
			t.Errorf("root %v: %+v %v, want %+v", root, got, ok, want)
		}
	}
	for name, s := range map[string]Subject{"account key": NewKeySubject(user, key, AccountKey, nil, true), "session": {UserID: user, RootAdmin: true}, "nobody": {}} {
		if got, ok := s.Creator(); ok {
			t.Errorf("%s has the creator %+v", name, got)
		}
	}
}
