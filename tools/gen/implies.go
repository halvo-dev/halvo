package main

import (
	"fmt"
	"slices"
	"strings"
)

// SPEC-0010 § Permission implications (normative, D3, D30, D40): "write
// includes read" is an explicit table, never derived from key names. Every
// row maps an admin key to the keys it implies and states whether a
// node-restricted role can grant it on its nodes (D4, D27). Keys of later
// specs (SPEC-0011 D42, SPEC-0012 D47) are listed already; the catalog adds
// them with their own contract tasks. tools/gen/spec0010_test.go parses the
// spec table and compares it with this one row by row.
var normativeImplications = map[string]implicationRow{
	"admin.servers.create":        {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.servers.details":       {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.servers.resources":     {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.servers.startup":       {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.servers.allocations":   {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.servers.suspend":       {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.servers.delete":        {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.servers.reinstall":     {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.servers.unlimited":     {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.servers.databases":     {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.nodes.manage":          {implies: []string{"admin.nodes.read"}, nodeScoped: true},
	"admin.backups.manage":        {implies: []string{"admin.backups.read"}, nodeScoped: true},
	"admin.eggs.manage":           {implies: []string{"admin.eggs.read"}},
	"admin.users.manage":          {implies: []string{"admin.users.read"}},
	"admin.users.setup":           {implies: []string{"admin.users.read"}},
	"admin.roles.manage":          {implies: []string{"admin.roles.read"}},
	"admin.backup_targets.manage": {implies: []string{"admin.backup_targets.read"}},
	"admin.database_hosts.manage": {implies: []string{"admin.database_hosts.read"}},
	"admin.webhooks.manage":       {implies: []string{"admin.webhooks.read"}},
	"admin.api_keys.manage":       {implies: []string{"admin.api_keys.read"}},
	"admin.servers.transfer":      {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.mounts.manage":         {implies: []string{"admin.mounts.read"}},
	"admin.updates.manage":        {implies: []string{"admin.updates.read"}},
	"admin.settings.manage":       {implies: []string{"admin.settings.read"}},
	// The last row: keys without an implication. Every other *.read key
	// implies nothing and is node-scoped exactly when its pair is.
	"admin.activity.ips": {},
	"admin.audit.read":   {},
	"admin.health.read":  {},
	"admin.logs.read":    {},
}

// laterImplications are the rows later specs add to § Permission
// implications through their own decision rows (SPEC-0010 D30: "a key added
// later must appear in this table"). SPEC-0014 D66 (TASK-0128): the install
// log and the denylist bypass are node-scoped and imply admin.servers.read.
// normativeImplications stays SPEC-0010's table row by row.
var laterImplications = map[string]implicationRow{
	"admin.nodes.power":              {implies: []string{"admin.nodes.read"}, nodeScoped: true}, // SPEC-0014 D79.
	"admin.users.preferences":        {implies: []string{"admin.users.read"}},                   // SPEC-0014 D79.
	"admin.users.api_keys_read":      {implies: []string{"admin.users.read"}},                   // SPEC-0014 D79.
	"admin.users.api_keys_delete":    {implies: []string{"admin.users.read"}},                   // SPEC-0014 D79.
	"admin.users.ssh_keys_read":      {implies: []string{"admin.users.read"}},                   // SPEC-0014 D79.
	"admin.users.ssh_keys_delete":    {implies: []string{"admin.users.read"}},                   // SPEC-0014 D79.
	"admin.users.identity_unlink":    {implies: []string{"admin.users.read"}},                   // SPEC-0014 D79.
	"admin.users.password_reset":     {implies: []string{"admin.users.read"}},                   // SPEC-0014 D79.
	"admin.users.servers_suspension": {implies: []string{"admin.users.read"}},                   // SPEC-0014 D79.
	"admin.servers.install_log":      {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.servers.files":            {implies: []string{"admin.servers.read"}, nodeScoped: true},
	"admin.users.export":             {}, // TASK-0491: users are node-independent, and export implies no other grants.
}

// implicationRowFor returns the row of key in SPEC-0010's table or in a
// later spec's rows.
func implicationRowFor(key string) (implicationRow, bool) {
	if row, ok := normativeImplications[key]; ok {
		return row, true
	}
	row, ok := laterImplications[key]
	return row, ok
}

type implicationRow struct {
	implies    []string
	nodeScoped bool
}

// maxImplications bounds the implies list of one key.
const maxImplications = 8

// checkImplicationGraph validates the structure of every implies list (any
// catalog, including the frozen baselines): known keys of the same scope,
// sorted, without duplicates or the key itself, grantable to at least the
// implying key's targets (expansion never yields a key its holder kind
// cannot hold), and no cycle. NodeScoped is an admin-scope property.
func checkImplicationGraph(entries []permissionEntry) error {
	byKey := map[string]permissionEntry{}
	for _, p := range entries {
		byKey[p.Key] = p
	}
	for _, p := range entries {
		if p.NodeScoped && p.Scope != "admin" {
			return fmt.Errorf("%s: node_scoped applies to admin permissions only", p.Key)
		}
		if len(p.Implies) > maxImplications {
			return fmt.Errorf("%s: more than %d implications", p.Key, maxImplications)
		}
		if !slices.IsSorted(p.Implies) {
			return fmt.Errorf("%s: implies must be sorted", p.Key)
		}
		for i, implied := range p.Implies {
			target, ok := byKey[implied]
			switch {
			case !ok:
				return fmt.Errorf("%s implies the unknown permission %q", p.Key, implied)
			case implied == p.Key:
				return fmt.Errorf("%s implies itself", p.Key)
			case i > 0 && p.Implies[i-1] == implied:
				return fmt.Errorf("%s implies %s twice", p.Key, implied)
			case target.Scope != p.Scope:
				return fmt.Errorf("%s implies %s across scopes (%s → %s)", p.Key, implied, p.Scope, target.Scope)
			}
			for _, grantee := range p.GrantableTo {
				if !slices.Contains(target.GrantableTo, grantee) {
					return fmt.Errorf("%s implies %s, which is not grantable to %s", p.Key, implied, grantee)
				}
			}
		}
	}
	// Depth-first search with three colors finds every cycle.
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	var visit func(key string, path []string) error
	visit = func(key string, path []string) error {
		switch color[key] {
		case grey:
			return fmt.Errorf("permission implications form a cycle: %s", strings.Join(append(path, key), " → "))
		case black:
			return nil
		}
		color[key] = grey
		for _, implied := range byKey[key].Implies {
			if err := visit(implied, append(path, key)); err != nil {
				return err
			}
		}
		color[key] = black
		return nil
	}
	for _, p := range entries {
		if err := visit(p.Key, nil); err != nil {
			return err
		}
	}
	return nil
}

// checkPermissionImplications enforces § Permission implications on the
// current catalog (D30): every admin key that is not a read key is a row of
// the table ("a key added later must appear in this table"), its implies and
// node_scoped equal the row exactly; a read key implies nothing and is
// node-scoped exactly when its manage pair or table row is; server keys
// imply nothing. The frozen baselines predate the table and are only
// checked structurally (checkImplicationGraph).
func checkPermissionImplications(entries []permissionEntry) error {
	byKey := map[string]permissionEntry{}
	for _, p := range entries {
		byKey[p.Key] = p
	}
	var problems []string
	for _, p := range entries {
		if p.Scope != "admin" {
			if len(p.Implies) > 0 {
				problems = append(problems, p.Key+": server permissions imply nothing (§ Permission implications lists admin keys only)")
			}
			continue
		}
		row, listed := implicationRowFor(p.Key)
		if !listed {
			if p.Action != "read" {
				problems = append(problems, p.Key+": an admin key that is not a read key must be a row of § Permission implications")
				continue
			}
			row = implicationRow{nodeScoped: readKeyNodeScoped(p.Key)}
		}
		if !slices.Equal(p.Implies, row.implies) {
			problems = append(problems, fmt.Sprintf("%s: implies %v, § Permission implications lists %v", p.Key, p.Implies, row.implies))
		}
		if p.NodeScoped != row.nodeScoped {
			problems = append(problems, fmt.Sprintf("%s: node_scoped %t, § Permission implications says %t", p.Key, p.NodeScoped, row.nodeScoped))
		}
	}
	// Every implied key is a read key; the table never chains writes.
	for _, p := range entries {
		for _, implied := range p.Implies {
			if byKey[implied].Action != "read" {
				problems = append(problems, fmt.Sprintf("%s implies %s, which is not a read key", p.Key, implied))
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("permission implications: %s", strings.Join(problems, "; "))
	}
	return nil
}

// readKeyNodeScoped is the table's "*.read as its pair": a read key is
// node-scoped when a node-scoped table row implies it.
func readKeyNodeScoped(key string) bool {
	for _, rows := range []map[string]implicationRow{normativeImplications, laterImplications} {
		for _, row := range rows {
			if row.nodeScoped && slices.Contains(row.implies, key) {
				return true
			}
		}
	}
	return false
}

// implicationFuncs are appended to gen/permissions/permissions.go: authz
// expands grants and application-key scopes with Expand (SPEC-0010 D3, D30).
const implicationFuncs = `
// Implied returns a fresh list of the keys a holder of key also holds
// directly (SPEC-0010 § Permission implications); unknown keys imply nothing.
func Implied(key Permission) []Permission {
	d, _ := Describe(key)
	return d.Implies
}

// Expand returns the sorted, duplicate-free closure of keys under the
// catalog implications (SPEC-0010 D3, D30). The catalog is acyclic
// (tools/gen), so the walk ends; unknown keys are kept as they are.
func Expand(keys ...Permission) []Permission {
	seen := map[Permission]bool{}
	var walk func(Permission)
	walk = func(key Permission) {
		if seen[key] {
			return
		}
		seen[key] = true
		for _, implied := range Implied(key) {
			walk(implied)
		}
	}
	for _, key := range keys {
		walk(key)
	}
	out := make([]Permission, 0, len(seen))
	for key := range seen {
		out = append(out, key)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
`
