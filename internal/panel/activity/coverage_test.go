package activity_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
)

// noCodePath lists the catalog events that no v1 operation can emit yet,
// each with the decision that defers it. The list is closed: an entry that
// gains an assertion fails the check, so it cannot go stale.
var noCodePath = map[genactivity.Name]string{
	genactivity.AdminUserApiKeyDelete:         "TASK-0509 contract stub",
	genactivity.AdminUserApiKeysRead:          "TASK-0509 contract stub",
	genactivity.AdminUserIdentityUnlink:       "TASK-0509 contract stub",
	genactivity.AdminUserPasswordResetSend:    "TASK-0509 contract stub",
	genactivity.AdminUserPreferencesUpdate:    "TASK-0509 contract stub",
	genactivity.AdminUserServersSuspension:    "TASK-0509 contract stub",
	genactivity.AdminUserSshKeyDelete:         "TASK-0509 contract stub",
	genactivity.AdminUserSshKeysRead:          "TASK-0509 contract stub",
	genactivity.AdminIntegrationDisable:       "TASK-0543 (SPEC-0010 D56)",
	genactivity.AdminIntegrationEnable:        "TASK-0543 (SPEC-0010 D56)",
	genactivity.AdminLogsUpload:               "TASK-0543 (SPEC-0010 D57)",
	genactivity.AdminNodeDaemonSettingsUpdate: "TASK-0539 (SPEC-0017 D9)",
	genactivity.AdminNodeDiagnosticsUpload:    "TASK-0543 (SPEC-0010 D58)",
	genactivity.AdminTelemetrySend:            "TASK-0543 (SPEC-0010 D59)",
	genactivity.AccountAvatarDelete:           "TASK-0548 (SPEC-0009 D102)",
	genactivity.AccountAvatarUpdate:           "TASK-0548 (SPEC-0009 D102)",
	genactivity.AdminUserAvatarDelete:         "TASK-0548 (SPEC-0009 D102)",
	// SPEC-0012 (TASK-0111, D47(5)): TASK-0114 and TASK-0116 removed
	// their update, egg index and setup events.
	// SPEC-0014 (TASK-0128, D64): the daemon's copy and pull events
	// (TASK-0133); TASK-0135 removed the panel's CLI maintenance.
	genactivity.ServerFileCopy: "TASK-0133 (SPEC-0014 D10, D64)",
	genactivity.ServerFilePull: "TASK-0133 (SPEC-0014 D13, D64)",
}

// codeElsewhere lists the events that another package records than their
// emitted_by names: the node operations of TASK-0581 are part of panel/infra,
// like the other node events. Their assertion must be there. The list goes
// once the catalog names that package.
var codeElsewhere = map[genactivity.Name]string{
	genactivity.AdminNodeDiagnosticsCreate:   "panel/infra",
	genactivity.AdminNodeDiagnosticsDownload: "panel/infra",
	genactivity.AdminNodeImagePrune:          "panel/infra",
}

func TestTASK0508ActivityOperations(t *testing.T) {
	for operation, event := range map[string]genactivity.Name{
		"sendServerCommand":       genactivity.ServerConsoleCommand,
		"updateServerDescription": genactivity.ServerSettingsDescription,
	} {
		if got := activitytest.OperationEvents[operation]; !slices.Equal(got, []genactivity.Name{event}) {
			t.Errorf("%s records %v, want %s", operation, got, event)
		}
		if slices.Contains(genactivity.NotRecorded(), operation) {
			t.Errorf("%s is listed as not recorded", operation)
		}
	}
}

