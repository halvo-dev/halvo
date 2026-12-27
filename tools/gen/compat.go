package main

import (
	"cmp"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// The compatible API (SPEC-0016, TASK-0526): the inventory and the closed
// tables are catalogs, the requests and responses are an OpenAPI document of
// their own. All of it is validated against the native contracts and rendered
// into gen/compat.
const (
	compatDirectory   = "contracts/openapi/compat"
	compatRoutes      = compatDirectory + "/routes.yaml"
	compatErrors      = compatDirectory + "/errors.yaml"
	compatPermissions = compatDirectory + "/permissions.yaml"
	compatActivity    = compatDirectory + "/activity.yaml"
	compatOpenAPI     = compatDirectory + "/compat.yaml"
)

const (
	pterodactyl = "pterodactyl"
	pelican     = "pelican"

	compatMapped        = "mapped"
	compatDifference    = "mapped_with_difference"
	compatNotApplicable = "not_applicable"
)

// compatDialects is the order in which a list of dialects is written.
var compatDialects = []string{pterodactyl, pelican}

var (
	compatRoutePattern     = regexp.MustCompile(`^[AC][0-9]{2}$`)
	compatRowPattern       = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	compatClassPattern     = regexp.MustCompile(`^[A-Z][A-Za-z]{2,63}$`)
	compatRecordedPattern  = regexp.MustCompile(`^(E(-[a-z]+)+|[AC][0-9]{2}/[a-z0-9]+(-[a-z0-9]+)*)$`)
	compatFieldPattern     = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)
	compatPlaceholder      = regexp.MustCompile(`\{([^{}]*)\}`)
	compatPathParameter    = regexp.MustCompile(`\{([a-z][a-z0-9_]*)\}`)
	compatPathPattern      = regexp.MustCompile(`^/api/(client|application)(/([a-z0-9-]+|\{[a-z][a-z0-9_]*\}))*$`)
	compatTaskPattern      = regexp.MustCompile(`^TASK-[0-9]{4}$`)
	compatPermissionName   = regexp.MustCompile(`^[a-z][a-z_-]*$`)
	compatRoleNamePattern  = regexp.MustCompile(`^[a-z][a-zA-Z]* [a-z][a-zA-Z]*$`)
	compatEventPattern     = regexp.MustCompile(`^[a-z][a-z-]*:[a-z][a-z.-]*$`)
	compatPlaceholderNames = []string{"allowed", "ip", "limit", "method", "methods", "names", "route", "seconds"}
	compatMethods          = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
)

// compatInputs are the files of contracts/openapi/compat.
type compatInputs struct{ routes, errors, permissions, activity, openAPI io.Reader }

// compatNative is what the compatible API refers to in the native contracts.
type compatNative struct {
	errors      []errorEntry
	permissions []permissionEntry
	operations  []operation
	daemon      []dataOperation
	activity    []activityEntry
}

type compatContract struct {
	routes     []compatRoute
	errors     []compatErrorRow
	names      compatPermissionCatalog
	roles      []compatRolePermission
	activity   []compatEvent
	operations map[string]compatOperation // by route
	schemas    []compatSchema             // in document order
}

type compatRoute struct {
	ID             string              `yaml:"id"`
	Dialects       []string            `yaml:"dialects"`
	Method         string              `yaml:"method"`
	Path           string              `yaml:"path"`
	Mapping        string              `yaml:"mapping"`
	Native         []string            `yaml:"native"`
	Daemon         []string            `yaml:"daemon"`
	Service        string              `yaml:"service"`
	Permissions    *[]string           `yaml:"permissions"`
	Conditional    []compatConditional `yaml:"conditional_permissions"`
	PermissionNote string              `yaml:"permission_note"`
	ClosedNote     string              `yaml:"closed_note"`
	Answer         string              `yaml:"answer"`
	Note           string              `yaml:"note"`
	Task           string              `yaml:"task"`
}

type compatConditional struct {
	Permission string `yaml:"permission"`
	When       string `yaml:"when"`
}

