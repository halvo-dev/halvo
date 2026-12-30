package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
)

const (
	compatTableFile     = "testdata/compat-permissions.txt"
	compatWebhookVector = "../../test/compat/vectors/webhook-masked.json"
)

// compatTable is every rule of the compatible API about who may do and see
// what, in the words of the generated code.
func compatTable() string {
	var out strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }
	list := func(keys []permissions.Permission) string {
		if len(keys) == 0 {
			return "-"
		}
		names := make([]string, len(keys))
		for i, key := range keys {
			names[i] = string(key)
		}
		return strings.Join(names, " + ")
	}
	line("# routes: permissions, the operations behind it, conditions, secret and masked fields of the body")
	resources := map[string]bool{}
	var visit func(string)
	visit = func(resource string) {
		if resource == "" || resources[resource] {
			return
		}
		resources[resource] = true
		for _, include := range compat.Includes(resource) {
			visit(include.Resource)
		}
	}
	for _, route := range compat.Routes() {
		if route.Mapping == compat.NotApplicable {
			line("%s %s %s: %s", route.ID, route.Method, route.Path, route.Refusal)
			continue
		}
		line("%s %s %s: %s", route.ID, route.Method, route.Path, list(route.Permissions))
		for _, behind := range []struct {
			name string
			ids  []string
		}{{"native", route.Native}, {"daemon", route.Daemon}} {
			if len(behind.ids) > 0 {
				line("  %s: %s", behind.name, strings.Join(behind.ids, ", "))
			}
		}
		if route.Service != "" {
			line("  service: %s", route.Service)
		}
		for _, conditional := range route.Conditional {
			line("  %s when %s", conditional.Permission, conditional.When)
		}
		for _, field := range route.Fields {
			switch {
			case field.KeepMasked:
				line("  secret, masked keeps: %s", field.Name)
			case field.Secret:
				line("  secret: %s", field.Name)
			}
		}
		visit(route.Resource)
	}
	line("\n# relationships: null_resource without the permission or the condition")
	for _, resource := range slices.Sorted(maps.Keys(resources)) {
		for _, include := range compat.Includes(resource) {
			rule := string(include.Permission)
			if include.Condition != "" {
				rule = strings.TrimPrefix(rule+", "+include.Condition, ", ")
			}
			if rule == "" {
				rule = "-"
			}
			line("%s.%s (%s): %s", resource, include.Name, include.Dialects, rule)
		}
	}
	line("\n# values that an answer hides: always, or without the permission")
	for _, masked := range compat.MaskedFields() {
		rule := "always"
		if masked.Permission != "" {
			rule = string(masked.Permission)
		}
		line("%s.%s: %s", masked.Resource, masked.Name, rule)
	}
	line("\n# resources of an application key")
	for _, resource := range compat.Resources() {
		name := strings.Join(resource.Pterodactyl, ", ") + " / " + resource.Pelican
		line("%s: read %s, write %s, needs %s", name, list(resource.Read), list(resource.Write), list(resource.Needs))
	}
	line("\n# names of a subuser")
	for _, group := range compat.SubuserGroups() {
		for _, permission := range group.Permissions {
			line("%s.%s (%s): %s", group.Name, permission.Name, permission.Dialects, list(slices.DeleteFunc([]permissions.Permission{permission.Native}, func(p permissions.Permission) bool { return p == "" })))
		}
	}
	line("\n# names in a role, and the names that a request must have too")
	for _, role := range compat.RolePermissions() {
		line("%s: %s", role.Name, list(role.Native))
		if len(role.With) > 0 {
			line("  with %s", strings.Join(role.With, ", "))
		}
	}
	line("\n# permissions of a role without a name: A75 keeps them")
	for _, key := range permissions.All() {
		definition, _ := permissions.Describe(key)
		named := slices.ContainsFunc(compat.RolePermissions(), func(role compat.RolePermission) bool { return slices.Contains(role.Native, key) })
		if slices.Contains(definition.GrantableTo, permissions.AdminRole) && !named {
			line("%s", key)
		}
	}
	return out.String()
}

// Task: TASK-0526 AC-01 (S-01). Who may do what is written down twice: a change
// of a permission, a native or daemon operation behind a route, a relationship,
// a name or a secret field is a change of this table, which somebody has to
// read. Nothing updates the file.
func TestCompatPermissionTableIsPinned(t *testing.T) {
	data, err := os.ReadFile(compatTableFile)
	if err != nil {
		t.Fatal(err)
	}
	want, got := strings.Split(string(data), "\n"), strings.Split(compatTable(), "\n")
	for _, line := range want {
		if !slices.Contains(got, line) {
			t.Errorf("gone:  %s", line)
		}
	}
	for _, line := range got {
		if !slices.Contains(want, line) {
			t.Errorf("new:   %s", line)
		}
	}
	if !t.Failed() && !slices.Equal(want, got) {
		t.Errorf("%s has another order", compatTableFile)
	}
}

