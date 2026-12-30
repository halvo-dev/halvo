package main

import (
	"encoding/json"
	"io"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// additiveCheck validates a current contract text set and checks it against
// the committed M1 baseline.
func additiveCheck(t *testing.T, openAPI, errorsText, permissionsText string) error {
	t.Helper()
	base, err := loadBaseline(baselineInputs{
		openAPI:     strings.NewReader(contractText(t, baselineOpenAPI)),
		errors:      strings.NewReader(contractText(t, baselineErrors)),
		permissions: strings.NewReader(contractText(t, baselinePermissions)),
	})
	if err != nil {
		t.Fatal(err)
	}
	current, err := loadBaseline(baselineInputs{
		openAPI: strings.NewReader(openAPI), errors: strings.NewReader(errorsText), permissions: strings.NewReader(permissionsText),
	})
	if err != nil {
		t.Fatalf("fixture is not a valid contract: %v", err)
	}
	return checkAdditive(base, current)
}

// cut removes the text from start up to (not including) end.
func cut(t *testing.T, text, start, end string) string {
	t.Helper()
	i := strings.Index(text, start)
	j := strings.Index(text[i+1:], end)
	if i < 0 || j < 0 || strings.Count(text, start) != 1 {
		t.Fatalf("fixture anchors %q … %q not found", start, end)
	}
	return text[:i] + text[i+1+j:]
}

// TASK-0016 AC-6 (SPEC-0002 AC-45, D30): one broken fixture per kind of
// removal or narrowing; the M1 baseline itself and the current contract pass.
// AC: SPEC-0002 AC-45
func TestAdditivityRejects(t *testing.T) {
	openAPI := contractText(t, "contracts/openapi/panel.yaml")
	errorsText := contractText(t, "contracts/errors.yaml")
	permissionsText := contractText(t, "contracts/permissions.yaml")
	if err := additiveCheck(t, openAPI, errorsText, permissionsText); err != nil {
		t.Fatalf("the current contract is not additive: %v", err)
	}
	if err := additiveCheck(t, contractText(t, baselineOpenAPI), contractText(t, baselineErrors), contractText(t, baselinePermissions)); err != nil {
		t.Fatalf("the baseline is not additive to itself: %v", err)
	}
	notFoundEntry := "  - code: message_too_large\n    type: urn:halvo:problem:message_too_large\n    title: Message too large\n    status: 413\n"
	consoleCommand := "  - key: server.console.command\n    group: console\n    action: command\n    scope: server\n    description_en: Send console commands.\n    description_de: Konsolenbefehle senden.\n    grantable_to: [subuser, admin_role, api_key]\n"
	tests := []struct {
		name, openAPI, errors, permissions, want string
	}{
		{"removed path", cut(t, openAPI, "  /api/application/nodes/{node_id}/enrollment-token:\n", "  /api/application/servers:\n"), errorsText, permissionsText,
			"path /api/application/nodes/{node_id}/enrollment-token was removed"},
		{"removed operation", cut(t, openAPI, "    post:\n      operationId: createNode\n", "  /api/application/nodes/{node_id}:\n"), errorsText, permissionsText,
			"operation createNode (POST /api/application/nodes) was removed"},
		{"renamed operation", replaceOnce(t, openAPI, "operationId: getNode\n", "operationId: readNode\n"), errorsText, permissionsText,
			"operation getNode (GET /api/application/nodes/{node_id}) was renamed to readNode"},
		{"changed operation permission", inOperation(t, openAPI, "getNode", "x-halvo-permission: admin.nodes.read", "x-halvo-permission: admin.servers.read"), errorsText, permissionsText,
			"operation getNode changed its security or permission"},
		{"removed operation error code", inOperation(t, openAPI, "getNode", "mfa_required, not_found, rate_limited", "mfa_required, rate_limited"), errorsText, permissionsText,
			"operation getNode no longer lists the error code not_found"},
		{"removed parameter", inOperation(t, openAPI, "listNodes", "        - $ref: '#/components/parameters/Limit'\n", ""), errorsText, permissionsText,
			"parameter #/components/parameters/Limit was removed"},
		{"parameter became required", replaceOnce(t, openAPI, "      name: cursor\n      in: query\n      required: false\n      description: Opaque cursor from next_cursor of the previous page.\n", "      name: cursor\n      in: query\n      required: true\n      description: Opaque cursor from next_cursor of the previous page.\n"), errorsText, permissionsText,
			"components.parameters.Cursor became required"},
		{"removed response", inOperation(t, openAPI, "getNode", "        '200':\n          description: The node.\n", "        '203':\n          description: The node.\n"), errorsText, permissionsText,
			"response 200 was removed"},
		// Codex review of TASK-0016, finding 1: breaking changes to existing
		// operations whose components all stay in place.
		{"response schema replaced", inOperation(t, openAPI, "getNode", "$ref: '#/components/schemas/Node'", "$ref: '#/components/schemas/Server'"), errorsText, permissionsText,
			"GET /api/application/nodes/{node_id} response 200 application/json schema: reference #/components/schemas/Node was changed"},
		{"request schema replaced", inOperation(t, openAPI, "login", "$ref: '#/components/schemas/LoginRequest'", "$ref: '#/components/schemas/NodeCreateRequest'"), errorsText, permissionsText,
			"POST /api/client/auth/login request body application/json schema: reference #/components/schemas/LoginRequest was changed"},
		{"new required query parameter", inOperation(t, openAPI, "getNode", "      parameters:\n", "      parameters:\n        - name: mandatory\n          in: query\n          required: true\n          schema: {type: string}\n"), errorsText, permissionsText,
			"GET /api/application/nodes/{node_id}: a required parameter query:mandatory was added"},
		{"new required header parameter on a path item", replaceOnce(t, openAPI, "  /api/application/nodes/{node_id}:\n", "  /api/application/nodes/{node_id}:\n    parameters:\n      - name: X-Mandatory\n        in: header\n        required: true\n        schema: {type: string}\n"), errorsText, permissionsText,
			"GET /api/application/nodes/{node_id}: a required parameter header:X-Mandatory was added"},
		{"parameter reference replaced", inOperation(t, openAPI, "listNodes", "        - $ref: '#/components/parameters/Limit'\n", "        - name: limit\n          in: query\n          schema: {type: string}\n"), errorsText, permissionsText,
			"GET /api/application/nodes: parameter query:limit no longer refers to #/components/parameters/Limit"},
		{"removed media type", inOperation(t, openAPI, "getNode", "          content:\n            application/json:\n              schema:\n                $ref: '#/components/schemas/Node'\n", "          content:\n            text/plain:\n              schema:\n                $ref: '#/components/schemas/Node'\n"), errorsText, permissionsText,
			"response 200: media type application/json was removed"},
		{"removed response schema", inOperation(t, openAPI, "getNode", "              schema:\n                $ref: '#/components/schemas/Node'\n", "              example: {}\n"), errorsText, permissionsText,
			"response 200 application/json schema was removed"},
		{"inline response schema narrowed", replaceOnce(t, openAPI, "          content:\n            application/json:\n              schema:\n                $ref: '#/components/schemas/Health'\n", "          content:\n            application/json:\n              schema:\n                type: object\n"), errorsText, permissionsText,
			"GET /api/client/health response 200 application/json schema: reference #/components/schemas/Health was changed"},
		{"shared problem response replaced", inOperation(t, openAPI, "getNode", "        default:\n          $ref: '#/components/responses/Problem'\n", "        default:\n          description: Failed.\n"), errorsText, permissionsText,
			"response default: reference #/components/responses/Problem was changed"},
		{"component response content changed", replaceOnce(t, openAPI, "      content:\n        application/problem+json:\n          schema:\n            $ref: '#/components/schemas/Problem'\n  schemas:\n", "      content:\n        application/problem+json:\n          schema:\n            $ref: '#/components/schemas/FieldError'\n  schemas:\n"), errorsText, permissionsText,
			"components.responses.Problem application/problem+json schema: reference #/components/schemas/Problem was changed"},
		{"component response header removed", replaceOnce(t, openAPI, "      headers:\n        Retry-After:\n          $ref: '#/components/headers/RetryAfter'\n", ""), errorsText, permissionsText,
			"components.responses.Problem: header Retry-After was removed"},
		{"content added to a bodiless response", inOperation(t, openAPI, "logout", "          description: Logged out; the response clears the __Host-halvo_session cookie (see login).\n", "          description: Logged out; the response clears the __Host-halvo_session cookie (see login).\n          content:\n            application/json:\n              schema: {type: object}\n"), errorsText, permissionsText,
			"response 204: content was added"},
		{"removed property", replaceOnce(t, openAPI, "        daemon_version:\n          $ref: '#/components/schemas/NullableString'\n", ""), errorsText, permissionsText,
			"components.schemas.Node.properties.daemon_version was removed"},
		{"renamed property", replaceOnce(t, openAPI, "        socket_url:\n          description: <node public_url>/api/servers/{server_id}/console", "        socket:\n          description: <node public_url>/api/servers/{server_id}/console"), errorsText, permissionsText,
			"components.schemas.ConsoleToken.properties.socket_url was removed"},
		{"removed required entry", replaceOnce(t, openAPI, "required: [token, expires_at, socket_url]", "required: [token, expires_at]"), errorsText, permissionsText,
			"components.schemas.ConsoleToken: required entry socket_url was removed"},
		{"property became required", replaceOnce(t, openAPI, "required: [name, egg, limits]", "required: [name, egg, limits, owner_id]"), errorsText, permissionsText,
			"components.schemas.ServerCreateRequest: property owner_id became required"},
		{"new property is required", replaceOnce(t, openAPI, "required: [name, egg, limits]", "required: [name, egg, limits, egg_id]"), errorsText, permissionsText,
			"components.schemas.ServerCreateRequest: property egg_id became required"},
		{"removed enum value", replaceOnce(t, openAPI, "enum: [pending_enrollment, online, offline]", "enum: [pending_enrollment, online]"), errorsText, permissionsText,
			"components.schemas.Node.properties.status: enum value offline was removed"},
		{"removed M1 egg value", replaceOnce(t, openAPI, "enum: [halvo-test-server, egg_id]", "enum: [egg_id]"), errorsText, permissionsText,
			"components.schemas.Egg: enum value halvo-test-server was removed"},
		{"removed problem status", replaceOnce(t, openAPI, "enum: [400, 401, 403, 404, 409, 412, 413,", "enum: [400, 401, 403, 404, 409, 412,"), errorsText, permissionsText,
			"components.schemas.Problem.properties.status: enum value 413 was removed"},
		{"changed type", replaceOnce(t, openAPI, "    NodeID:\n      type: string\n", "    NodeID:\n      type: integer\n"), errorsText, permissionsText,
			"components.schemas.NodeID: type was changed"},
		{"changed reference", replaceOnce(t, openAPI, "        owner_id:\n          $ref: '#/components/schemas/UserID'\n        egg:", "        owner_id:\n          $ref: '#/components/schemas/NodeID'\n        egg:"), errorsText, permissionsText,
			"components.schemas.Server.properties.owner_id: reference #/components/schemas/UserID was changed"},
		{"renamed schema", replaceOnce(t, strings.ReplaceAll(openAPI, "ConsoleToken'", "ConsoleTokenV2'"), "    ConsoleToken:\n", "    ConsoleTokenV2:\n"), errorsText, permissionsText,
			"components.schemas.ConsoleToken was removed"},
		{"removed error code", openAPI, strings.Replace(errorsText, notFoundEntry, "", 1), permissionsText,
			"error code message_too_large was removed"},
		{"changed error status", openAPI, replaceOnce(t, errorsText, "    title: Message too large\n    status: 413\n", "    title: Message too large\n    status: 400\n"), permissionsText,
			"error code message_too_large changed"},
		{"removed permission", cut(t, openAPI, "  /api/client/servers/{server_id}/command:\n", "  /api/client/servers/{server_id}/console-log-token:\n"), errorsText, strings.Replace(permissionsText, consoleCommand, "", 1),
			"permission server.console.command was removed"},
		{"changed permission", openAPI, errorsText, replaceOnce(t, permissionsText, "description_en: Send console commands.", "description_en: Run commands."),
			"permission server.console.command changed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := additiveCheck(t, tt.openAPI, tt.errors, tt.permissions)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

// The two settings that nothing ever read are the only ones the contract may
// lose. Any other key, and any other change of the two schemas, is refused.
//
// Task: TASK-0734 AC-01
func TestOnlyTheTwoDaemonTimeoutsMayGo(t *testing.T) {
	if want := []string{"daemon.connect_timeout", "daemon.request_timeout"}; !slices.Equal(removedSettings, want) || len(settingRemovals) != 2*len(want) {
		t.Fatalf("the allowed removals are %q (%d differences), want %q", removedSettings, len(settingRemovals), want)
	}
	const property, value = "components.schemas.SettingsUpdate.properties.values.properties.", "components.schemas.PublicSetting.properties.key: enum value "
	for problem, allowed := range map[string]bool{
		property + "daemon.connect_timeout was removed":  true,
		value + "daemon.request_timeout was removed":     true,
		property + "app.name was removed":                false,
		value + "app.name was removed":                   false,
		property + "daemon.connect_timeout became const": false,
	} {
		if settingRemovals[problem] != allowed {
			t.Errorf("%q is allowed: %v, want %v", problem, !allowed, allowed)
		}
	}
	text := func(path string) string { return contractText(t, path) }
	load := func(openAPI, errorsText, permissionsText string) *contractState {
		t.Helper()
		state, err := loadBaseline(baselineInputs{openAPI: strings.NewReader(openAPI), errors: strings.NewReader(errorsText), permissions: strings.NewReader(permissionsText)})
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	const dir = "tools/gen/breaking-spec0013/"
	base := load(text(dir+"openapi/panel.yaml"), text(dir+"errors.yaml"), text(dir+"permissions.yaml"))
	openAPI, errorsText, permissionsText := text("contracts/openapi/panel.yaml"), text("contracts/errors.yaml"), text("contracts/permissions.yaml")
	if err := checkAdditive(base, load(openAPI, errorsText, permissionsText)); err != nil {
		t.Fatalf("the contract without the two keys: %v", err)
	}
	i := strings.Index(openAPI, "    SettingsUpdate:\n")
	if i < 0 {
		t.Fatal("no schema SettingsUpdate")
	}
	other := openAPI[:i] + strings.Replace(openAPI[i:], "            app.name:", "            app.other_name:", 1)
	if err := checkAdditive(base, load(other, errorsText, permissionsText)); err == nil || !strings.Contains(err.Error(), property+"app.name was removed") {
		t.Errorf("a third key was removed: %v", err)
	}
}

// Of a permission in the baseline only the German description may change, and
// it may not go away. Every other field is changed once, also one that a later
// catalog adds to the entry.
//
// Task: TASK-0608
func TestPermissionExtendsOnlyByGermanDescription(t *testing.T) {
	base := permissionEntry{
		Key: "server.console.command", Group: "console", Action: "command", Scope: "server",
		DescriptionEN: "Send console commands.", DescriptionDE: "Konsolenbefehle senden.",
		GrantableTo: []string{"subuser"}, Implies: []string{"server.console.read"}, NodeScoped: true,
	}
	if !permissionExtends(base, base) {
		t.Fatal("an unchanged permission was refused")
	}
	fields := reflect.TypeFor[permissionEntry]()
	for i := range fields.NumField() {
		now := base
		switch field := reflect.ValueOf(&now).Elem().Field(i); field.Kind() {
		case reflect.String:
			field.SetString("Changed.")
		case reflect.Bool:
			field.SetBool(!field.Bool())
		case reflect.Slice:
			field.Set(reflect.ValueOf([]string{"changed"}))
		default:
			t.Fatalf("no change for the field %s", fields.Field(i).Name)
		}
		name := fields.Field(i).Name
		if got, want := permissionExtends(base, now), name == "DescriptionDE"; got != want {
			t.Errorf("changed %s: accepted = %t, want %t", name, got, want)
		}
	}
	for _, german := range []string{"", " \t"} {
		now := base
		now.DescriptionDE = german
		if permissionExtends(base, now) {
			t.Errorf("accepted the German description %q", german)
		}
	}
}

// The comparisons with the frozen events let only the German description change.
//
// Task: TASK-0608
func TestFrozenEventChangesOnlyItsGermanDescription(t *testing.T) {
	base := activityEntry{
		Name: "server:backup.start", DescriptionEN: "Backup start.", DescriptionDE: "Sicherung: Starten.",
	}
	same := func(now activityEntry) bool {
		a, _ := json.Marshal(base)
		b, _ := json.Marshal(withGermanDescription(now, base))
		return string(a) == string(b)
	}
	for name, tt := range map[string]struct {
		change func(*activityEntry)
		want   bool
	}{
		"other German words":  {func(e *activityEntry) { e.DescriptionDE = "Backup: Starten." }, true},
		"no German":           {func(e *activityEntry) { e.DescriptionDE = "" }, false},
		"blank German":        {func(e *activityEntry) { e.DescriptionDE = " " }, false},
		"other English words": {func(e *activityEntry) { e.DescriptionEN = "Backup started." }, false},
		"other name":          {func(e *activityEntry) { e.Name = "server:backup.begin" }, false},
		"other scope":         {func(e *activityEntry) { e.Scope = "admin" }, false},
		"other subjects":      {func(e *activityEntry) { e.Subjects = []string{"server"} }, false},
		"other property":      {func(e *activityEntry) { e.Properties = map[string]activityProperty{"name": {Type: "string"}} }, false},
		"webhook":             {func(e *activityEntry) { e.Webhook = true }, false},
		"mail":                {func(e *activityEntry) { e.Mail = new(string) }, false},
		"allowed for a node":  {func(e *activityEntry) { e.NodeAllowed = true }, false},
		"test only":           {func(e *activityEntry) { e.TestOnly = new(bool) }, false},
		"other sender":        {func(e *activityEntry) { e.EmittedBy = "daemon" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			now := base
			tt.change(&now)
			if got := same(now); got != tt.want {
				t.Errorf("same = %t, want %t", got, tt.want)
			}
		})
	}
}

// The real generation path runs the check: writeCatalogs refuses a contract
// that removes something of the baseline and publishes nothing.
func TestAdditivityGatesGeneration(t *testing.T) {
	inputs := realInputs(t)
	inputs.openAPI = strings.NewReader(replaceOnce(t, contractText(t, "contracts/openapi/panel.yaml"), "enum: [pending_enrollment, online, offline]", "enum: [pending_enrollment, online]"))
	root := outputFixture(t)
	err := regenerate(root, func(stage *os.Root) error { return writeCatalogs(stage, inputs) })
	if err == nil || !strings.Contains(err.Error(), "not additive") {
		t.Fatalf("error = %v", err)
	}
	assertPreviousOutput(t, root)
}

// The panel contract has a limit of its own, 2 MiB, on every read of the
// generation; the other contracts keep the 1 MiB of a catalog.
//
// Task: TASK-0514
func TestPanelContractSizeBoundary(t *testing.T) {
	const limit = 2 << 20
	pad := func(text string, size int) io.Reader {
		return strings.NewReader(text + "#" + strings.Repeat("x", size-len(text)-2) + "\n")
	}
	generate := func(change func(*contractInputs)) error {
		inputs := realInputs(t)
		change(&inputs)
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		for _, output := range ownedOutputs {
			if err := root.MkdirAll(path.Dir(strings.TrimPrefix(output.staged(), stageName+"/")), 0o750); err != nil {
				t.Fatal(err)
			}
		}
		return writeCatalogs(root, inputs)
	}
	panel, baseline, daemon := contractText(t, "contracts/openapi/panel.yaml"), contractText(t, baselineOpenAPI), daemonContractText(t)
	if err := generate(func(in *contractInputs) { in.openAPI = pad(panel, limit) }); err != nil {
		t.Errorf("a panel contract of 2 MiB is refused: %v", err)
	}
	for name, tt := range map[string]struct {
		change func(*contractInputs)
		want   string
	}{
		"panel contract":  {func(in *contractInputs) { in.openAPI = pad(panel, limit+1) }, "exceeds 2097152 bytes"},
		"panel baseline":  {func(in *contractInputs) { in.baseline.openAPI = pad(baseline, limit+1) }, "exceeds 2097152 bytes"},
		"daemon contract": {func(in *contractInputs) { in.daemonOpenAPI = pad(daemon, 1<<20+1) }, "exceeds 1048576 bytes"},
	} {
		if err := generate(tt.change); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s one byte over its limit: error = %v, want %q", name, err, tt.want)
		}
	}
}