type compatErrorRow struct {
	ID          string            `yaml:"id"`
	Native      []string          `yaml:"native"`
	Condition   string            `yaml:"condition"`
	Routes      []string          `yaml:"routes"`
	Both        *compatAnswer     `yaml:"both"`
	Pterodactyl *compatAnswer     `yaml:"pterodactyl"`
	Pelican     *compatAnswer     `yaml:"pelican"`
	Fields      map[string]string `yaml:"fields"`
	Recorded    []string          `yaml:"recorded"`
	Differs     string            `yaml:"differs"`
	Note        string            `yaml:"note"`
}

type compatAnswer struct {
	Status int    `yaml:"status"`
	Code   string `yaml:"code"`
	Detail string `yaml:"detail"`
}

type compatPermissionCatalog struct {
	Subusers  []compatPermissionGroup `yaml:"subuser_groups"`
	Resources []compatResource        `yaml:"resources"`
	Roles     []compatRoleName        `yaml:"role_permissions"`
}

type compatPermissionGroup struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Permissions []struct {
		Name     string   `yaml:"name"`
		Native   string   `yaml:"native"`
		Dialects []string `yaml:"dialects"`
	} `yaml:"permissions"`
}

type compatResource struct {
	Pterodactyl []string `yaml:"pterodactyl"`
	Pelican     string   `yaml:"pelican"`
	// Role is the model in the names of a role where it is not Pelican.
	Role  string   `yaml:"role"`
	Read  []string `yaml:"read"`
	Write []string `yaml:"write"`
	// Create and Delete are the part of Write that a role names on its own.
	Create []string `yaml:"create"`
	Delete []string `yaml:"delete"`
	// Needs are keys that Read and Write imply and the resource does not give.
	Needs []string `yaml:"needs"`
	Note  string   `yaml:"note"`
}

// compatRoleName is a name in a Pelican role that the matrix does not give.
type compatRoleName struct {
	Name   string `yaml:"name"`
	Native string `yaml:"native"`
	// With are the names whose key this one only refers to.
	With []string `yaml:"with"`
	Note string   `yaml:"note"`
}

type compatRolePermission struct {
	name   string
	native []string
	// with are the names that a request must have too, so that a role never
	// gets more than it asks for.
	with []string
	note string
}

// rolePermissions derives the names in a Pelican role: a verb and the model.
func (r compatResource) rolePermissions() []compatRolePermission {
	if r.Pelican == "" {
		return nil
	}
	create, remove, update := r.Write, r.Write, r.Write
	if r.Create != nil {
		create, remove = r.Create, r.Delete
		update = slices.DeleteFunc(slices.Clone(r.Write), func(key string) bool {
			return slices.Contains(create, key) || slices.Contains(remove, key)
		})
	}
	model := cmp.Or(r.Role, r.Pelican)
	var names []compatRolePermission
	if len(r.Read) > 0 {
		names = append(names, compatRolePermission{name: "viewList " + model, native: r.Read}, compatRolePermission{name: "view " + model, native: r.Read})
	}
	return append(names, compatRolePermission{name: "create " + model, native: create, note: r.Note},
		compatRolePermission{name: "update " + model, native: update, note: r.Note}, compatRolePermission{name: "delete " + model, native: remove, note: r.Note})
}

// roles lists every name a Pelican role can have. A name needs every other
// name of the keys that it leads to, also of the ones that these imply.
func (c compatPermissionCatalog) roles(native []permissionEntry) ([]compatRolePermission, error) {
	var names []compatRolePermission
	for _, resource := range c.Resources {
		names = append(names, resource.rolePermissions()...)
	}
	for _, name := range c.Roles {
		var native []string
		if name.Native != "" {
			native = []string{name.Native}
		}
		names = append(names, compatRolePermission{name.Name, native, name.With, name.Note})
	}
	keys := map[string][]string{} // the names that stand for a key
	for _, name := range names {
		if name.with != nil {
			continue
		}
		for _, key := range name.native {
			keys[key] = append(keys[key], name.name)
		}
	}
	for i, name := range names {
		if name.with != nil {
			for _, key := range name.native {
				if !slices.ContainsFunc(keys[key], func(other string) bool { return slices.Contains(name.with, other) }) || len(keys[key]) != len(name.with) {
					return nil, fmt.Errorf("role name %q: with must be the names of %s: %q", name.name, key, keys[key])
				}
			}
			continue
		}
		for _, key := range compatExpand(name.native, native) {
			if len(keys[key]) == 0 {
				return nil, fmt.Errorf("role name %q gives %s, which has no name", name.name, key)
			}
			for _, other := range keys[key] {
				if other != name.name && !slices.Contains(names[i].with, other) {
					names[i].with = append(names[i].with, other)
				}
			}
		}
	}
	return names, nil
}

