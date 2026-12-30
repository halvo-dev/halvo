package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/test/compat/record"
)

// realCompatNative reads what the compatible API refers to.
func realCompatNative(t *testing.T) compatNative {
	t.Helper()
	in := realInputs(t)
	entries, err := parseErrors(in.errors)
	if err != nil {
		t.Fatal(err)
	}
	codes := keySet(entries, func(e errorEntry) string { return e.Code })
	permissions, err := parsePermissions(in.permissions)
	if err != nil {
		t.Fatal(err)
	}
	document, err := loadOpenAPI([]byte(contractText(t, "contracts/openapi/panel.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	operations, err := validateOperations(document, codes, keySet(permissions, func(p permissionEntry) string { return p.Key }))
	if err != nil {
		t.Fatal(err)
	}
	daemon, err := loadDaemonContract(in.daemonOpenAPI, entries, codes)
	if err != nil {
		t.Fatal(err)
	}
	activity, err := parseActivityCatalog(in.activity)
	if err != nil {
		t.Fatal(err)
	}
	return compatNative{entries, permissions, operations, daemon, activity.Events}
}

// changedCompat parses the contract after one text of one file changed.
func changedCompat(t *testing.T, native compatNative, file, old, changed string) error {
	t.Helper()
	readers := map[string]*strings.Reader{}
	for _, name := range []string{compatRoutes, compatErrors, compatPermissions, compatActivity, compatOpenAPI} {
		text := contractText(t, name)
		if name == file {
			if !strings.Contains(text, old) {
				t.Fatalf("%s has no %q", file, old)
			}
			text = strings.Replace(text, old, changed, 1)
		}
		readers[name] = strings.NewReader(text)
	}
	_, err := parseCompat(compatInputs{
		routes: readers[compatRoutes], errors: readers[compatErrors], permissions: readers[compatPermissions],
		activity: readers[compatActivity], openAPI: readers[compatOpenAPI],
	}, native)
	return err
}

// Task: TASK-0526 AC-01, AC-04, AC-05. The generator refuses a contract with a
// gap or an unknown name instead of generating less.
func TestCompatContractRefusesGaps(t *testing.T) {
	native := realCompatNative(t)
	for name, test := range map[string]struct{ file, old, changed, want string }{
		"error code without a row":      {compatErrors, "native: [backup_locked]", "native: [backup_limit_reached]", "has two rows"},
		"error code left out":           {compatErrors, "native: [egg_in_use]", "native: [egg_in_use, no_such_code]", "unknown error code"},
		"mapped route without contract": {compatOpenAPI, "x-halvo-route: C03", "x-halvo-route: C99", "C03 is mapped, but it has no operation"},
		"operation of a refused route":  {compatOpenAPI, "x-halvo-route: C03", "x-halvo-route: C04", "C03 is mapped, but it has no operation"},
		"other path":                    {compatRoutes, "path: /api/client/permissions\n", "path: /api/client/permission\n", "route C02 is GET /api/client/permission in the inventory"},
		"unknown native operation":      {compatRoutes, "native: [getAccount]", "native: [getAccounts]", "unknown native operation"},
		"unknown permission":            {compatRoutes, "permissions: [admin.roles.read]", "permissions: [admin.roles.see]", "unknown permission"},
		"permission of the other API":   {compatRoutes, "permissions: [admin.roles.read]", "permissions: [server.files.read]", "unknown permission"},
		"route without its permission":  {compatRoutes, "permissions: [admin.roles.read]", "permissions: []", "no permission although"},
		"weaker permission":             {compatRoutes, "permissions: [admin.roles.read]", "permissions: [admin.nodes.read]", "permission_note"},
		"duplicate route":               {compatRoutes, "- id: C02", "- id: C01", "duplicate route"},
		"mapping without a native part": {compatRoutes, "    native: [getAccount]\n", "", "native mapping"},
		"unknown mapping":               {compatRoutes, "mapping: mapped_with_difference", "mapping: almost", "invalid mapping"},
		"unknown key":                   {compatRoutes, "    task: TASK-0530\n", "    task: TASK-0530\n    extra: 1\n", "extra"},
		"unknown answer":                {compatOpenAPI, "#/components/schemas/ApplicationNestItem'", "#/components/schemas/ApplicationNestThing'", `unknown schema "ApplicationNestThing"`},
		"unknown schema":                {compatOpenAPI, "meta: {$ref: '#/components/schemas/ErrorMeta'", "meta: {$ref: '#/components/schemas/ErrorMetas'", `unknown schema "ErrorMetas"`},
		"open object":                   {compatOpenAPI, "    ErrorMeta:\n      type: object\n      additionalProperties: false", "    ErrorMeta:\n      type: object\n      additionalProperties: true", "closed object"},
		"unknown keyword":               {compatOpenAPI, "privileged: {type: boolean}", "privileged: {type: boolean, x-halvo-other: true}", "unknown keyword"},
		"unknown include permission":    {compatOpenAPI, "x-halvo-permission: admin.nodes.read", "x-halvo-permission: admin.nodes.see", "unknown permission"},
		"subuser name used twice":       {compatPermissions, "{name: start, native: server.power.start}", "{name: start, native: server.power.stop}", "listed twice"},
		"subuser name for an admin key": {compatPermissions, "{name: start, native: server.power.start}", "{name: start, native: admin.nodes.read}", "invalid permission"},
		"role verb outside of write":    {compatPermissions, "create: [admin.servers.create]", "create: [admin.nodes.manage]", "not part of write"},
		"role name used twice":          {compatPermissions, "{name: import egg, native", "{name: create egg, native", "listed twice"},
		"role name for a server key":    {compatPermissions, "{name: import egg, native: admin.eggs.manage}", "{name: import egg, native: server.power.start}", "does not exist for roles"},
		"daemon permission left out":    {compatRoutes, "permissions: [server.files.delete]", "permissions: [server.files.read]", "daemon operation deleteEntries asks for server.files.delete"},
		"one of two daemon permissions": {compatRoutes, "permissions: [server.files.archive, server.files.read_content]", "permissions: [server.files.archive]", "createArchive asks for server.files.read_content"},
		"native operation of a session": {compatRoutes, "native: [listNodes]", "native: [deleteNode]", "deleteNode (auth_trust) is closed to this kind of key"},
		"operation of the other key":    {compatRoutes, "native: [listRoles]", "native: [listServers]", "listServers (client) is closed to this kind of key"},
		"closed read without a reason":  {compatRoutes, "    closed_note: every client reads its own account first; the answer has only the account of the key's user and no factor, session or key\n", "", "getAccount (account_read) is closed"},
		"reason without a closed read":  {compatRoutes, "    native: [listServers]\n", "    native: [listServers]\n    closed_note: why not\n", "no native operation is closed"},
		"other closed read":             {compatRoutes, "native: [listAccountActivity]", "native: [listAccountSessions]", "listAccountSessions (account_read) is closed"},
		"relationship without a rule":   {compatOpenAPI, "          x-halvo-permission: server.databases.view_password\n", "", "names its permission or its condition"},
		"relationship of the other API": {compatOpenAPI, "x-halvo-permission: server.subusers.read", "x-halvo-permission: admin.users.read", "include subusers of ClientServer asks for admin.users.read"},
		"relationship not in the list":  {compatRoutes, "      - {permission: server.subusers.read, when: include=subusers}\n", "", "conditional_permissions has"},
		"masked by the other API":       {compatOpenAPI, "x-halvo-masked: server.startup.read", "x-halvo-masked: admin.servers.read", "is masked by admin.servers.read"},
		"masked by nothing known":       {compatOpenAPI, "x-halvo-masked: server.startup.read", "x-halvo-masked: sometimes", "unknown permission"},
		"mask in a request":             {compatOpenAPI, "endpoint: {type: string, maxLength: 191, format: uri, x-halvo-secret: true}", "endpoint: {type: string, maxLength: 191, format: uri, x-halvo-secret: true, x-halvo-masked: always}", "an answer is masked, a request keeps"},
		"readable value that keeps":     {compatOpenAPI, "format: uri, x-halvo-secret: true, x-halvo-keep-masked: true}", "format: uri, x-halvo-keep-masked: true}", "in a request a secret one"},
		"shared code without a cause":   {compatErrors, "    condition: subuser_exists\n", "", "conflict has many causes"},
		"resource gives more":           {compatPermissions, "    needs: [admin.servers.read]\n", "", "needs a name and permissions"},
		"resource needs something else": {compatPermissions, "    needs: [admin.servers.read]\n", "    needs: [admin.nodes.read]\n", "implies"},
		"role name without its others":  {compatPermissions, "{name: view database, native: admin.servers.read, with: [viewList server, view server]}", "{name: view database, native: admin.servers.read, with: [view server]}", "with must be the names of admin.servers.read"},
		"unknown event":                 {compatActivity, "'auth:login'", "'auth:log-in'", "invalid or duplicate event"},
		"ambiguous event":               {compatActivity, "upstream: 'auth:success'", "upstream: 'auth:logout'", "also a native event"},
	} {
		t.Run(name, func(t *testing.T) {
			err := changedCompat(t, native, test.file, test.old, test.changed)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want an error with %q", err, test.want)
			}
		})
	}
	t.Run("new native code", func(t *testing.T) {
		more := native
		more.errors = append(slices.Clone(native.errors), errorEntry{Code: "brand_new", Status: 409})
		if err := changedCompat(t, more, compatRoutes, "", ""); err == nil || !strings.Contains(err.Error(), `error code "brand_new" has no row`) {
			t.Error(err)
		}
	})
	t.Run("two texts for a fault", func(t *testing.T) {
		text := contractText(t, compatErrors)
		i := strings.LastIndex(text, "while processing this request, please try again.")
		changed := text[:i] + "while processing the query, please try again." + text[i+len("while processing this request, please try again."):]
		if err := changedCompat(t, native, compatErrors, text, changed); err == nil || !strings.Contains(err.Error(), "every 500 of a dialect") {
			t.Error(err)
		}
	})
}

// Task: TASK-0526. The files are data of a contributor: size and depth are
// bounded before anything is built from them.
func TestCompatContractIsBounded(t *testing.T) {
	native := realCompatNative(t)
	deep := "{type: array, items: {type: array, items: {type: array, items: {type: array, items: {type: array, items: {type: array, items: {type: string}}}}}}}"
	for name, test := range map[string]struct{ file, old, changed, want string }{
		"size of the inventory": {compatRoutes, "routes:\n", "#" + strings.Repeat("x", maxCatalogBytes) + "\nroutes:\n", "exceeds"},
		"size of the contract":  {compatOpenAPI, "openapi:", "#" + strings.Repeat("x", maxCatalogBytes) + "\nopenapi:", "exceeds"},
		"depth of a type":       {compatOpenAPI, "privileged: {type: boolean}", "privileged: " + deep, "too deep"},
		"aliases":               {compatRoutes, "permissions: []", "permissions: &a []", "alias"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := changedCompat(t, native, test.file, test.old, test.changed); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want an error with %q", err, test.want)
			}
		})
	}
}

