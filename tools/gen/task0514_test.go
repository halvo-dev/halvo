package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/gen/settings"
)

var task0514ErrorStatuses = map[apierrors.Code]int{"avatar_invalid": 422}

// task0514SettingCount are app.avatars.* and auth.recaptcha.* (SPEC-0009
// D101, D102).
const task0514SettingCount = 4

// task0514Operations pins each operation; Errors are the codes beyond those
// its access class implies and task0512CommonErrors.
var task0514Operations = []spec0011Operation{
	{ID: "deleteAccountAvatar", Method: "DELETE", Path: "/api/client/account/avatar", Authenticated: true, Class: "avatar", Status: 204, Errors: []apierrors.Code{"cross_origin_rejected", "validation_failed"}},
	{ID: "deleteAdminUserAvatar", Method: "DELETE", Path: "/api/application/users/{user_id}/avatar", Authenticated: true, Permission: "admin.users.manage", Class: "application", Status: 204, Errors: []apierrors.Code{"cross_origin_rejected", "not_found", "target_not_dominated"}},
	{ID: "getAvatar", Method: "GET", Path: "/api/client/avatars/{avatar_id}", Authenticated: true, Class: "avatar", Status: 200, Errors: []apierrors.Code{"not_found"}},
	{ID: "uploadAccountAvatar", Method: "PUT", Path: "/api/client/account/avatar", Authenticated: true, Class: "avatar", Status: 200, Response: "AccountAvatar", Errors: []apierrors.Code{"avatar_invalid", "cross_origin_rejected", "integration_disabled", "validation_failed"}},
}

// task0514Kinds are the provider kinds of SPEC-0009 D99.
var task0514Kinds = []string{"facebook", "x", "bitbucket"}

const task0514AccessClass = "  - class: avatar\n"

// withoutTask0514AccessClass drops the avatar class (SPEC-0009 D102) and the
// later note on the own names, so that the earlier "access matrix unchanged"
// tests keep pinning every other byte.
func withoutTask0514AccessClass(t *testing.T, text string) string {
	t.Helper()
	text = withoutTask0639AccessNote(t, text)
	before, rest, ok := strings.Cut(text, task0514AccessClass)
	_, after, next := strings.Cut(rest, "  - class: ")
	if !ok || !next {
		t.Fatal("the avatar class is missing or the last one")
	}
	return before + "  - class: " + after
}

// withoutTask0514Value drops the one value added to a frozen setting.
func withoutTask0514Value(e settingEntry) settingEntry {
	if e.Key == "auth.captcha" {
		e.Values = slices.DeleteFunc(slices.Clone(e.Values), func(value string) bool { return value == "recaptcha" })
	}
	return e
}

// withoutTask0514Kinds drops the provider kinds added to frozen events.
func withoutTask0514Kinds(e activityEntry) activityEntry {
	field, ok := map[string]string{"account:identity.link": "kind", "account:identity.unlink": "kind", "admin:identity-provider.create": "kind", "auth:sudo": "method"}[e.Name]
	if !ok {
		return e
	}
	e.Properties = maps.Clone(e.Properties)
	property := e.Properties[field]
	property.Values = slices.DeleteFunc(slices.Clone(property.Values), func(value string) bool { return slices.Contains(task0514Kinds, value) })
	e.Properties[field] = property
	return e
}

// Task: TASK-0514 AC-01 AC-04
func TestTASK0514Enums(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	property := func(schema, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), field)
	}
	settingsValues := lookup(property("SettingsUpdate", "values"), "properties")
	setting := func(key string) *yaml.Node { return lookup(lookup(settingsValues, key), "oneOf").Content[0] }
	for name, node := range map[string]*yaml.Node{
		"oidc discord github steam facebook x bitbucket":                           lookup(schemas, "IdentityProviderKind"),
		"password passkey oidc discord github steam recovery facebook x bitbucket": lookup(schemas, "LoginMethod"),
		"pow turnstile recaptcha":                                                  property("CaptchaSolution", "kind"),
		"off pow turnstile recaptcha":                                              property("CaptchaChallenge", "kind"),
		"off pow turnstile recaptcha ":                                             setting("auth.captcha"),
		"initials gravatar uiavatars":                                              setting("app.avatars.provider"),
	} {
		if got := strings.Join(names(lookup(node, "enum")), " "); got != strings.TrimSpace(name) {
			t.Errorf("enum %q, want %q", got, name)
		}
	}
	// The kind of a linked identity and of a provider are the same enum.
	for _, schema := range []string{"Identity", "IdentityProvider", "IdentityProviderCreate"} {
		requireTask0509Value(t, property(schema, "kind"), "$ref", componentPrefix+"IdentityProviderKind")
	}
	// Every activity list of provider kinds has the three new ones at its end.
	lists := 0
	for _, name := range activity.All() {
		d, _ := activity.Describe(name)
		for field, p := range d.Properties {
			if !slices.Contains(p.Values, "steam") {
				continue
			}
			lists++
			if len(p.Values) < 3 || !slices.Equal(p.Values[len(p.Values)-3:], task0514Kinds) {
				t.Errorf("%s.%s = %v", name, field, p.Values)
			}
		}
	}
	if lists != 5 {
		t.Errorf("%d activity lists of provider kinds, want 5", lists)
	}
}