// compatExpand returns the keys and everything they imply.
func compatExpand(keys []string, native []permissionEntry) []string {
	all := slices.Clone(keys)
	for i := 0; i < len(all); i++ {
		for _, entry := range native {
			if entry.Key != all[i] {
				continue
			}
			for _, implied := range entry.Implies {
				if !slices.Contains(all, implied) {
					all = append(all, implied)
				}
			}
		}
	}
	return all
}

type compatEvent struct {
	Native   string `yaml:"native"`
	Upstream string `yaml:"upstream"`
}

func parseCompat(in compatInputs, native compatNative) (compatContract, error) {
	var contract compatContract
	var err error
	if contract.routes, err = parseCompatRoutes(in.routes, native); err != nil {
		return contract, fmt.Errorf("%s: %w", compatRoutes, err)
	}
	if contract.errors, err = parseCompatErrors(in.errors, contract.routes, native); err != nil {
		return contract, fmt.Errorf("%s: %w", compatErrors, err)
	}
	if contract.names, err = parseCompatPermissions(in.permissions, native.permissions); err != nil {
		return contract, fmt.Errorf("%s: %w", compatPermissions, err)
	}
	if contract.activity, err = parseCompatActivity(in.activity, native.activity); err != nil {
		return contract, fmt.Errorf("%s: %w", compatActivity, err)
	}
	if contract.roles, err = contract.names.roles(native.permissions); err != nil {
		return contract, fmt.Errorf("%s: %w", compatPermissions, err)
	}
	keys := keySet(native.permissions, func(p permissionEntry) string { return p.Key })
	if contract.operations, contract.schemas, err = parseCompatOpenAPI(in.openAPI, contract.routes, keys); err != nil {
		return contract, fmt.Errorf("%s: %w", compatOpenAPI, err)
	}
	return contract, nil
}

func checkCompatDialects(dialects []string) error {
	if len(dialects) == 0 {
		return fmt.Errorf("no dialect")
	}
	last := -1
	for _, dialect := range dialects {
		i := slices.Index(compatDialects, dialect)
		if i <= last {
			return fmt.Errorf("dialects must be a subset of %v in this order", compatDialects)
		}
		last = i
	}
	return nil
}

func (r compatRoute) mapped() bool { return r.Mapping != compatNotApplicable }

func parseCompatRoutes(r io.Reader, native compatNative) ([]compatRoute, error) {
	var catalog struct {
		Routes []compatRoute `yaml:"routes"`
	}
	if err := decodeCatalog(r, &catalog); err != nil {
		return nil, err
	}
	if len(catalog.Routes) == 0 {
		return nil, fmt.Errorf("no routes")
	}
	seen := map[string]bool{}
	for _, route := range catalog.Routes {
		if !compatRoutePattern.MatchString(route.ID) || seen[route.ID] {
			return nil, fmt.Errorf("invalid or duplicate route %q", route.ID)
		}
		seen[route.ID] = true
		if err := checkCompatRoute(route, native); err != nil {
			return nil, fmt.Errorf("route %s: %w", route.ID, err)
		}
		for _, dialect := range route.Dialects {
			key := dialect + " " + route.Method + " " + compatPathParameter.ReplaceAllString(route.Path, "{}")
			if seen[key] {
				return nil, fmt.Errorf("route %s: %s is listed twice", route.ID, key)
			}
			seen[key] = true
		}
	}
	return catalog.Routes, nil
}