// compatStatusChanges are the routes that the recordings and the review moved;
// the inventory of the recorder has the first plan.
var compatStatusChanges = map[string]struct{ from, to, why string }{
	"C02": {compatMapped, compatDifference, "the descriptions are from Halvo"},
	"C22": {compatMapped, compatDifference, "an offline server is always an error"},
	"C29": {compatMapped, compatDifference, "a missing file is not an internal class"},
	"C42": {compatMapped, compatDifference, "a schedule without month is refused in both dialects"},
	"C44": {compatMapped, compatDifference, "a schedule without month is refused in both dialects"},
	"A15": {compatDifference, compatNotApplicable, "the native operation is closed to every key"},
	"A35": {compatMapped, compatDifference, "the refusal has a JSON body"},
	"A69": {compatMapped, compatDifference, "the last egg of a mount stays"},
	"A70": {compatMapped, compatDifference, "the last node of a mount stays"},
	"A87": {compatMapped, compatDifference, "the endpoint and the headers are masked"},
	"A90": {compatMapped, compatDifference, "the endpoint and the headers are masked"},
	"A92": {compatMapped, compatDifference, "the endpoint is masked"},
	"A93": {compatMapped, compatDifference, "the endpoint and the headers are masked"},
}

// Task: TASK-0526 AC-05. The inventory has every route of the upstream panels,
// and exactly the mapped ones are in the contract.
func TestCompatInventoryIsComplete(t *testing.T) {
	contract := realCompat(t)
	routes := map[string]compatRoute{}
	for _, route := range contract.routes {
		routes[route.ID] = route
	}
	if len(routes) != len(record.Routes) {
		t.Errorf("%d routes, want %d", len(routes), len(record.Routes))
	}
	parameters := regexp.MustCompile(`\{[^}]*\}`)
	for _, want := range record.Routes {
		got, ok := routes[want.ID]
		if !ok {
			t.Errorf("route %s is missing", want.ID)
			continue
		}
		base := "/api/client"
		if want.ID[0] == 'A' {
			base = "/api/application"
		}
		path := strings.TrimSuffix(base+want.Path, "/")
		if got.Method != want.Method || parameters.ReplaceAllString(got.Path, "{}") != parameters.ReplaceAllString(path, "{}") {
			t.Errorf("route %s: %s %s, want %s %s", want.ID, got.Method, got.Path, want.Method, path)
		}
		if slices.Contains(got.Dialects, pterodactyl) != want.Dialects.Has(record.Pterodactyl) || slices.Contains(got.Dialects, pelican) != want.Dialects.Has(record.Pelican) {
			t.Errorf("route %s: dialects %v", want.ID, got.Dialects)
		}
		mapping := map[record.Status]string{record.Mapped: compatMapped, record.Difference: compatDifference, record.NotApplicable: compatNotApplicable}[want.Status]
		if change, changed := compatStatusChanges[want.ID]; changed {
			if mapping != change.from || got.Mapping != change.to {
				t.Errorf("route %s: %s is not a change of %s", want.ID, got.Mapping, mapping)
			}
		} else if got.Mapping != mapping {
			t.Errorf("route %s: %s, want %s", want.ID, got.Mapping, mapping)
		}
		if _, ok := contract.operations[want.ID]; ok != got.mapped() {
			t.Errorf("route %s: %s, in the contract: %v", want.ID, got.Mapping, ok)
		}
	}
}

