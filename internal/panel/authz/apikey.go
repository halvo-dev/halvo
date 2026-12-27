package authz

import (
	"slices"

	"github.com/halvo/halvo/gen/permissions"
)

// The API-key subject (SPEC-0009 D16–D18, D20, D24, D38; SPEC-0010 D25;
// S-01, T-B10).
//
// A request authenticated by an API key carries a Subject whose Key is
// set; RootAdmin is always false, so no code path that looks at the flag
// treats a key as a root admin (parity D1: no admin full access through
// keys; SPEC-0010 D25: never the creator's root flag). Every decision goes
// through Check, which computes the key's grants as
//
//   - account key: the user's grants (its current root flag included) on
//     the resource, server scope only (never admin), ∩ the key's scopes
//     expanded under the catalog implications (every server permission
//     when the key has none, D56);
//   - application key: the creator's current admin grants ∩ the key's
//     scopes expanded under the catalog implications (D17; SPEC-0010 D3,
//     D30: expansion before the intersection), admin scope only, and
//     nothing at all once the creator no longer holds
//     admin.api_keys.manage (D17, D20: a demoted creator demotes, and the
//     loss of the permission ends, the key).
//
// The grants are read on every request (the per-request cache of D20 keys
// on the owner subject), so a change of the user's or creator's grants
// applies to the key's next request.

// KeyKind is the kind of an API key subject.
type KeyKind string

// The API key kinds.
const (
	AccountKey     KeyKind = "account"
	ApplicationKey KeyKind = "application"
)

// KeyGrant is the API key of a subject. Its fields are fixed at
// construction (NewKeySubject); a Subject holds it by pointer, so Subject
// stays comparable.
type KeyGrant struct {
	id     string
	kind   KeyKind
	all    bool
	scopes map[permissions.Permission]bool
	// ownerRoot is the user's (creator's) current root flag: the base of
	// the grant computation, never the subject's RootAdmin.
	ownerRoot bool
}

// ID returns the key's key_… ID.
func (k *KeyGrant) ID() string { return k.id }

// Kind returns the key's kind.
func (k *KeyGrant) Kind() KeyKind { return k.kind }

// NewKeySubject returns the subject of a request authenticated by the API
// key keyID of userID (the account key's user or the application key's
// creator). scopes nil means every server permission (account keys only);
// an application key without scopes holds nothing. ownerRoot is the
// user's current root flag, read in the request.
func NewKeySubject(userID, keyID string, kind KeyKind, scopes []string, ownerRoot bool) Subject {
	k := &KeyGrant{id: keyID, kind: kind, ownerRoot: ownerRoot, scopes: map[permissions.Permission]bool{}}
	if scopes == nil && kind == AccountKey {
		k.all = true
	}
	// SPEC-0010 D3, D30 (rv0084 finding 2): the key's scopes are expanded
	// under the catalog implications (a *.manage scope includes its
	// *.read) before they are intersected with the owner's current grants
	// (narrow); the intersection itself is never expanded, so it cannot
	// restore a permission the owner lacks. Node-restricted roles
	// (TASK-0091, SPEC-0010 D4, D27): the intersection keeps the owner's
	// per-permission node coverage — narrow filters the owner's set on one
	// resource (its node), narrowAdmin keeps each permission's NodeScope,
	// so a key scope never widens a permission beyond the nodes the
	// creator holds it on.
	keys := make([]permissions.Permission, 0, len(scopes))
	for _, s := range scopes {
		keys = append(keys, permissions.Permission(s))
	}
	for _, p := range permissions.Expand(keys...) {
		k.scopes[p] = true
	}
	return Subject{UserID: userID, Key: k}
}

// owner is the subject whose grants a key subject narrows.
func (s Subject) owner() Subject {
	return Subject{UserID: s.UserID, RootAdmin: s.Key.ownerRoot}
}

// Creator returns the account behind an application key, with its current
// root flag; ok is false for every other subject. It serves the one kind of
// decision that asks for server grants a key cannot hold: an admin operation
// on a node's servers (sendNodePowerAction) that the key's own scopes have
// already allowed. It never replaces the check of the key itself.
func (s Subject) Creator() (Subject, bool) {
	if s.Key == nil || s.Key.kind != ApplicationKey {
		return Subject{}, false
	}
	return s.owner(), true
}

// keyScope is the only scope a key kind acts in.
func (k *KeyGrant) keyScope() permissions.Scope {
	if k.kind == ApplicationKey {
		return permissions.AdminScope
	}
	return permissions.ServerScope
}

// narrow filters the owner's grants base on a resource of scope to the
// key's grants.
func (k *KeyGrant) narrow(scope permissions.Scope, base []permissions.Permission) []permissions.Permission {
	if (k.kind != AccountKey && k.kind != ApplicationKey) || scope != k.keyScope() {
		return nil
	}
	if k.kind == ApplicationKey && !slices.Contains(base, permissions.AdminApiKeysManage) {
		return nil
	}
	out := make([]permissions.Permission, 0, len(base))
	for _, p := range base {
		if k.all || k.scopes[p] {
			out = append(out, p)
		}
	}
	return out
}

// narrowAdmin is narrow over node-scoped admin grants (SPEC-0010 D27,
// D30): an application key whose creator holds admin.api_keys.manage
// (node-independent, so unrestricted) holds each of its expanded scopes
// with exactly the creator's NodeScope of that permission; never root,
// never anything for an account key or a creator without the permission.
func (k *KeyGrant) narrowAdmin(base AdminGrants) AdminGrants {
	out := AdminGrants{m: map[permissions.Permission]NodeScope{}}
	if k.kind != ApplicationKey || !base.Nodes(permissions.AdminApiKeysManage).All {
		return out
	}
	for _, p := range adminKeys {
		if !k.scopes[p] {
			continue
		}
		if sc := base.Nodes(p); !sc.Empty() {
			out.m[p] = sc
		}
	}
	return out
}

// OwnerSubject returns the subject a key subject acts for, with the
// owner's current root flag (the application key's creator for the
// creator-permission check of D20); a subject without a key is returned
// unchanged.
func OwnerSubject(s Subject) Subject {
	if s.Key == nil {
		return s
	}
	return s.owner()
}