// SPEC-0009 D102, D104.
//
// Task: TASK-0514 AC-01 AC-04
func TestTASK0514AvatarShapes(t *testing.T) {
	document := loadPanel(t, "contracts/openapi/panel.yaml")
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	closedObject(t, schemas, "AccountAvatar", "avatar_url", "avatar_url")
	requireTask0509Value(t, lookup(lookup(lookup(schemas, "AccountAvatar"), "properties"), "avatar_url"), "$ref", componentPrefix+"AvatarUrl")

	const id = "avt_0123456789abcdefghjkmnpqrs"
	address := lookup(schemas, "AvatarUrl")
	if got := names(lookup(address, "type")); !slices.Equal(got, []string{"string", "null"}) {
		t.Errorf("AvatarUrl is %v", got)
	}
	parameter := lookup(lookup(lookup(document, "components"), "parameters"), "AvatarID")
	parameters := lookup(lookup(lookup(lookup(document, "paths"), "/api/client/avatars/{avatar_id}"), "get"), "parameters")
	if len(parameters.Content) != 2 {
		t.Fatalf("getAvatar has %d parameters, want 2", len(parameters.Content))
	}
	version := parameters.Content[1]
	requireTask0509Value(t, version, "name", "v")
	requireTask0509Value(t, version, "required", "false")
	for name, c := range map[string]struct {
		node             *yaml.Node
		accepted, refuse []string
	}{
		"AvatarUrl": {address, []string{"/api/client/avatars/" + id + "?v=0123abcd"}, []string{
			"", "/api/client/avatars/" + id, "https://gravatar.com/avatar/0", "//gravatar.com/avatar/0", "/api/client/avatars/usr_0123456789abcdefghjkmnpqrs?v=0123abcd",
			"/api/client/avatars/" + id + "?v=0123abcd&u=1", "/api/client/avatars/" + id + "Xv=0123abcd",
		}},
		"AvatarID": {lookup(parameter, "schema"), []string{id}, []string{"", "usr_0123456789abcdefghjkmnpqrs", id + "0", strings.ToUpper(id), id[:29] + "/"}},
		"v":        {lookup(version, "schema"), []string{"0123abcd"}, []string{"", "0123ABCD", "0123abc", "0123abcde"}},
	} {
		re, err := regexp.Compile(lookup(c.node, "pattern").Value)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range c.accepted {
			if !re.MatchString(value) {
				t.Errorf("%s refuses %q", name, value)
			}
		}
		for _, value := range c.refuse {
			if re.MatchString(value) {
				t.Errorf("%s accepts %q", name, value)
			}
		}
	}
	if limit := lookup(address, "maxLength"); limit == nil || limit.Value != "96" || len("/api/client/avatars/"+id+"?v=0123abcd") > 96 {
		t.Errorf("AvatarUrl maxLength = %v", limit)
	}

	// Exactly these models carry the address, optional, with one shape.
	carriers := map[string]string{"Account": "$ref", "AdminUser": "$ref", "UserDirectoryEntry": "$ref", "Subuser": "$ref", "ActivityActor": "allOf", "ServerActivityActor": "allOf"}
	optional := map[string][]string{}
	for i := 0; i < len(schemas.Content); i += 2 {
		schema := schemas.Content[i].Value
		field := lookup(lookup(schemas.Content[i+1], "properties"), "avatar_url")
		shape, wanted := carriers[schema]
		if schema == "AccountAvatar" {
			continue
		}
		if (field != nil) != wanted {
			t.Errorf("%s has avatar_url = %v, want %v", schema, field != nil, wanted)
			continue
		}
		if !wanted {
			continue
		}
		optional[schema] = []string{"avatar_url"}
		if shape == "allOf" {
			field = lookup(field, "allOf").Content[0]
		}
		requireTask0509Value(t, field, "$ref", componentPrefix+"AvatarUrl")
	}
	requireTask0511Optional(t, schemas, optional)

	upload := lookup(lookup(lookup(document, "paths"), "/api/client/account/avatar"), "put")
	body := lookup(lookup(lookup(lookup(upload, "requestBody"), "content"), "application/octet-stream"), "schema")
	requireTask0509Value(t, body, "maxLength", fmt.Sprint(1<<20))
	requireTask0509Value(t, body, "format", "binary")
	image := lookup(lookup(lookup(lookup(lookup(lookup(document, "paths"), "/api/client/avatars/{avatar_id}"), "get"), "responses"), "200"), "content")
	if got := mappingKeys(image); !slices.Equal(got, []string{"image/png"}) {
		t.Errorf("getAvatar answers %v", got)
	}
}