func checkCompatRoute(route compatRoute, native compatNative) error {
	if err := checkCompatDialects(route.Dialects); err != nil {
		return err
	}
	prefix := "/api/client"
	if route.ID[0] == 'A' {
		prefix = "/api/application"
	}
	if !slices.Contains(compatMethods, route.Method) || !compatPathPattern.MatchString(route.Path) || !strings.HasPrefix(route.Path, prefix) {
		return fmt.Errorf("invalid method or path %s %s", route.Method, route.Path)
	}
	if !compatTaskPattern.MatchString(route.Task) {
		return fmt.Errorf("invalid task %q", route.Task)
	}
	if !route.mapped() {
		if route.Answer != "api_key_not_allowed" && route.Answer != "not_implemented" {
			return fmt.Errorf("a route that is not applicable needs an answer")
		}
		if route.Note == "" || route.Native != nil || route.Daemon != nil || route.Service != "" || route.Permissions != nil || route.Conditional != nil || route.PermissionNote+route.ClosedNote != "" {
			return fmt.Errorf("a route that is not applicable has a note and no mapping")
		}
		return nil
	}
	if route.Mapping != compatMapped && route.Mapping != compatDifference {
		return fmt.Errorf("invalid mapping %q", route.Mapping)
	}
	if route.Answer != "" || route.Permissions == nil || len(route.Native)+len(route.Daemon) == 0 && route.Service == "" {
		return fmt.Errorf("a mapped route needs permissions and a native mapping, and has no answer")
	}
	if route.Mapping == compatDifference && route.Note == "" {
		return fmt.Errorf("a difference needs a note")
	}
	if err := checkCompatRouteOpen(route, native); err != nil {
		return err
	}
	return checkCompatRoutePermissions(route, native)
}

// compatOwnReads are the native operations that are closed to every key and that
// a route with a closed_note may read all the same. The other reads of an
// account show sessions, factors, keys or credentials.
var compatOwnReads = []string{"getAccount", "listAccountActivity"}

// checkCompatRouteOpen compares the route with the access class of the native
// operations behind it (S-01): the compatible API opens nothing that is closed
// to the kind of key it takes. closed_note is for the reads of the caller's own
// account in compatOwnReads and nothing else.
func checkCompatRouteOpen(route compatRoute, native compatNative) error {
	class := "client"
	if route.ID[0] == 'A' {
		class = "application"
	}
	closed := false
	for _, id := range route.Native {
		i := slices.IndexFunc(native.operations, func(o operation) bool { return o.ID == id })
		if i < 0 {
			return fmt.Errorf("unknown native operation %q", id)
		}
		op := native.operations[i]
		if op.Bearer && op.Access == class {
			continue
		}
		if class != "client" || !slices.Contains(compatOwnReads, id) || op.Access != "account_read" || op.Method != http.MethodGet || route.Method != http.MethodGet || route.ClosedNote == "" {
			return fmt.Errorf("native operation %s (%s) is closed to this kind of key", id, op.Access)
		}
		closed = true
	}
	if !closed && route.ClosedNote != "" {
		return fmt.Errorf("closed_note, but no native operation is closed")
	}
	return nil
}