// Task: TASK-0526 AC-01. The generated inventory is complete enough for the
// permission matrix of the lanes that implement the routes.
func TestCompatGeneratedRoutes(t *testing.T) {
	contract := realCompat(t)
	generated := compat.Routes()
	if len(generated) != len(contract.routes) {
		t.Fatalf("%d routes, want %d", len(generated), len(contract.routes))
	}
	for i, route := range contract.routes {
		got := generated[i]
		if got.ID != route.ID || got.Method != route.Method || got.Path != route.Path || string(got.Mapping) != route.Mapping || string(got.Refusal) != route.Answer {
			t.Errorf("route %s: %+v", route.ID, got)
		}
		for _, dialect := range compatDialects {
			bit := map[string]compat.Dialect{pterodactyl: compat.Pterodactyl, pelican: compat.Pelican}[dialect]
			if got.Dialects.Has(bit) != slices.Contains(route.Dialects, dialect) {
				t.Errorf("route %s: dialects %v", route.ID, got.Dialects)
			}
		}
		if !route.mapped() {
			continue
		}
		var permissions []string
		for _, permission := range got.Permissions {
			permissions = append(permissions, string(permission))
		}
		op := contract.operations[route.ID]
		if !slices.Equal(permissions, *route.Permissions) || len(got.Conditional) != len(route.Conditional) || got.Status != op.Status {
			t.Errorf("route %s: %v %v %d", route.ID, permissions, got.Conditional, got.Status)
		}
		// S-01: a route without a permission is only about the caller.
		if len(permissions)+len(got.Conditional) == 0 && (route.ID[0] == 'A' || strings.Contains(route.Path, "{")) {
			t.Errorf("route %s %s needs no permission", route.ID, route.Path)
		}
		if (got.Request != nil) != (op.Request != "") || (got.Response != nil) != (op.Response != "") || (len(got.Fields) > 0) != (op.Request != "") {
			t.Errorf("route %s: request %T, answer %T, %d fields", route.ID, got.Request, got.Response, len(got.Fields))
		}
		for _, field := range got.Fields {
			if field.Kind == "" || field.Dialects == 0 || !got.Dialects.Has(field.Dialects) || !field.Dialects.Has(field.Required) {
				t.Errorf("route %s: field %+v", route.ID, field)
			}
		}
	}
}