// Task: TASK-0509 AC-02 AC-05
func TestTASK0509PanelActivityFixtures(t *testing.T) {
	// These events are panel-sourced. Node-ingest fixtures exercise a
	// different envelope and cannot validly report these events.
	for _, fixture := range []struct {
		operation  string
		event      genactivity.Name
		subjects   []genactivity.Subject
		properties map[string]any
	}{
		{"bulkUpdateNodeAllocationIP", genactivity.AdminAllocationIpChange, []genactivity.Subject{{Type: "node", ID: "node_01jd6x1q3hf8r9e3t5x4mbz701"}}, map[string]any{"count": 3}},
		{"sendNodePowerAction", genactivity.AdminNodePower, []genactivity.Subject{{Type: "node", ID: "node_01jd6x1q3hf8r9e3t5x4mbz701"}}, map[string]any{"action": "stop", "count": 2}},
		{"updateAdminUserPreferences", genactivity.AdminUserPreferencesUpdate, []genactivity.Subject{{Type: "user", ID: "usr_01jd6x1q3hf8r9e3t5x4mbz701"}}, map[string]any{"changed": []string{"timezone", "language"}}},
		{"listAdminUserApiKeys", genactivity.AdminUserApiKeysRead, []genactivity.Subject{{Type: "user", ID: "usr_01jd6x1q3hf8r9e3t5x4mbz701"}}, map[string]any{}},
		{"deleteAdminUserApiKey", genactivity.AdminUserApiKeyDelete, []genactivity.Subject{{Type: "user", ID: "usr_01jd6x1q3hf8r9e3t5x4mbz701"}, {Type: "api_key", ID: "key_01jd6x1q3hf8r9e3t5x4mbz701"}}, map[string]any{}},
		{"listAdminUserSshKeys", genactivity.AdminUserSshKeysRead, []genactivity.Subject{{Type: "user", ID: "usr_01jd6x1q3hf8r9e3t5x4mbz701"}}, map[string]any{}},
		{"deleteAdminUserSshKey", genactivity.AdminUserSshKeyDelete, []genactivity.Subject{{Type: "user", ID: "usr_01jd6x1q3hf8r9e3t5x4mbz701"}, {Type: "ssh_key", ID: "sshk_01jd6x1q3hf8r9e3t5x4mbz701"}}, map[string]any{}},
		{"unlinkAdminUserIdentity", genactivity.AdminUserIdentityUnlink, []genactivity.Subject{{Type: "user", ID: "usr_01jd6x1q3hf8r9e3t5x4mbz701"}, {Type: "identity_provider", ID: "idp_01jd6x1q3hf8r9e3t5x4mbz701"}}, map[string]any{}},
		{"sendAdminUserPasswordReset", genactivity.AdminUserPasswordResetSend, []genactivity.Subject{{Type: "user", ID: "usr_01jd6x1q3hf8r9e3t5x4mbz701"}}, map[string]any{}},
		{"setAdminUserServersSuspension", genactivity.AdminUserServersSuspension, []genactivity.Subject{{Type: "user", ID: "usr_01jd6x1q3hf8r9e3t5x4mbz701"}}, map[string]any{"suspended": true, "count": 7}},
	} {
		t.Run(fixture.operation, func(t *testing.T) {
			events := activitytest.OperationEvents[fixture.operation]
			if len(events) == 0 {
				events = activitytest.ReadOperationEvents[fixture.operation]
			}
			if fixture.operation == "sendNodePowerAction" {
				// The node event comes on top of one power event per server.
				power := activitytest.OperationEvents["powerServer"]
				events = slices.DeleteFunc(slices.Clone(events), func(n genactivity.Name) bool { return slices.Contains(power, n) })
			}
			if !slices.Equal(events, []genactivity.Name{fixture.event}) {
				t.Fatalf("operation maps to %v, want %s", events, fixture.event)
			}
			e := genactivity.Event{
				Name:       fixture.event,
				Actor:      genactivity.Actor{Kind: genactivity.UserActor, ID: "usr_01jd6x1q3hf8r9e3t5x4mbz703", IsAdmin: true},
				Subjects:   fixture.subjects,
				Properties: fixture.properties,
				OccurredAt: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC),
			}
			if err := genactivity.ValidateEvent(e); err != nil {
				t.Fatalf("panel fixture was refused: %v", err)
			}
			e.ReportedByNode = true
			if err := genactivity.ValidateEvent(e); err == nil {
				t.Error("node may not emit a panel administration event")
			}
		})
	}
}