// checkCompatRoutePermissions compares the route with the native operations
// behind it (S-01): a permission that a native operation asks for is one of
// the route, or permission_note says that it is not.
func checkCompatRoutePermissions(route compatRoute, native compatNative) error {
	scope := "server."
	if route.ID[0] == 'A' {
		scope = "admin."
	}
	known := keySet(native.permissions, func(p permissionEntry) string { return p.Key })
	permissions := slices.Clone(*route.Permissions)
	for _, conditional := range route.Conditional {
		if conditional.When == "" {
			return fmt.Errorf("a conditional permission needs its condition")
		}
		permissions = append(permissions, conditional.Permission)
	}
	for _, permission := range permissions {
		if !known[permission] || !strings.HasPrefix(permission, scope) {
			return fmt.Errorf("unknown permission %q", permission)
		}
	}
	covered, none := true, true
	for _, id := range route.Native {
		op := native.operations[slices.IndexFunc(native.operations, func(o operation) bool { return o.ID == id })]
		if op.Permission != "" && op.Permission != permissionNone {
			none = false
			covered = covered && slices.Contains(*route.Permissions, op.Permission)
		}
		if op.ByField == nil {
			continue
		}
		// Only what a field asks for may depend on a condition.
		for _, value := range op.ByField.Values {
			none = false
			covered = covered && slices.Contains(permissions, value.Permission)
		}
	}
	for _, id := range route.Daemon {
		i := slices.IndexFunc(native.daemon, func(o dataOperation) bool { return o.ID == id })
		if i < 0 {
			return fmt.Errorf("unknown daemon operation %q", id)
		}
		// The token for the daemon carries the permissions of the operation, so
		// there is no note: without one of them the daemon refuses the call.
		op := native.daemon[i]
		always, byParam := op.Perms, []string(nil)
		if op.ByParam != nil {
			for _, value := range op.ByParam.Values {
				byParam = append(byParam, value.Perms...)
			}
		} else if len(always) == 0 {
			always = []string{op.Scope}
		}
		for _, permission := range always {
			if !slices.Contains(*route.Permissions, "server."+permission) {
				return fmt.Errorf("daemon operation %s asks for server.%s", id, permission)
			}
		}
		for _, permission := range byParam {
			if !slices.Contains(permissions, "server."+permission) {
				return fmt.Errorf("daemon operation %s asks for server.%s", id, permission)
			}
		}
	}
	if len(permissions) == 0 && (!none || len(route.Native) == 0) {
		return fmt.Errorf("no permission although the native operation asks for one")
	}
	if covered == (route.PermissionNote != "") {
		return fmt.Errorf("permission_note must be present exactly when a native operation asks for a permission that the route does not list")
	}
	return nil
}

func (r compatErrorRow) answer(dialect string) compatAnswer {
	switch {
	case r.Both != nil:
		return *r.Both
	case dialect == pterodactyl:
		return *r.Pterodactyl
	}
	return *r.Pelican
}

func parseCompatErrors(r io.Reader, routes []compatRoute, native compatNative) ([]compatErrorRow, error) {
	var catalog struct {
		Errors []compatErrorRow `yaml:"errors"`
	}
	if err := decodeCatalog(r, &catalog); err != nil {
		return nil, err
	}
	status := map[string]int{}
	for _, entry := range native.errors {
		status[entry.Code] = entry.Status
	}
	seen := map[string]bool{}
	fault := map[string]compatAnswer{}
	for _, row := range catalog.Errors {
		if !compatRowPattern.MatchString(row.ID) || seen["row "+row.ID] {
			return nil, fmt.Errorf("invalid or duplicate row %q", row.ID)
		}
		seen["row "+row.ID] = true
		if err := checkCompatErrorRow(row, status, routes, native.operations); err != nil {
			return nil, fmt.Errorf("row %s: %w", row.ID, err)
		}
		contexts := row.Routes
		if len(contexts) == 0 {
			contexts = []string{""}
		}
		for _, code := range row.Native {
			for _, route := range contexts {
				key := code + " " + row.Condition + " " + route
				if row.Condition != "" {
					key = " " + row.Condition + " " + route
				}
				if seen[key] {
					return nil, fmt.Errorf("row %s: %s has two rows", row.ID, strings.TrimSpace(key))
				}
				seen[key] = true
			}
		}
		// A 500 names neither an internal class nor a cause: one answer for
		// each dialect.
		for _, dialect := range compatDialects {
			answer := row.answer(dialect)
			if answer.Status != http.StatusInternalServerError {
				continue
			}
			if first, ok := fault[dialect]; ok && first != answer || answer.Detail == "" {
				return nil, fmt.Errorf("row %s: every 500 of a dialect has the same code and text", row.ID)
			}
			fault[dialect] = answer
		}
	}
	for _, entry := range native.errors {
		if !seen[entry.Code+"  "] {
			return nil, fmt.Errorf("error code %q has no row", entry.Code)
		}
	}
	return catalog.Errors, nil
}

// compatSharedCodes are the native codes behind which there are many faults.
var compatSharedCodes = []string{"bad_request", "conflict", "forbidden", "not_found", "rate_limited", "validation_failed"}