// Task: TASK-0526 (S-01). A role never gets a permission that its names do not
// ask for: with every name that With names, the role has nothing whose names
// are not all in the request.
func TestCompatRoleNamesGiveNothingElse(t *testing.T) {
	roles := map[string]compat.RolePermission{}
	names := map[permissions.Permission][]string{} // a key → its names
	for _, role := range compat.RolePermissions() {
		roles[role.Name] = role
		if strings.HasSuffix(role.Name, " database") && slices.Contains(role.Native, permissions.AdminServersRead) {
			// The two names that only refer to the read of the servers.
			if !slices.Equal(role.With, []string{"viewList server", "view server"}) {
				t.Errorf("%s is valid without the read of the servers: %q", role.Name, role.With)
			}
			continue
		}
		for _, key := range role.Native {
			names[key] = append(names[key], role.Name)
		}
	}
	for _, role := range compat.RolePermissions() {
		request := append([]string{role.Name}, role.With...)
		for _, key := range permissions.Expand(role.Native...) {
			for _, name := range names[key] {
				if !slices.Contains(request, name) {
					t.Errorf("%s gives %s, but the request does not need %q", role.Name, key, name)
				}
			}
			if len(names[key]) == 0 {
				t.Errorf("%s gives %s, which has no name", role.Name, key)
			}
		}
		for _, name := range role.With {
			if _, ok := roles[name]; !ok {
				t.Errorf("%s needs the unknown name %q", role.Name, name)
			}
		}
	}
	for _, resource := range compat.Resources() {
		given := slices.Concat(resource.Read, resource.Write)
		for _, key := range permissions.Expand(given...) {
			if !slices.Contains(given, key) && !slices.Contains(resource.Needs, key) {
				t.Errorf("resource %s gives %s without a word", resource.Pelican, key)
			}
		}
		if slices.Contains(resource.Write, permissions.AdminServersUnlimited) {
			t.Errorf("resource %s gives %s", resource.Pelican, permissions.AdminServersUnlimited)
		}
	}
}

// Task: TASK-0526 (S-01). A client reads a role and sends its names back, and the
// role stays what it was: the answer has the names of the implied permissions,
// which Halvo does not store, so no name misses one that it is only valid with.
func TestCompatRoleRoundTrip(t *testing.T) {
	// The write of users is two permissions: one of them alone is not the write.
	for _, role := range []struct {
		holds []permissions.Permission
		names []string
	}{
		{[]permissions.Permission{permissions.AdminUsersManage}, []string{"viewList user", "view user"}},
		{[]permissions.Permission{permissions.AdminUsersManage, permissions.AdminUsersPreferences}, []string{"viewList user", "view user", "create user", "update user", "delete user"}},
	} {
		if got := compat.RoleNames(role.holds...); !slices.Equal(got, role.names) {
			t.Errorf("a role with only %s lists %q, want %q", role.holds, got, role.names)
		}
	}
	if got := compat.RoleNames(); len(got) != 0 {
		t.Errorf("a role without permissions lists %q", got)
	}
	roles := map[string]compat.RolePermission{}
	for _, role := range compat.RolePermissions() {
		roles[role.Name] = role
	}
	var grantable []permissions.Permission
	for _, key := range permissions.All() {
		if definition, _ := permissions.Describe(key); slices.Contains(definition.GrantableTo, permissions.AdminRole) {
			grantable = append(grantable, key)
		}
	}
	check := func(stored ...permissions.Permission) {
		names := compat.RoleNames(stored...)
		var given []permissions.Permission
		for _, name := range names {
			for _, other := range roles[name].With {
				if !slices.Contains(names, other) {
					t.Errorf("%q: the answer has %q, but not %q, so the client cannot send it back", stored, name, other)
				}
			}
			given = append(given, roles[name].Native...)
		}
		// A75: the request replaces what the answer listed, the rest stays.
		for _, key := range stored {
			if !slices.Contains(given, key) {
				given = append(given, key)
			}
		}
		if got, want := permissions.Expand(given...), permissions.Expand(stored...); !slices.Equal(got, want) {
			t.Errorf("%q: after the names %q the role holds %q, want %q", stored, names, got, want)
		}
	}
	for i, first := range grantable {
		for _, second := range grantable[i:] {
			check(first, second)
		}
	}
	check(grantable...)
}

type compatWebhookState struct {
	Endpoint string            `json:"endpoint"`
	Headers  map[string]string `json:"headers"`
}

// compatEncodedMask is the character of a masked endpoint, percent-encoded.
var compatEncodedMask = regexp.MustCompile(`(?i)%e2%80%a6`)