// Every event TASK-0514 adds has a fixture: it names the user and nothing else,
// no avatar ID, address or file name. The provider kinds are values of the
// events that name a kind, and reCAPTCHA and the avatar providers are values of
// the integration events.
//
// Task: TASK-0514 AC-02
func TestTASK0514PanelActivityFixtures(t *testing.T) {
	const userID = "usr_01jd6x1q3hf8r9e3t5x4mbz701"
	user := genactivity.Subject{Type: "user", ID: userID}
	validate := func(name genactivity.Name, actor genactivity.Actor, subjects []genactivity.Subject, properties map[string]any, node bool) error {
		return genactivity.ValidateEvent(genactivity.Event{
			Name: name, Actor: actor, Subjects: subjects, Properties: properties, ReportedByNode: node,
			OccurredAt: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
		})
	}
	self := genactivity.Actor{Kind: genactivity.UserActor, ID: userID}
	admin := genactivity.Actor{Kind: genactivity.UserActor, ID: "usr_01jd6x1q3hf8r9e3t5x4mbz703", IsAdmin: true}
	for operation, fixture := range map[string]struct {
		event genactivity.Name
		actor genactivity.Actor
	}{
		"uploadAccountAvatar":   {genactivity.AccountAvatarUpdate, self},
		"deleteAccountAvatar":   {genactivity.AccountAvatarDelete, self},
		"deleteAdminUserAvatar": {genactivity.AdminUserAvatarDelete, admin},
	} {
		if events := activitytest.OperationEvents[operation]; !slices.Equal(events, []genactivity.Name{fixture.event}) {
			t.Errorf("%s maps to %v, want %s", operation, events, fixture.event)
		}
		if err := validate(fixture.event, fixture.actor, []genactivity.Subject{user}, map[string]any{}, false); err != nil {
			t.Errorf("%s: the panel fixture was refused: %v", fixture.event, err)
		}
		if err := validate(fixture.event, fixture.actor, []genactivity.Subject{user}, map[string]any{"avatar_id": "avt_0123456789abcdefghjkmnpqrs"}, false); err == nil {
			t.Errorf("%s accepts a property", fixture.event)
		}
		if err := validate(fixture.event, fixture.actor, []genactivity.Subject{user}, map[string]any{}, true); err == nil {
			t.Errorf("%s: a node may not report it", fixture.event)
		}
	}
	provider := genactivity.Subject{Type: "identity_provider", ID: "idp_01jd6x1q3hf8r9e3t5x4mbz702"}
	identity := genactivity.Subject{Type: "identity", ID: "ido_01jd6x1q3hf8r9e3t5x4mbz704"}
	for _, kind := range []string{"facebook", "x", "bitbucket"} {
		for _, c := range []struct {
			event    genactivity.Name
			actor    genactivity.Actor
			subjects []genactivity.Subject
			field    string
		}{
			{genactivity.AccountIdentityLink, self, []genactivity.Subject{user, identity, provider}, "kind"},
			{genactivity.AccountIdentityUnlink, self, []genactivity.Subject{user, identity, provider}, "kind"},
			{genactivity.AdminIdentityProviderCreate, admin, []genactivity.Subject{provider}, "kind"},
			{genactivity.AuthSudo, self, []genactivity.Subject{user}, "method"},
			{genactivity.AuthLogin, self, []genactivity.Subject{user}, "method"},
		} {
			if err := validate(c.event, c.actor, c.subjects, map[string]any{c.field: kind}, false); err != nil {
				t.Errorf("%s with %s: %v", c.event, kind, err)
			}
		}
	}
	for _, integration := range []string{"recaptcha", "gravatar", "uiavatars"} {
		for _, name := range []genactivity.Name{genactivity.AdminIntegrationEnable, genactivity.AdminIntegrationDisable} {
			if err := validate(name, admin, nil, map[string]any{"integration": integration}, false); err != nil {
				t.Errorf("%s with %s: %v", name, integration, err)
			}
		}
	}
}