func checkCompatErrorRow(row compatErrorRow, status map[string]int, routes []compatRoute, operations []operation) error {
	if row.Both == nil && (row.Pterodactyl == nil || row.Pelican == nil) || row.Both != nil && (row.Pterodactyl != nil || row.Pelican != nil) {
		return fmt.Errorf("needs both, or pterodactyl and pelican")
	}
	if len(row.Native) == 0 || row.Condition != "" && len(row.Native) != 1 {
		return fmt.Errorf("needs a native code, and exactly one with a condition")
	}
	if row.Condition == "" && len(row.Routes) > 0 && slices.ContainsFunc(row.Native, func(code string) bool { return slices.Contains(compatSharedCodes, code) }) {
		return fmt.Errorf("%s has many causes: a row for a route needs a condition", row.Native[0])
	}
	if row.Condition != "" && !segmentPattern.MatchString(row.Condition) {
		return fmt.Errorf("invalid condition %q", row.Condition)
	}
	for _, code := range row.Native {
		if _, ok := status[code]; !ok {
			return fmt.Errorf("unknown error code %q", code)
		}
	}
	for _, dialect := range compatDialects {
		answer := row.answer(dialect)
		if answer.Status < 400 || answer.Status > 599 || http.StatusText(answer.Status) == "" || !compatClassPattern.MatchString(answer.Code) {
			return fmt.Errorf("invalid status %d or code %q", answer.Status, answer.Code)
		}
		if answer.Detail == "" && row.Condition != "" {
			return fmt.Errorf("a condition needs a text")
		}
		for _, match := range compatPlaceholder.FindAllStringSubmatch(answer.Detail, -1) {
			if !slices.Contains(compatPlaceholderNames, match[1]) {
				return fmt.Errorf("unknown placeholder %q", match[0])
			}
		}
	}
	for code, field := range row.Fields {
		if !slices.Contains(row.Native, code) || status[code] != http.StatusUnprocessableEntity || !compatFieldPattern.MatchString(field) {
			return fmt.Errorf("invalid field %q of %q", field, code)
		}
	}
	if row.Differs != "" && len(row.Recorded) == 0 {
		return fmt.Errorf("differs needs a recording")
	}
	for _, recorded := range row.Recorded {
		if !compatRecordedPattern.MatchString(recorded) {
			return fmt.Errorf("invalid recording %q", recorded)
		}
	}
	for _, id := range row.Routes {
		i := slices.IndexFunc(routes, func(r compatRoute) bool { return r.ID == id })
		if i < 0 || !routes[i].mapped() {
			return fmt.Errorf("route %q is not mapped", id)
		}
		// Without a condition the native operation itself answers the code.
		if row.Condition == "" && len(routes[i].Native) > 0 && !slices.ContainsFunc(operations, func(o operation) bool {
			return slices.Contains(routes[i].Native, o.ID) && slices.Contains(o.Errors, row.Native[0])
		}) {
			return fmt.Errorf("no native operation of route %s answers %s", id, row.Native[0])
		}
	}
	return nil
}

