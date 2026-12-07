package authz

import (
	"errors"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

func heldSet(ps ...permissions.Permission) map[permissions.Permission]bool {
	m := map[permissions.Permission]bool{}
	for _, p := range ps {
		m[p] = true
	}
	return m
}

func pointersOf(t *testing.T, err error) []string {
	t.Helper()
	var p *problem.Error
	if !errors.As(err, &p) {
		t.Fatalf("not a problem: %v", err)
	}
	var out []string
	for _, f := range p.Fields {
		out = append(out, f.Pointer)
	}
	return out
}

// SPEC-0005 AC-04 / S-01 / T-B14, unit part with fake grant sets: the
// granting rule checks the difference, rejects unknown, non-grantable and
// duplicate keys with pointers and never filters silently.
// AC: SPEC-0005 AC-04
func TestCheckGrant(t *testing.T) {
	const (
		cr = permissions.ServerConsoleRead
		cc = permissions.ServerConsoleCommand
		fr = permissions.ServerFilesRead
		ps = permissions.ServerPowerStart
	)
	cases := []struct {
		name      string
		held      []permissions.Permission
		stored    []string
		requested []string
		code      apierrors.Code
		sentinel  error
		pointers  []string
		final     []permissions.Permission
		changed   bool
	}{
		{name: "create with held keys", held: []permissions.Permission{cr, fr}, requested: []string{string(fr), string(cr)}, final: []permissions.Permission{cr, fr}, changed: true},
		{name: "create empty", held: nil, requested: nil, final: []permissions.Permission{}},
		{name: "add a non-held key", held: []permissions.Permission{cr}, requested: []string{string(cr), string(cc)},
			code: apierrors.Forbidden, sentinel: ErrNotHeld, pointers: []string{"/permissions/1"}},
		{name: "keep a non-held key unchanged", held: []permissions.Permission{cr}, stored: []string{string(ps)}, requested: []string{string(ps), string(cr)},
			final: []permissions.Permission{cr, ps}, changed: true},
		{name: "remove a non-held key", held: []permissions.Permission{cr}, stored: []string{string(ps), string(cr)}, requested: []string{string(cr)},
			code: apierrors.Forbidden, sentinel: ErrNotHeld, pointers: []string{"/permissions"}},
		{name: "remove a held key", held: []permissions.Permission{cr}, stored: []string{string(ps), string(cr)}, requested: []string{string(ps)},
			final: []permissions.Permission{ps}, changed: true},
		{name: "no change", held: nil, stored: []string{string(ps), string(cr)}, requested: []string{string(cr), string(ps)}, final: []permissions.Permission{cr, ps}},
		{name: "unknown key", held: serverKeys, requested: []string{string(cr), "server.nope.nope"},
			code: apierrors.ValidationFailed, sentinel: ErrNotGrantable, pointers: []string{"/permissions/1"}},
		{name: "admin key", held: append(slices.Clone(serverKeys), adminKeys...), requested: []string{string(permissions.AdminUsersRead)},
			code: apierrors.ValidationFailed, sentinel: ErrNotGrantable, pointers: []string{"/permissions/0"}},
		{name: "implicit key is not stored", held: serverKeys, requested: []string{string(permissions.ServerDetailsRead)},
			code: apierrors.ValidationFailed, sentinel: ErrNotGrantable, pointers: []string{"/permissions/0"}},
		{name: "duplicate key", held: serverKeys, requested: []string{string(cr), string(fr), string(cr)},
			code: apierrors.ValidationFailed, sentinel: ErrNotGrantable, pointers: []string{"/permissions/2"}},
		{name: "validation before holding", held: nil, requested: []string{string(cc), "x"},
			code: apierrors.ValidationFailed, sentinel: ErrNotGrantable, pointers: []string{"/permissions/1"}},
		{name: "too many", held: serverKeys, requested: slices.Repeat([]string{string(cr)}, MaxSubuserPermissions+1),
			code: apierrors.ValidationFailed, sentinel: ErrNotGrantable, pointers: []string{"/permissions"}},
		{name: "stale stored key dropped without counting", held: []permissions.Permission{cr}, stored: []string{"server.gone.away", string(cr)}, requested: []string{string(cr)},
			final: []permissions.Permission{cr}},
		{name: "owner grants every grantable key", held: serverKeys, requested: grantableKeys(), final: grantableInCatalogOrder(), changed: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			final, changed, err := CheckGrant(heldSet(c.held...), c.stored, c.requested)
			if c.sentinel != nil {
				if !errors.Is(err, c.sentinel) || problem.CodeOf(err) != c.code {
					t.Fatalf("err %v, want %v (%s)", err, c.sentinel, c.code)
				}
				if got := pointersOf(t, err); !slices.Equal(got, c.pointers) {
					t.Fatalf("pointers %v, want %v", got, c.pointers)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(final, c.final) || changed != c.changed {
				t.Fatalf("final %v changed %v, want %v %v", final, changed, c.final, c.changed)
			}
		})
	}
}

func grantableKeys() []string {
	var out []string
	for _, p := range serverKeys {
		if subuserGrantable[p] {
			out = append(out, string(p))
		}
	}
	slices.Reverse(out) // input order does not matter
	return out
}

func grantableInCatalogOrder() []permissions.Permission {
	var out []permissions.Permission
	for _, p := range serverKeys {
		if subuserGrantable[p] {
			out = append(out, p)
		}
	}
	return out
}

// No admin key and not the implicit key is ever grantable to subusers.
func TestGrantableToSubusers(t *testing.T) {
	for _, p := range permissions.All() {
		d, _ := permissions.Describe(p)
		want := d.Scope == permissions.ServerScope && p != permissions.ServerDetailsRead && slices.Contains(d.GrantableTo, permissions.Subuser)
		if GrantableToSubusers(p) != want || (strings.HasPrefix(string(p), "admin.") && GrantableToSubusers(p)) {
			t.Errorf("%s grantable %v", p, GrantableToSubusers(p))
		}
	}
	if len(grantableInCatalogOrder()) == 0 {
		t.Fatal("no grantable key")
	}
}

// decodeLists splits fuzz bytes into a held set, a stored list and a
// requested list: 0xff separates the parts, 0xfe the entries; an entry is
// either a catalog index (one byte < len(catalog)) or raw text.
func decodeLists(data []byte) (held map[permissions.Permission]bool, stored, requested []string) {
	catalog := permissions.All()
	parts := [3][]string{}
	for i, part := range splitBytes(data, 0xff) {
		if i > 2 {
			break
		}
		for _, e := range splitBytes(part, 0xfe) {
			if len(e) == 1 && int(e[0]) < len(catalog) {
				parts[i] = append(parts[i], string(catalog[e[0]]))
			} else {
				parts[i] = append(parts[i], string(e))
			}
		}
	}
	held = map[permissions.Permission]bool{}
	for _, k := range parts[0] {
		held[permissions.Permission(k)] = true
	}
	return held, parts[1], parts[2]
}

func splitBytes(b []byte, sep byte) [][]byte {
	var out [][]byte
	start := 0
	for i, c := range b {
		if c == sep {
			out = append(out, b[start:i])
			start = i + 1
		}
	}
	return append(out, b[start:])
}

// checkGrantInvariant is the D16 property: an accepted change yields a set
// of grantable keys without duplicates (at most MaxSubuserPermissions),
// every added and every removed key is held by the actor, and changed is
// exact. A refusal is one of the two sentinels with at least one pointer.
func checkGrantInvariant(t *testing.T, held map[permissions.Permission]bool, stored, requested []string) {
	t.Helper()
	final, changed, err := CheckGrant(held, stored, requested)
	if err != nil {
		var p *problem.Error
		if !errors.As(err, &p) || len(p.Fields) == 0 || (!errors.Is(err, ErrNotHeld) && !errors.Is(err, ErrNotGrantable)) {
			t.Fatalf("refusal without sentinel or pointer: %v", err)
		}
		return
	}
	if len(final) > MaxSubuserPermissions || len(final) != len(requested) {
		t.Fatalf("final %v from requested %q", final, requested)
	}
	before := map[permissions.Permission]bool{}
	for _, k := range stored {
		if GrantableToSubusers(permissions.Permission(k)) {
			before[permissions.Permission(k)] = true
		}
	}
	after := map[permissions.Permission]bool{}
	for _, p := range final {
		if !GrantableToSubusers(p) || after[p] {
			t.Fatalf("accepted a non-grantable or duplicate key %q", p)
		}
		after[p] = true
	}
	diff := false
	for p := range after {
		if !before[p] {
			diff = true
			if !held[p] {
				t.Fatalf("accepted an added key %s the actor does not hold", p)
			}
		}
	}
	for p := range before {
		if !after[p] {
			diff = true
			if !held[p] {
				t.Fatalf("accepted the removal of %s the actor does not hold", p)
			}
		}
	}
	if diff != changed {
		t.Fatalf("changed %v, want %v", changed, diff)
	}
}

// SPEC-0005 AC-10: permission lists from arbitrary bytes never panic and
// every accepted change satisfies D16. Wired into `task attack` by
// TASK-0046 (D71); TestAttackSubuserPermissions runs the seed corpus under
// `go test -run Attack`.
// AC: SPEC-0005 AC-10
func FuzzSubuserPermissions(f *testing.F) {
	for _, seed := range subuserPermissionSeeds() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		held, stored, requested := decodeLists(data)
		checkGrantInvariant(t, held, stored, requested)
	})
}