// Every event TASK-0512 adds has a fixture. No property holds a value of a
// root-only daemon setting, an uploaded text or a share URL.
//
// Task: TASK-0512 AC-02
func TestTASK0512PanelActivityFixtures(t *testing.T) {
	const nodeID = "node_01jd6x1q3hf8r9e3t5x4mbz701"
	node := []genactivity.Subject{{Type: "node", ID: nodeID}}
	for _, fixture := range []struct {
		operation  string // empty: the panel's own daily send
		event      genactivity.Name
		subjects   []genactivity.Subject
		properties map[string]any
		refused    map[string]any
	}{
		{"updateNodeDaemonSettings", genactivity.AdminNodeDaemonSettingsUpdate, node, map[string]any{"changed": []string{"listen", "trusted_proxies"}},
			map[string]any{"changed": []string{"trusted_proxies"}, "trusted_proxies": []string{"203.0.113.0/24"}}},
		{"startNodeImagePrune", genactivity.AdminNodeImagePrune, node, map[string]any{"dry_run": true}, map[string]any{"dry_run": true, "images": []string{"example/image:1"}}},
		{"createNodeDiagnostics", genactivity.AdminNodeDiagnosticsCreate, node, map[string]any{"include_endpoints": true, "include_logs": false}, map[string]any{"include_endpoints": "yes", "include_logs": false}},
		{"downloadNodeDiagnostics", genactivity.AdminNodeDiagnosticsDownload, node, map[string]any{"bytes": 20480}, map[string]any{"bytes": 20480, "content": "text"}},
		{"enableTelemetry", genactivity.AdminIntegrationEnable, nil, map[string]any{"integration": "telemetry"}, map[string]any{"integration": "other"}},
		{"disableTelemetry", genactivity.AdminIntegrationDisable, nil, map[string]any{"integration": "telemetry"}, map[string]any{"integration": "other"}},
		{"uploadPanelLog", genactivity.AdminLogsUpload, nil, map[string]any{"date": "2026-12-26", "lines": 1000, "bytes": 204800, "target_host": "paste.example.com", "expires": "14d"},
			map[string]any{"date": "2026-12-26", "lines": 1000, "bytes": 204800, "target_host": "paste.example.com", "expires": "14d", "url": "https://paste.example.com/x"}},
		{"uploadNodeDiagnostics", genactivity.AdminNodeDiagnosticsUpload, node, map[string]any{"node_id": nodeID, "bytes": 20480, "target_host": "paste.example.com", "expires": "1h"},
			map[string]any{"node_id": nodeID, "bytes": 20480, "target_host": "paste.example.com", "expires": "2h"}},
		{"", genactivity.AdminTelemetrySend, nil, map[string]any{"bytes": 2048, "status": "succeeded"}, map[string]any{"bytes": 2048, "status": "502"}},
	} {
		t.Run(string(fixture.event), func(t *testing.T) {
			actor := genactivity.Actor{Kind: genactivity.UserActor, ID: "usr_01jd6x1q3hf8r9e3t5x4mbz703", IsAdmin: true}
			if fixture.operation == "" {
				actor = genactivity.Actor{Kind: genactivity.SystemActor}
			} else if events := slices.Concat(activitytest.OperationEvents[fixture.operation], activitytest.ReadOperationEvents[fixture.operation]); !slices.Equal(events, []genactivity.Name{fixture.event}) {
				t.Fatalf("operation maps to %v, want %s", events, fixture.event)
			}
			e := genactivity.Event{
				Name: fixture.event, Actor: actor, Subjects: fixture.subjects, Properties: fixture.properties,
				OccurredAt: time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC),
			}
			if err := genactivity.ValidateEvent(e); err != nil {
				t.Fatalf("panel fixture was refused: %v", err)
			}
			e.Properties = fixture.refused
			if err := genactivity.ValidateEvent(e); err == nil {
				t.Errorf("properties %v were accepted", fixture.refused)
			}
			e.Properties, e.ReportedByNode = fixture.properties, true
			if err := genactivity.ValidateEvent(e); err == nil {
				t.Error("node may not emit a panel administration event")
			}
		})
	}
}