// Task: TASK-0526 AC-02. The same contract gives the same files, and they are
// the committed ones.
func TestCompatGenerationIsDeterministic(t *testing.T) {
	renderers := map[string]func(compatContract) ([]byte, error){
		"compat.go": func(compatContract) ([]byte, error) { return renderCompatRuntime() },
		"types.go":  renderCompatTypes, "routes.go": renderCompatRoutes, "errors.go": renderCompatErrors,
		"permissions.go": renderCompatPermissions, "activity.go": renderCompatActivity,
	}
	for range 2 {
		contract := realCompat(t)
		for name, render := range renderers {
			got, err := render(contract)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if string(got) != contractText(t, "gen/compat/"+name) {
				t.Errorf("gen/compat/%s is not what the contract gives; run task gen", name)
			}
		}
	}
}

// Task: TASK-0526 AC-04. Every native code has an answer in both dialects, and
// the row with the most context wins.
func TestCompatErrorLookup(t *testing.T) {
	lookup := func(d compat.Dialect, code apierrors.Code, condition compat.Condition, route string, values compat.ErrorValues) compat.Answer {
		t.Helper()
		answer, err := compat.AnswerTo(d, code, condition, route, values)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	for _, code := range apierrors.All() {
		for _, dialect := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
			answer := lookup(dialect, code, "", "", compat.ErrorValues{})
			if answer.Status < 400 || answer.Code == "" || answer.Detail == "" || answer.Detail == "." {
				t.Errorf("%s %s: %+v", dialect, code, answer)
			}
		}
	}
	placeholder := regexp.MustCompile(`\{[a-z]+\}`)
	all := compat.ErrorValues{Allowed: "a", IP: "b", Limit: "c", Method: "d", Methods: "e", Names: "f", Route: "g", Seconds: "h"}
	for _, row := range compat.ErrorRows() {
		routes := row.Routes
		if len(routes) == 0 {
			routes = []string{""}
		}
		for _, code := range row.Native {
			for _, route := range routes {
				for dialect, want := range map[compat.Dialect]compat.Answer{compat.Pterodactyl: row.Pterodactyl, compat.Pelican: row.Pelican} {
					got := lookup(dialect, code, row.Condition, route, all)
					if got.Status != want.Status || got.Code != want.Code || want.Detail != "" && !compatDetailPattern(want.Detail).MatchString(got.Detail) {
						t.Errorf("row %s: %s on %q gives %+v", row.ID, code, route, got)
					}
					// Without the values the answer has a text without a gap.
					got = lookup(dialect, code, row.Condition, route, compat.ErrorValues{})
					if got.Detail == "" || got.Detail == "." || strings.Contains(got.Detail, "{") || strings.Contains(want.Detail, "{") && got.Detail == placeholder.ReplaceAllString(want.Detail, "") {
						t.Errorf("row %s: %s on %q without values gives %+v", row.ID, code, route, got)
					}
				}
			}
		}
	}
	for _, test := range []struct {
		code      apierrors.Code
		condition compat.Condition
		route     string
		status    int
		want      string
	}{
		{apierrors.Conflict, "", "C10", 409, "ConflictHttpException"},
		// The owner changed at the same time: not a subuser that exists.
		{apierrors.Conflict, "", "C56", 409, "ConflictHttpException"},
		{apierrors.Conflict, compat.ConditionSubuserExists, "C56", 400, "ServerSubuserExistsException"},
		{apierrors.ValidationFailed, compat.ConditionSubuserIsOwner, "C56", 400, "UserIsServerOwnerException"},
		{apierrors.ValidationFailed, compat.ConditionSubuserIsOwner, "C10", 422, "ValidationException"},
		// Another fault of the address, and an address that is not one.
		{apierrors.ValidationFailed, "", "C56", 422, "ValidationException"},
		{apierrors.Forbidden, compat.ConditionVariableNotEditable, "C69", 400, "BadRequestHttpException"},
		{apierrors.Forbidden, "", "C69", 403, "AccessDeniedHttpException"},
		{apierrors.ValidationFailed, "", "C69", 422, "ValidationException"},
		{apierrors.ApiKeyNotAllowed, "", "A15", 403, "AccessDeniedHttpException"},
		{apierrors.Conflict, "", "A23", 409, "ConflictHttpException"},
		{apierrors.Conflict, "", "C54", 409, "ConflictHttpException"},
		{apierrors.Forbidden, compat.ConditionUnlimitedNotHeld, "A30", 403, "AccessDeniedHttpException"},
		{"no_such_code", "", "", 500, "HttpException"},
	} {
		if got := lookup(compat.Pterodactyl, test.code, test.condition, test.route, all); got.Code != test.want || got.Status != test.status {
			t.Errorf("%+v: %+v", test, got)
		}
	}
	// A 403 for a limit of 0 names the cause; the one for the route does not.
	unlimited := lookup(compat.Pelican, apierrors.Forbidden, compat.ConditionUnlimitedNotHeld, "A28", compat.ErrorValues{})
	if !strings.Contains(unlimited.Detail, "limit of 0") || !strings.Contains(unlimited.Detail, "a server that has it") || lookup(compat.Pelican, apierrors.Forbidden, "", "A28", compat.ErrorValues{}).Detail == unlimited.Detail {
		t.Errorf("%+v", unlimited)
	}
	// The rate limit of the key is not the backup throttle, also on its route.
	throttle := compat.ErrorValues{Limit: "2", Seconds: "600"}
	if got := lookup(compat.Pterodactyl, apierrors.RateLimited, compat.ConditionBackupThrottled, "C61", throttle); got.Detail != "Only 2 backups may be generated within a 600 second span of time." {
		t.Errorf("%+v", got)
	}
	if got := lookup(compat.Pterodactyl, apierrors.RateLimited, "", "C61", throttle); got.Detail != "Too Many Attempts." {
		t.Errorf("%+v", got)
	}
	// A row whose value is missing is passed over for the next one.
	if got := lookup(compat.Pterodactyl, apierrors.RateLimited, compat.ConditionBackupThrottled, "C61", compat.ErrorValues{Limit: "2"}); got.Detail != "Too Many Attempts." {
		t.Errorf("%+v", got)
	}
	// A value never becomes a placeholder.
	if got := lookup(compat.Pterodactyl, apierrors.RateLimited, compat.ConditionBackupThrottled, "C61", compat.ErrorValues{Limit: "{seconds}", Seconds: "3"}); got.Detail != "Only {seconds} backups may be generated within a 3 second span of time." {
		t.Errorf("%+v", got)
	}
	for _, dialect := range []compat.Dialect{0, compat.Both, 7} {
		if answer, err := compat.AnswerTo(dialect, apierrors.NotFound, "", "", compat.ErrorValues{}); err == nil || answer != (compat.Answer{}) {
			t.Errorf("dialect %d has an answer: %+v", dialect, answer)
		}
	}
}