func parseCompatPermissions(r io.Reader, native []permissionEntry) (compatPermissionCatalog, error) {
	var catalog compatPermissionCatalog
	if err := decodeCatalog(r, &catalog); err != nil {
		return catalog, err
	}
	if len(catalog.Subusers) == 0 || len(catalog.Resources) == 0 {
		return catalog, fmt.Errorf("subuser_groups or resources are empty")
	}
	grantable := func(key, target string) bool {
		return slices.ContainsFunc(native, func(p permissionEntry) bool { return p.Key == key && slices.Contains(p.GrantableTo, target) })
	}
	seen := map[string]bool{}
	once := func(key string) error {
		if seen[key] {
			return fmt.Errorf("%s is listed twice", key)
		}
		seen[key] = true
		return nil
	}
	for i, group := range catalog.Subusers {
		if !compatPermissionName.MatchString(group.Name) || group.Description == "" || len(group.Permissions) == 0 {
			return catalog, fmt.Errorf("invalid group %q", group.Name)
		}
		if err := once("group " + group.Name); err != nil {
			return catalog, err
		}
		for j, permission := range group.Permissions {
			name := group.Name + "." + permission.Name
			if !compatPermissionName.MatchString(permission.Name) || permission.Native != "" && !grantable(permission.Native, "subuser") {
				return catalog, fmt.Errorf("invalid permission %q for %q", name, permission.Native)
			}
			if permission.Dialects == nil {
				catalog.Subusers[i].Permissions[j].Dialects = compatDialects
			} else if err := checkCompatDialects(permission.Dialects); err != nil {
				return catalog, fmt.Errorf("permission %q: %w", name, err)
			}
			for _, dialect := range catalog.Subusers[i].Permissions[j].Dialects {
				if err := once(dialect + " " + name); err != nil {
					return catalog, err
				}
				if permission.Native == "" {
					continue
				}
				if err := once(dialect + " " + permission.Native); err != nil {
					return catalog, err
				}
			}
		}
	}
	for _, resource := range catalog.Resources {
		if resource.Pelican == "" && len(resource.Pterodactyl) == 0 || len(resource.Read) == 0 && len(resource.Needs) == 0 || len(resource.Write) == 0 {
			return catalog, fmt.Errorf("a resource needs a name and permissions")
		}
		names := []string{"resource of pelican " + resource.Pelican}
		for _, name := range resource.Pterodactyl {
			names = append(names, "resource of pterodactyl "+name)
		}
		for _, name := range names {
			if strings.HasSuffix(name, " ") {
				continue
			}
			if err := once(name); err != nil {
				return catalog, err
			}
		}
		if (resource.Create == nil) != (resource.Delete == nil) || resource.Create != nil && len(slices.Concat(resource.Create, resource.Delete)) >= len(resource.Write) {
			return catalog, fmt.Errorf("create and delete are given together and leave a permission for update")
		}
		for _, key := range slices.Concat(resource.Create, resource.Delete) {
			if !slices.Contains(resource.Write, key) {
				return catalog, fmt.Errorf("permission %q is not part of write", key)
			}
		}
		for _, key := range slices.Concat(resource.Read, resource.Write) {
			if !grantable(key, "api_key") || !strings.HasPrefix(key, "admin.") {
				return catalog, fmt.Errorf("permission %q does not exist for application keys", key)
			}
		}
	}
	for _, resource := range catalog.Resources {
		given := slices.Concat(resource.Read, resource.Write)
		implied := slices.DeleteFunc(compatExpand(given, native), func(key string) bool { return slices.Contains(given, key) })
		if !slices.Equal(implied, resource.Needs) {
			return catalog, fmt.Errorf("resource %s implies %q, but it needs %q", cmp.Or(resource.Pelican, strings.Join(resource.Pterodactyl, ", ")), implied, resource.Needs)
		}
	}
	roles, err := catalog.roles(native)
	if err != nil {
		return catalog, err
	}
	for _, role := range roles {
		if !compatRoleNamePattern.MatchString(role.name) {
			return catalog, fmt.Errorf("invalid name %q in a role", role.name)
		}
		if err := once("role permission " + role.name); err != nil {
			return catalog, err
		}
		for _, key := range role.native {
			if !grantable(key, "admin_role") || !strings.HasPrefix(key, "admin.") {
				return catalog, fmt.Errorf("permission %q does not exist for roles", key)
			}
		}
	}
	return catalog, nil
}

func parseCompatActivity(r io.Reader, native []activityEntry) ([]compatEvent, error) {
	var catalog struct {
		Events []compatEvent `yaml:"events"`
	}
	if err := decodeCatalog(r, &catalog); err != nil {
		return nil, err
	}
	names := keySet(native, func(e activityEntry) string { return e.Name })
	seen := map[string]bool{}
	for _, event := range catalog.Events {
		if !names[event.Native] || !compatEventPattern.MatchString(event.Upstream) || seen[event.Native] || seen[event.Upstream] {
			return nil, fmt.Errorf("invalid or duplicate event %q as %q", event.Native, event.Upstream)
		}
		// The name must lead back to one native event.
		if names[event.Upstream] {
			return nil, fmt.Errorf("%q is also a native event", event.Upstream)
		}
		seen[event.Native], seen[event.Upstream] = true, true
	}
	return catalog.Events, nil
}