// The owner tasks implement these rules from the descriptions alone, and an
// operator reads there which data leaves the panel.
//
// Task: TASK-0514 AC-01 AC-04 AC-05
func TestTASK0514PanelRules(t *testing.T) {
	document := loadPanel(t, "contracts/openapi/panel.yaml")
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	operation := func(path, method string) *yaml.Node { return lookup(lookup(lookup(document, "paths"), path), method) }
	property := func(schema, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), field)
	}
	settingsValues := lookup(property("SettingsUpdate", "values"), "properties")
	for _, c := range []struct {
		name  string
		node  *yaml.Node
		wants []string
	}{
		{"IdentityProviderKind", lookup(schemas, "IdentityProviderKind"), []string{
			"facebook talks to www.facebook.com and graph.facebook.com, x to x.com and api.x.com, bitbucket to bitbucket.org and api.bitbucket.org",
			"Nothing contacts a provider before a user clicks its button", "refused with 422 validation_failed at /kind"}},
		{"IdentityProvider", lookup(schemas, "IdentityProvider"), []string{
			"discord, github, facebook, x and bitbucket refuse issuer, discovery_url, allowed_algs, azp_required, ca_pem and allow_private_network = true",
			"facebook and x also refuse link_by_email = true and create_users = true", "bitbucket allows both and uses only an address that is primary and confirmed there"}},
		{"createIdentityProvider", operation("/api/application/identity-providers", "post"), []string{
			"a panel without the implementation refuses them with 422 validation_failed at /kind and stores nothing"}},
		{"getCaptchaChallenge", operation("/api/client/auth/captcha", "get"), []string{
			"While it is selected, and only then, the login, password reset and account setup pages load Google's script",
			"sends Google its IP address and browser data", "the token and the secret key, never the visitor's address", "With off, pow or turnstile nothing contacts Google."}},
		{"CaptchaSolution", lookup(schemas, "CaptchaSolution"), []string{"because the service does not answer, is 422 captcha_failed"}},
		{"CaptchaSolution.token", property("CaptchaSolution", "token"), []string{"turnstile at most 2048 characters, recaptcha at most 4096"}},
		{"CaptchaChallenge.site_key", property("CaptchaChallenge", "site_key"), []string{"never the secret key"}},
		{"app.avatars.provider", lookup(settingsValues, "app.avatars.provider"), []string{
			"initials (the default) sends nothing anywhere", "the SHA-256 of the user's trimmed, lower-cased email address",
			"the two initials and a color derived from the user ID", "never the browser"}},
		{"app.avatars.upload", lookup(settingsValues, "app.avatars.upload"), []string{"Turning it off hides stored avatars without deleting them."}},
		{"updateSettings", operation("/api/application/settings", "patch"), []string{
			"refuses every value for them and the value recaptcha of auth.captcha with 422 validation_failed and saves nothing of the update; null, which clears a key, is accepted",
			"It reads a stored recaptcha as pow.",
			"while auth.recaptcha.site_key or auth.recaptcha.secret_key is empty is 422 integration_not_configured"}},
		{"getAvatar", operation("/api/client/avatars/{avatar_id}", "get"), []string{
			"the caller, members of a server the caller owns or is a subuser of, and everybody for admins with admin.users.read",
			"A membership shows no picture until that user has signed in after being added to the server: avatar_url is null and this operation answers 404, for the owner and the other subusers, with every provider, also for the initials of uiavatars.",
			"The user and admins with admin.users.read see it at once.",
			"Anyone else, an unknown ID and a user without a picture are the same 404 not_found",
			"the browser never contacts Gravatar or UI Avatars, and with initials nobody does", "Cache-Control private, max-age=86400"}},
		{"uploadAccountAvatar", operation("/api/client/account/avatar", "put"), []string{
			"403 integration_disabled while app.avatars.upload is off", "never from Content-Type or a file name",
			"PNG, JPEG, GIF (first frame) or WebP, at most 1 MiB; SVG and every other format are refused",
			"width, height (each 16–4096) and width × height ≤ 4194304 are checked before the same bytes are decoded (2 s CPU deadline, at most 2 concurrent decodes panel-wide)",
			"downscaled to fit 512 × 512 without cropping", "At most 30 uploads per user per 10 minutes", "is 422 avatar_invalid"}},
		{"deleteAdminUserAvatar", operation("/api/application/users/{user_id}/avatar", "delete"), []string{"403 target_not_dominated", "records nothing"}},
		{"getAvatar v", lookup(operation("/api/client/avatars/{avatar_id}", "get"), "parameters").Content[1], []string{
			"It is random or a counter and never derived from the email address, its hash or the picture's address at a third party."}},
		{"AvatarUrl", lookup(schemas, "AvatarUrl"), []string{"never an address of an outside service", "when the user has none or the caller may not see it", "never the user ID", "Absent before TASK-0548."}},
		{"Subuser.avatar_url", property("Subuser", "avatar_url"), []string{"null until that user has signed in after being added to the server, whatever the provider"}},
		{"AvatarID", lookup(lookup(lookup(document, "components"), "parameters"), "AvatarID"), []string{"not the user ID", "with or without an upload"}},
		{"ServerActivityActor.avatar_url", property("ServerActivityActor", "avatar_url"), []string{"the owner and of current subusers; null for everybody else",
			"for a subuser until that user has signed in after being added to the server, whatever the provider"}},
	} {
		description, _ := stringValue(lookup(c.node, "description"))
		for _, want := range c.wants {
			if !strings.Contains(description, want) {
				t.Errorf("%s does not say %q", c.name, want)
			}
		}
	}
	// Every place that takes a captcha names the new kind.
	required := 0
	for i := 0; i < len(schemas.Content); i += 2 {
		if captcha := lookup(lookup(schemas.Content[i+1], "properties"), "captcha"); captcha != nil && schemas.Content[i].Value != "TelemetryFeatures" {
			required++
			if description, _ := stringValue(lookup(captcha, "description")); !strings.Contains(description, "Required while auth.captcha is pow, turnstile or recaptcha") {
				t.Errorf("%s.captcha: %q", schemas.Content[i].Value, description)
			}
		}
	}
	if required != 3 {
		t.Errorf("%d bodies take a captcha, want 3", required)
	}
	requireTask0509Value(t, property("CaptchaSolution", "token"), "maxLength", "4096")
}