// Task: TASK-0526. What the recordings do not have: the encoder keeps the two
// shapes apart and never lets a secret out by accident.
func TestCompatEncode(t *testing.T) {
	database := compat.DatabasePassword{Password: compat.NewSecret("s3cret<&>")}
	for _, text := range []string{fmt.Sprint(database), fmt.Sprintf("%+v %#v %x", database, database, database), fmt.Sprintf("%d", &database.Password)} {
		if strings.Contains(text, "s3cret") || strings.Contains(text, "733363726574") {
			t.Errorf("the secret is readable: %s", text)
		}
	}
	if plain, err := json.Marshal(database.Password); err != nil || string(plain) != `"[redacted]"` {
		t.Errorf("%s %v", plain, err)
	}
	encoded := func(d compat.Dialect, v any) string {
		t.Helper()
		out, err := compat.Encode(d, v)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if got := encoded(compat.Pelican, database); got != `{"password":"s3cret<&>"}` {
		t.Error(got)
	}
	egg := compat.ApplicationEggRelationships{Config: true, Nest: compat.Withheld[compat.ApplicationNestItem]()}
	if got := encoded(compat.Pterodactyl, egg); got != `{"nest":{"object":"null_resource","attributes":null},"config":{"object":"null_resource","attributes":null}}` {
		t.Error(got)
	}
	if got := encoded(compat.Pelican, egg); got != `{}` {
		t.Error(got)
	}
	config := compat.EggConfig{}
	if got := encoded(compat.Pterodactyl, config); !strings.Contains(got, `"files":{},"startup":{}`) || !strings.Contains(got, `"logs":[]`) || !strings.Contains(got, `"file_denylist":[]`) {
		t.Error(got)
	}
	if got := encoded(compat.Pelican, config); !strings.Contains(got, `"files":[]`) {
		t.Error(got)
	}
	if got := encoded(compat.Pelican, compat.EmptyArray{}); got != `[]` {
		t.Error(got)
	}
	for _, v := range []any{nil, struct{ Name string }{"x"}} {
		if out, err := compat.Encode(compat.Pelican, v); err == nil {
			t.Errorf("%v was written as %s", v, out)
		}
	}
	if _, err := compat.Encode(compat.Both, config); err == nil {
		t.Error("an answer was written for two dialects")
	}
}

// Task: TASK-0526. A request tells an absent field from null.
func TestCompatRequestFields(t *testing.T) {
	var request compat.UserRequest
	if err := json.Unmarshal([]byte(`{"email":"a@example.com","password":null}`), &request); err != nil {
		t.Fatal(err)
	}
	if email, ok := request.Email.Get(); !ok || email != "a@example.com" || !request.Password.Set || !request.Password.Null || request.Username.Set {
		t.Errorf("%+v", request)
	}
	if err := json.Unmarshal([]byte(`{"password":["s3cret"]}`), &request); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("%v", err)
	}
}