// compatOrigin is scheme, host and port of an endpoint.
func compatOrigin(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// compatWebhookNative reads a request by the rule in the contract. It is the
// reference for the vectors, not the code of the panel.
func compatWebhookNative(endpoint compat.Optional[compat.Secret], headers compat.Optional[map[string]compat.Secret], shown *compat.ApplicationWebhook) (map[string]any, []string) {
	native, problems := map[string]any{}, []string{}
	plain := func(url string) string { return compatEncodedMask.ReplaceAllString(url, "…") }
	newOrigin := false // TASK-0687 (S-13): no stored header value goes to another receiver
	if value, ok := endpoint.Get(); ok {
		switch url := value.Reveal(); {
		case shown != nil && plain(url) == shown.Endpoint:
		case strings.Contains(plain(url), "…"):
			problems = append(problems, "endpoint")
		default:
			native["endpoint"] = url
			newOrigin = shown != nil && compatOrigin(url) != compatOrigin(shown.Endpoint)
		}
	}
	if !headers.Set {
		if newOrigin {
			for _, name := range slices.Sorted(maps.Keys(shown.Headers)) {
				problems = append(problems, "headers."+name)
			}
		}
		return native, problems
	}
	spellings := map[string]int{}
	for name := range headers.Value {
		spellings[strings.ToLower(name)]++
	}
	actions := map[string]any{}
	if shown != nil {
		for name := range shown.Headers {
			actions[name] = nil
		}
	}
	for _, name := range slices.Sorted(maps.Keys(headers.Value)) {
		known := ""
		for old := range actions {
			if strings.EqualFold(old, name) {
				known = old
			}
		}
		value := headers.Value[name].Reveal()
		if spellings[strings.ToLower(name)] > 1 || value == compat.Hidden && (known == "" || newOrigin) {
			problems = append(problems, "headers."+name)
			continue
		}
		delete(actions, known)
		if value == compat.Hidden {
			actions[name] = map[string]any{"keep": true}
		} else {
			actions[name] = map[string]any{"value": value}
		}
	}
	native["headers"] = actions
	return native, problems
}

// Task: TASK-0526 (S-13). A client that reads a webhook, changes one field and
// sends everything back changes only this field, and the mask is never stored.
func TestCompatWebhookVectors(t *testing.T) {
	data, err := os.ReadFile(compatWebhookVector)
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Answers []struct {
			Name           string
			Stored, Answer compatWebhookState
		}
		Cases []struct {
			Name, Operation, Answer string
			Request                 json.RawMessage
			Native                  map[string]any
			Problems                []string
		}
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	answers := map[string]*compat.ApplicationWebhook{}
	for _, vector := range vectors.Answers {
		webhook := compat.ApplicationWebhook{Endpoint: vector.Answer.Endpoint, Headers: vector.Answer.Headers}
		answers[vector.Name] = &webhook
		written, err := compat.Encode(compat.Pelican, webhook)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(written), "example-credential") {
			t.Errorf("%s: the answer has a credential: %s", vector.Name, written)
		}
		if len(vector.Answer.Headers) != len(vector.Stored.Headers) {
			t.Errorf("%s: %d headers", vector.Name, len(vector.Answer.Headers))
		}
		for name, value := range vector.Answer.Headers {
			if _, ok := vector.Stored.Headers[name]; !ok || value != compat.Hidden {
				t.Errorf("%s: header %s is %q", vector.Name, name, value)
			}
		}
	}
	operations := map[string]int{}
	for _, vector := range vectors.Cases {
		operations[vector.Operation]++
		var native map[string]any
		var problems []string
		switch vector.Operation {
		case "update":
			var request compat.WebhookUpdateRequest
			if err := json.Unmarshal(vector.Request, &request); err != nil || answers[vector.Answer] == nil {
				t.Fatalf("%s: %v", vector.Name, err)
			}
			native, problems = compatWebhookNative(request.Endpoint, request.Headers, answers[vector.Answer])
		case "create":
			var request compat.WebhookRequest
			if err := json.Unmarshal(vector.Request, &request); err != nil {
				t.Fatalf("%s: %v", vector.Name, err)
			}
			native, problems = compatWebhookNative(request.Endpoint, request.Headers, nil)
		}
		if len(problems) > 0 || len(vector.Problems) > 0 {
			if vector.Native != nil || !slices.Equal(problems, vector.Problems) {
				t.Errorf("%s: problems %q, want %q", vector.Name, problems, vector.Problems)
			}
			continue
		}
		got, _ := json.Marshal(native)
		want, _ := json.Marshal(vector.Native)
		if string(got) != string(want) {
			t.Errorf("%s: %s, want %s", vector.Name, got, want)
		}
		if text := string(want); strings.Contains(text, compat.Hidden) || strings.Contains(text, "…") {
			t.Errorf("%s: the mask would be stored: %s", vector.Name, text)
		}
	}
	if operations["update"] == 0 || operations["create"] == 0 {
		t.Errorf("operations %v", operations)
	}
}