// Task: TASK-0510 AC-02
func TestTASK0510PanelActivityFixtures(t *testing.T) {
	const serverID = "srv_01jd6x1q3hf8r9e3t5x4mbz701"
	egg := []genactivity.Subject{{Type: "egg", ID: "egg_01jd6x1q3hf8r9e3t5x4mbz701"}}
	server := []genactivity.Subject{{Type: "server", ID: serverID}}
	for _, fixture := range []struct {
		operation  string
		event      genactivity.Name
		subjects   []genactivity.Subject
		properties map[string]any
	}{
		{"duplicateEgg", genactivity.AdminEggDuplicate, egg, map[string]any{"name": "Paper (copy)"}},
		{"applyEggUpdates", genactivity.AdminEggUpdate, egg, map[string]any{"changed": []string{"startup", "config_files"}}},
		{"uploadEggIcon", genactivity.AdminEggIconUpdate, egg, map[string]any{"source": "upload"}},
		{"fetchEggIcon", genactivity.AdminEggIconUpdate, egg, map[string]any{"source": "url"}},
		{"deleteEggIcon", genactivity.AdminEggIconDelete, egg, map[string]any{}},
		{"uploadServerIcon", genactivity.ServerSettingsIconUpdate, server, map[string]any{"source": "upload"}},
		{"fetchServerIcon", genactivity.ServerSettingsIconUpdate, server, map[string]any{"source": "url"}},
		{"deleteServerIcon", genactivity.ServerSettingsIconDelete, server, map[string]any{}},
	} {
		t.Run(fixture.operation, func(t *testing.T) {
			if events := activitytest.OperationEvents[fixture.operation]; !slices.Equal(events, []genactivity.Name{fixture.event}) {
				t.Fatalf("operation maps to %v, want %s", events, fixture.event)
			}
			e := genactivity.Event{
				Name:       fixture.event,
				Actor:      genactivity.Actor{Kind: genactivity.UserActor, ID: "usr_01jd6x1q3hf8r9e3t5x4mbz703", IsAdmin: true},
				Subjects:   fixture.subjects,
				Properties: fixture.properties,
				OccurredAt: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
			}
			if fixture.subjects[0].Type == "server" {
				e.ServerID = serverID
			}
			if err := genactivity.ValidateEvent(e); err != nil {
				t.Fatalf("panel fixture was refused: %v", err)
			}
			e.ReportedByNode = true
			if err := genactivity.ValidateEvent(e); err == nil {
				t.Error("node may not emit a panel event")
			}
		})
	}
	// The icon source is a closed set: a URL or file name never becomes a
	// property value.
	good := genactivity.Event{
		Name:       genactivity.ServerSettingsIconUpdate,
		Actor:      genactivity.Actor{Kind: genactivity.UserActor, ID: "usr_01jd6x1q3hf8r9e3t5x4mbz703"},
		Subjects:   server,
		ServerID:   serverID,
		Properties: map[string]any{"source": "url"},
		OccurredAt: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
	}
	if err := genactivity.ValidateEvent(good); err != nil {
		t.Fatalf("the reference event was refused: %v", err)
	}
	bad := good
	bad.Properties = map[string]any{"source": "https://example.com/icon.png"}
	if err := genactivity.ValidateEvent(bad); err == nil {
		t.Error("an icon URL was accepted as the source property")
	}
}