// Task: TASK-0526 AC-01. Names lead to a native permission and back.
func TestCompatPermissionNames(t *testing.T) {
	var names, refused []string
	for _, permission := range compat.RolePermissions() {
		for _, native := range permission.Native {
			if d, ok := permissions.Describe(native); !ok || !slices.Contains(d.GrantableTo, permissions.AdminRole) {
				t.Errorf("%s: %s", permission.Name, native)
			}
		}
		names = append(names, permission.Name)
		if len(permission.Native) == 0 {
			refused = append(refused, permission.Name)
		}
		// The right to create a server is not the right to delete one.
		if permission.Name == "create server" && !slices.Equal(permission.Native, []permissions.Permission{permissions.AdminServersCreate}) ||
			permission.Name == "update server" && slices.Contains(permission.Native, permissions.AdminServersDelete) {
			t.Errorf("%s: %v", permission.Name, permission.Native)
		}
	}
	if want := []string{"delete panelLog", "viewList plugin", "create plugin", "update plugin", "delete plugin"}; !slices.Equal(refused, want) {
		t.Errorf("names without a native permission: %q", refused)
	}
	// The contract has exactly the names of the recorded role that has every
	// permission.
	data, err := os.ReadFile(compatFixtureRoot + "/pelican-1.0.0/A73/permissions.json")
	if err != nil {
		t.Fatal(err)
	}
	var role struct {
		Response struct {
			Body struct {
				Attributes struct {
					Relationships struct {
						Permissions struct {
							Data []struct {
								Attributes struct {
									Name string `json:"name"`
								} `json:"attributes"`
							} `json:"data"`
						} `json:"permissions"`
					} `json:"relationships"`
				} `json:"attributes"`
			} `json:"body"`
		} `json:"response"`
	}
	compatJSONValue(t, data, &role)
	var recorded []string
	for _, permission := range role.Response.Body.Attributes.Relationships.Permissions.Data {
		recorded = append(recorded, permission.Attributes.Name)
	}
	slices.Sort(names)
	slices.Sort(recorded)
	if !slices.Equal(names, recorded) {
		t.Errorf("names %q\nrecorded %q", names, recorded)
	}
	for _, event := range realCompat(t).activity {
		if got := compat.NativeActivity(compat.UpstreamActivity(activity.Name(event.Native))); string(got) != event.Native {
			t.Errorf("%s came back as %s", event.Native, got)
		}
	}
	if got := compat.UpstreamActivity("server:power.start"); got != "server:power.start" {
		t.Error(got)
	}
}