// Task: TASK-0514 AC-02 AC-04
func TestTASK0514OperationsAndCatalogs(t *testing.T) {
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, entry := range task0514Operations {
		op := lookup(lookup(paths, entry.Path), strings.ToLower(entry.Method))
		requireTask0509Value(t, op, "operationId", entry.ID)
		permission := string(entry.Permission)
		if permission == "" {
			permission = "none"
		}
		requireTask0509Value(t, op, "x-halvo-permission", permission)
		requireTask0509Value(t, op, "x-halvo-access", entry.Class)
		requireTask0509Value(t, op, "x-halvo-transfer", "allowed")
		security := lookup(op, "security")
		if keys := entry.Class == "application"; security == nil || lookup(security.Content[0], "session") == nil || (len(security.Content) == 2) != keys {
			t.Errorf("%s: API keys accepted must be %v", entry.ID, keys)
		}
		success := lookup(lookup(op, "responses"), fmt.Sprint(entry.Status))
		response, _ := stringValue(lookup(lookup(lookup(lookup(success, "content"), "application/json"), "schema"), "$ref"))
		if success == nil || strings.TrimPrefix(response, componentPrefix) != entry.Response {
			t.Errorf("%s: %d response = %q, want %q", entry.ID, entry.Status, response, entry.Response)
		}
		if description, _ := stringValue(lookup(op, "description")); !strings.Contains(description, "Until implemented, returns 501.") {
			t.Errorf("%s does not say that it is not implemented", entry.ID)
		}
		class, _ := permissions.OperationClass(entry.ID)
		want := slices.Concat(entry.Errors, task0512CommonErrors)
		if lookup(op, "parameters") != nil {
			want = append(want, apierrors.ValidationFailed)
		}
		for _, code := range accessImpliedErrors(spec0009AccessClass(class)) {
			want = append(want, apierrors.Code(code))
		}
		slices.Sort(want)
		want = slices.Compact(want)
		if codes, _ := apierrors.OperationErrors(entry.ID); !slices.Equal(codes, want) {
			t.Errorf("%s errors = %v, want %v", entry.ID, codes, want)
		}
	}
	for code, status := range task0514ErrorStatuses {
		if d, ok := apierrors.Describe(code); !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) {
			t.Errorf("error %s: %+v", code, d)
		}
	}
	// D102: a session without sudo; no API key reads or changes a picture.
	for _, credential := range permissions.Credentials() {
		want := permissions.AccessDeny
		if credential == permissions.CredentialAuthenticated {
			want = permissions.AccessAllow
		}
		if got, ok := permissions.ClassAccess(permissions.ClassAvatar, credential); !ok || got != want {
			t.Errorf("avatar × %s = %s, want %s", credential, got, want)
		}
	}
	for name, scope := range map[activity.Name]string{"account:avatar.update": "account", "account:avatar.delete": "account", "admin:user.avatar-delete": "admin"} {
		d, ok := activity.Describe(name)
		if !ok || d.Scope != scope || d.NodeAllowed || len(d.Properties) != 0 || !d.Webhook || d.DescriptionEN == "" || d.DescriptionDE == "" || len(d.Subjects) != 1 || d.Subjects[0] != "user" {
			t.Errorf("%s = %+v", name, d)
		}
	}
}