// TestCatalogCoverage is the D6 coverage check (SPEC-0008 AC-12, TASK-0072
// AC-3): every catalog event appears in at least one assertion in a
// _test.go file under the module its emitted_by names.
//
//   - panel/<module>: an activitytest.AssertRecorded or AssertOne call
//     under internal/panel/<module> whose event argument is the event's
//     generated constant (or its literal name).
//   - panel/auth and panel/authz additionally accept the authfake
//     transcript (`<recorder>.Events(t, <event>)`, TASK-0069), which
//     validates every event with activity.ValidateEvent and writes
//     through the caller's transaction; both packages are outside this
//     task's paths.
//   - daemon: the daemon cannot import a panel test helper (import
//     boundary, AGENTS.md §4), so its events are asserted directly in
//     TASK-0073's tests: the constant appears in an equality comparison
//     or in an expectation table (a composite literal) in a _test.go file
//     under internal/daemon.
//
// Test-only events (halvo:webhook.test, D49) are refused by the Recorder
// and therefore have no recorded assertion; noCodePath lists the events
// without a v1 operation.
// AC: SPEC-0008 AC-12
func TestCatalogCoverage(t *testing.T) {
	root := repoRoot(t)
	consts := catalogConstants(t, filepath.Join(root, "gen", "activity", "catalog.go"))
	covered := map[string]map[genactivity.Name]bool{} // emitted_by -> events asserted there
	walk := func(emitter, dir string, accept func(*ast.File, ast.Node, map[string]genactivity.Name) []genactivity.Name) {
		set := covered[emitter]
		if set == nil {
			set = map[genactivity.Name]bool{}
			covered[emitter] = set
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if n == nil {
					return false
				}
				for _, name := range accept(f, n, consts) {
					set[name] = true
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	emitters := map[string]bool{}
	for _, name := range genactivity.All() {
		d, _ := genactivity.Describe(name)
		emitters[d.EmittedBy] = true
	}
	for emitter := range emitters {
		switch {
		case emitter == "daemon":
			walk(emitter, filepath.Join(root, "internal", "daemon"), daemonAssertions)
		case emitter == "panel/auth" || emitter == "panel/authz":
			walk(emitter, filepath.Join(root, "internal", "panel", strings.TrimPrefix(emitter, "panel/")), authAssertions)
		case strings.HasPrefix(emitter, "panel/"):
			walk(emitter, filepath.Join(root, "internal", "panel", strings.TrimPrefix(emitter, "panel/")), recordedAssertions)
		default:
			t.Errorf("unknown emitted_by %q", emitter)
		}
	}
	missing := 0
	for _, name := range genactivity.All() {
		d, _ := genactivity.Describe(name)
		if emitter, ok := codeElsewhere[name]; ok {
			if emitter == d.EmittedBy {
				t.Errorf("%s is emitted by %s; remove it from codeElsewhere", name, emitter)
			}
			d.EmittedBy = emitter
		}
		asserted := covered[d.EmittedBy][name]
		_, deferred := noCodePath[name]
		switch {
		case d.TestOnly:
			if asserted {
				t.Errorf("%s is test-only but asserted as recorded", name)
			}
		case deferred:
			if asserted {
				t.Errorf("%s is listed in noCodePath but asserted under %s; remove it from the list", name, d.EmittedBy)
			}
		case !asserted:
			missing++
			t.Errorf("%s (emitted_by %s) has no recorded assertion", name, d.EmittedBy)
		}
	}
	for name := range noCodePath {
		if d, ok := genactivity.Describe(name); !ok || d.TestOnly {
			t.Errorf("noCodePath names %s, which is not a recordable catalog event", name)
		}
	}
	if missing == 0 {
		t.Logf("%d catalog events, every one asserted under its emitted_by", len(genactivity.All()))
	}
}

// eventArg resolves an event argument: a selector of a generated constant
// (any import alias of gen/activity), its literal name, or a Name
// conversion of the literal.
func eventArg(e ast.Expr, consts map[string]genactivity.Name) (genactivity.Name, bool) {
	switch x := e.(type) {
	case *ast.SelectorExpr:
		name, ok := consts[x.Sel.Name]
		return name, ok
	case *ast.BasicLit:
		s, err := strconv.Unquote(x.Value)
		if err != nil {
			return "", false
		}
		_, ok := genactivity.Describe(genactivity.Name(s))
		return genactivity.Name(s), ok
	case *ast.CallExpr:
		if len(x.Args) == 1 {
			return eventArg(x.Args[0], consts)
		}
	case *ast.ParenExpr:
		return eventArg(x.X, consts)
	}
	return "", false
}

// recordedAssertions accepts activitytest.AssertRecorded/AssertOne(t, q, <event>, …).
func recordedAssertions(_ *ast.File, n ast.Node, consts map[string]genactivity.Name) []genactivity.Name {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) < 3 {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "AssertRecorded" && sel.Sel.Name != "AssertOne") {
		return nil
	}
	if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "activitytest" {
		return nil
	}
	if name, ok := eventArg(call.Args[2], consts); ok {
		return []genactivity.Name{name}
	}
	return nil
}

// authAssertions additionally accepts the authfake transcript read
// `<recorder>.Events(t, <event>)` in files that import authfake.
func authAssertions(f *ast.File, n ast.Node, consts map[string]genactivity.Name) []genactivity.Name {
	if got := recordedAssertions(f, n, consts); got != nil {
		return got
	}
	if !imports(f, "/internal/panel/auth/authfake") {
		return nil
	}
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) != 2 {
		return nil
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Events" {
		return nil
	}
	if name, ok := eventArg(call.Args[1], consts); ok {
		return []genactivity.Name{name}
	}
	return nil
}

// daemonAssertions accepts a constant compared with == or != against the
// event name of a recorded event (a GetEvent() call or an event or name
// field), and a constant inside an expectation table (a composite literal)
// of a file that also holds such a comparison (cross-review M3): a table
// of fuzz inputs or a call argument alone is not an assertion.
func daemonAssertions(f *ast.File, n ast.Node, consts map[string]genactivity.Name) []genactivity.Name {
	var out []genactivity.Name
	switch x := n.(type) {
	case *ast.BinaryExpr:
		out = eventComparison(x, consts)
	case *ast.CompositeLit:
		if !comparesEvents(f, consts) {
			return nil
		}
		for _, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				el = kv.Value
			}
			if name, ok := eventArg(el, consts); ok {
				out = append(out, name)
			}
		}
	}
	return out
}