func subuserPermissionSeeds() [][]byte {
	idx := func(p permissions.Permission) byte { return byte(slices.Index(permissions.All(), p)) } //nolint:gosec // the catalog has fewer than 255 keys
	cr, cc, ps := idx(permissions.ServerConsoleRead), idx(permissions.ServerConsoleCommand), idx(permissions.ServerPowerStart)
	adm, det := idx(permissions.AdminUsersRead), idx(permissions.ServerDetailsRead)
	return [][]byte{
		{},
		{cr, 0xff, 0xff, cr},
		{cr, 0xff, ps, 0xff, cr},       // removal of a non-held key
		{cr, 0xff, 0xff, cr, 0xfe, cc}, // addition of a non-held key
		{cr, 0xfe, cc, 0xff, cc, 0xff, cr, 0xfe, cr}, // duplicate
		{adm, 0xff, 0xff, adm},                       // admin key
		{det, 0xff, 0xff, det},                       // implicit key
		[]byte("server.console.read\xff\xffserver.console.read\xfeserver.x"),
		{0xff, 0xff, 0xfe, 0xfe},
	}
}

// Attack corpus (S-01, T-B14): the D16 property over the seed corpus and
// every single-key change between two catalog keys, with and without the
// actor holding them.
func TestAttackSubuserPermissions(t *testing.T) {
	for _, seed := range subuserPermissionSeeds() {
		held, stored, requested := decodeLists(seed)
		checkGrantInvariant(t, held, stored, requested)
	}
	all := permissions.All()
	for _, a := range all {
		for _, b := range all {
			for _, h := range []map[permissions.Permission]bool{heldSet(), heldSet(a), heldSet(b), heldSet(a, b)} {
				checkGrantInvariant(t, h, []string{string(a)}, []string{string(b)})
				checkGrantInvariant(t, h, nil, []string{string(a), string(b)})
				checkGrantInvariant(t, h, []string{string(a), string(b)}, nil)
			}
		}
	}
}