// Everything that sends data out is root only and off by default, and the key
// of the provider is written and never read (S-13).
//
// Task: TASK-0514 AC-04 AC-05
func TestTASK0514Settings(t *testing.T) {
	want := map[settings.Key]any{"app.avatars.provider": "initials", "app.avatars.upload": false, "auth.recaptcha.secret_key": "", "auth.recaptcha.site_key": ""}
	if len(want) != task0514SettingCount {
		t.Errorf("%d settings, want %d", len(want), task0514SettingCount)
	}
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	property := func(schema, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), field)
	}
	values := lookup(property("SettingsUpdate", "values"), "properties")
	for _, key := range settings.All() {
		value, ok := want[key]
		if (strings.HasPrefix(string(key), "app.avatars.") || strings.HasPrefix(string(key), "auth.recaptcha.")) != ok {
			t.Errorf("unexpected setting %s", key)
		}
		if !ok {
			continue
		}
		d, _ := settings.Describe(key)
		if d.Default != value || !d.RootOnly || d.Secret != (key == settings.AuthRecaptchaSecretKey) {
			t.Errorf("%s = %+v", key, d)
		}
		if d.Type == "string" {
			requireTask0509Value(t, lookup(lookup(values, string(key)), "oneOf").Content[0], "maxLength", fmt.Sprint(d.MaxLen))
		}
	}
	if d, _ := settings.Describe(settings.AuthCaptcha); d.Default != "off" {
		t.Errorf("auth.captcha default = %v", d.Default)
	}
	secret := lookup(values, "auth.recaptcha.secret_key")
	requireTask0509Value(t, secret, "writeOnly", "true")
	requireTask0509Value(t, lookup(secret, "oneOf").Content[0], "writeOnly", "true")
	requireTask0509Value(t, property("SecretSetting", "value"), "type", "null")
	if slices.Contains(names(lookup(property("PublicSetting", "key"), "enum")), "auth.recaptcha.secret_key") {
		t.Error("the secret key is a public setting")
	}
	if property("IdentityProvider", "client_secret") != nil {
		t.Error("the client secret of a provider is readable")
	}
	requireTask0509Value(t, property("IdentityProviderCreate", "client_secret"), "writeOnly", "true")
	requireTask0509Value(t, property("IdentityProviderUpdate", "client_secret"), "writeOnly", "true")
}