// eventComparison returns the constant of `<recorded event name> == <constant>`
// (either order, == or !=).
func eventComparison(x *ast.BinaryExpr, consts map[string]genactivity.Name) []genactivity.Name {
	if x.Op != token.EQL && x.Op != token.NEQ {
		return nil
	}
	for _, pair := range [][2]ast.Expr{{x.X, x.Y}, {x.Y, x.X}} {
		if name, ok := eventArg(pair[0], consts); ok && recordedName(pair[1]) {
			return []genactivity.Name{name}
		}
	}
	return nil
}

// recordedName reports whether e reads the event name of a recorded event:
// a GetEvent() call or an event or name field (either case), possibly
// converted.
func recordedName(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return recordedName(x.X)
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "GetEvent" && len(x.Args) == 0 {
			return true
		}
		if len(x.Args) == 1 { // a conversion such as gen.Name(ev.GetEvent())
			return recordedName(x.Args[0])
		}
	case *ast.SelectorExpr:
		return strings.EqualFold(x.Sel.Name, "event") || strings.EqualFold(x.Sel.Name, "name")
	}
	return false
}

// comparesEvents reports whether f compares a recorded event name with a
// catalog constant anywhere.
func comparesEvents(f *ast.File, consts map[string]genactivity.Name) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if b, ok := n.(*ast.BinaryExpr); ok && len(eventComparison(b, consts)) > 0 {
			found = true
		}
		return !found
	})
	return found
}

func imports(f *ast.File, suffix string) bool {
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

// catalogConstants maps each generated Name constant's identifier to its
// value, read from the generated source.
func catalogConstants(t *testing.T, path string) map[string]genactivity.Name {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]genactivity.Name{}
	for _, decl := range f.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			v := spec.(*ast.ValueSpec)
			for i, id := range v.Names {
				if i >= len(v.Values) {
					continue
				}
				lit, ok := v.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				s, _ := strconv.Unquote(lit.Value)
				if _, known := genactivity.Describe(genactivity.Name(s)); known {
					out[id.Name] = genactivity.Name(s)
				}
			}
		}
	}
	all := genactivity.All()
	if len(out) != len(all) {
		t.Fatalf("read %d event constants from %s, the catalog has %d", len(out), path, len(all))
	}
	for _, name := range all {
		found := false
		for _, v := range out {
			found = found || v == name
		}
		if !found {
			t.Fatalf("no constant for %s", name)
		}
	}
	return out
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

// TestWriteOperationCoverage is the operation → event direction of the
// closed write set (SPEC-0008 D56, D59; cross-review M2): every write
// operation (POST, PUT, PATCH, DELETE) of contracts/openapi/panel.yaml, as
// read from the contract, is in exactly one of
// activitytest.OperationEvents and genactivity.NotRecorded(); every mapped
// event is a recordable catalog event, which TestCatalogCoverage asserts
// under its emitted_by. The permission matrix checks the mapping against
// what each operation records at run time.
func TestWriteOperationCoverage(t *testing.T) {
	root := repoRoot(t)
	ops := writeOperations(t, filepath.Join(root, "contracts", "openapi", "panel.yaml"))
	if len(ops) == 0 {
		t.Fatal("no write operations read from panel.yaml")
	}
	notRecorded := map[string]bool{}
	for _, id := range genactivity.NotRecorded() {
		notRecorded[id] = true
	}
	// SPEC-0008 D66: the daemon File API's write operations (daemon.yaml)
	// are part of the closed write set; cancelOperation is not recorded.
	daemonOps := writeOperations(t, filepath.Join(root, "contracts", "openapi", "daemon.yaml"))
	if !slices.Contains(daemonOps, "cancelOperation") || !notRecorded["cancelOperation"] {
		t.Fatal("cancelOperation must be a daemon write operation listed in not_recorded")
	}
	for _, op := range daemonOps {
		events, mapped := activitytest.DaemonOperationEvents[op]
		if _, panel := activitytest.OperationEvents[op]; panel {
			t.Errorf("daemon operation %s is mapped in OperationEvents", op)
		}
		switch {
		case mapped && notRecorded[op]:
			t.Errorf("daemon operation %s is mapped to %v and listed in not_recorded", op, events)
		case !mapped && !notRecorded[op]:
			t.Errorf("daemon write operation %s records no event and is not in not_recorded", op)
		}
		for _, name := range events {
			if d, ok := genactivity.Describe(name); !ok || d.TestOnly || d.EmittedBy != "daemon" {
				t.Errorf("daemon operation %s maps to %s, which is not a recordable daemon event", op, name)
			}
		}
	}
	for op := range activitytest.DaemonOperationEvents {
		if !slices.Contains(daemonOps, op) {
			t.Errorf("DaemonOperationEvents names %s, which is not a write operation of daemon.yaml", op)
		}
	}
	for _, op := range ops {
		events, mapped := activitytest.OperationEvents[op]
		switch {
		case mapped && notRecorded[op]:
			t.Errorf("%s is mapped to %v and listed in not_recorded", op, events)
		case !mapped && !notRecorded[op]:
			t.Errorf("write operation %s records no event and is not in not_recorded", op)
		case mapped && len(events) == 0:
			t.Errorf("%s is mapped to no event", op)
		}
		for _, name := range events {
			if d, ok := genactivity.Describe(name); !ok || d.TestOnly {
				t.Errorf("%s maps to %s, which is not a recordable catalog event", op, name)
			}
		}
	}
	known := map[string]bool{}
	for _, op := range ops {
		known[op] = true
	}
	for op := range activitytest.OperationEvents {
		if !known[op] {
			t.Errorf("OperationEvents names %s, which is not a write operation of panel.yaml", op)
		}
	}
	// TASK-0148: the recording reads are GET operations of panel.yaml, never
	// write operations, and map to recordable catalog events.
	reads := getOperations(t, filepath.Join(root, "contracts", "openapi", "panel.yaml"))
	for op, events := range activitytest.ReadOperationEvents {
		if known[op] || !slices.Contains(reads, op) || len(events) == 0 {
			t.Errorf("ReadOperationEvents names %s, which is not a GET operation of panel.yaml", op)
		}
		for _, name := range events {
			if d, ok := genactivity.Describe(name); !ok || d.TestOnly {
				t.Errorf("%s maps to %s, which is not a recordable catalog event", op, name)
			}
		}
	}
}

// getOperations reads the operationIds of the GET operations of an
// OpenAPI document.
func getOperations(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // a fixed contract path
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `yaml:"operationId"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, item := range doc.Paths {
		if op, ok := item["get"]; ok && op.OperationID != "" {
			out = append(out, op.OperationID)
		}
	}
	slices.Sort(out)
	return out
}

// writeOperations reads the operationIds of the write methods of an
// OpenAPI document.
func writeOperations(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // a fixed contract path
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `yaml:"operationId"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, item := range doc.Paths {
		for method, op := range item {
			switch method {
			case "post", "put", "patch", "delete":
				if op.OperationID == "" {
					t.Fatalf("%s operation without operationId", method)
				}
				out = append(out, op.OperationID)
			}
		}
	}
	slices.Sort(out)
	return out
}
