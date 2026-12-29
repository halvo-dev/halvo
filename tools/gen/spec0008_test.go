package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	activity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type spec0008Operation struct {
	ID, Method, Path, Owner, Request, Response string
	Permission                                 permissions.Permission
	Errors                                     []apierrors.Code
	Status                                     int
	Authenticated                              bool
}

var spec0008Manifest = func() []spec0008Operation {
	text, err := readRepositoryFile("tools/gen/testdata/spec0008-operations.json")
	if err != nil {
		panic(err)
	}
	var entries []spec0008Operation
	if err := json.Unmarshal([]byte(text), &entries); err != nil {
		panic(err)
	}
	return entries
}()
var spec0008Operations = func() map[string]spec0002Operation {
	out := map[string]spec0002Operation{}
	for _, op := range spec0008Manifest {
		out[op.ID] = spec0002Operation{op.Method, op.Path, op.Permission, op.Errors}
	}
	return out
}()
var spec0008ErrorStatuses = map[apierrors.Code]int{"setting_locked": 409, "webhook_header_protected": 422, "setting_invalid": 422, "webhook_limit_reached": 409, "webhook_template_invalid": 422, "webhook_endpoint_refused": 422, "mail_not_configured": 409, "mail_send_failed": 502, "user_not_setup_pending": 409, "webhook_header_unknown": 422}
var spec0008PermissionKeys = []permissions.Permission{"server.activity.read", "server.webhooks.read", "server.webhooks.manage", "admin.audit.read", "admin.activity.ips", "admin.settings.manage", "admin.webhooks.manage", "admin.users.setup"}

// AC: SPEC-0008 AC-01
func TestSPEC0008OperationsAndCatalogs(t *testing.T) {
	if len(spec0008Manifest) != 29 || len(spec0008ErrorStatuses) != 10 || len(spec0008PermissionKeys) != 8 {
		t.Fatal("delta counts")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, op := range spec0008Manifest {
		rules := permissions.OperationRules(op.ID)
		codes, ok := apierrors.OperationErrors(op.ID)
		if len(rules) != 1 || rules[0].Authenticated != op.Authenticated || rules[0].Method != op.Method || rules[0].Path != op.Path || rules[0].Permission != withSpec0010Permission(op.ID, op.Permission) || !ok || !slices.Equal(codes, withSpec0009Errors(op.ID, op.Errors)) {
			t.Errorf("%s generated rule/error drift", op.ID)
		}
		node := operationNode(t, paths, op.ID)
		if !strings.HasPrefix(lookup(node, "description").Value, "SPEC-0008") {
			t.Errorf("%s does not name its spec", op.ID)
		}
		success := lookup(lookup(node, "responses"), fmt.Sprint(op.Status))
		if success == nil {
			t.Fatalf("%s success", op.ID)
		}
		for _, c := range []struct {
			nodeName string
			want     string
		}{{"requestBody", op.Request}, {"response", op.Response}} {
			part := lookup(node, c.nodeName)
			if c.nodeName == "response" {
				part = success
			}
			schema := lookup(lookup(lookup(part, "content"), "application/json"), "schema")
			if c.want != "" && (lookup(schema, "$ref") == nil || lookup(schema, "$ref").Value != componentPrefix+c.want) {
				t.Errorf("%s schema %s", op.ID, c.want)
			}
			if c.want == "" && schema != nil {
				t.Errorf("%s unexpected body", op.ID)
			}
		}
	}
	for code, status := range spec0008ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) {
			t.Errorf("%s status", code)
		}
	}
	for _, p := range spec0008PermissionKeys {
		d, ok := permissions.Describe(p)
		if !ok || d.DescriptionEN == "" || d.DescriptionDE == "" || slices.Contains(d.GrantableTo, "subuser") != strings.HasPrefix(string(p), "server.") {
			t.Errorf("%s metadata", p)
		}
	}
	d, _ := permissions.Describe("admin.users.setup")
	if d.DescriptionEN != "Resend account setup mails." || d.DescriptionDE != "Mails zur Kontoeinrichtung erneut senden." {
		t.Fatal("D47 text")
	}
}

func TestAttackSPEC0008CatalogGrammar(t *testing.T) {
	base := contractText(t, "contracts/activity.yaml")
	var fixtures []struct {
		Name     string
		Mutation map[string]any
	}
	if err := json.Unmarshal([]byte(contractText(t, "tools/gen/testdata/spec0008-invalid-activity.json")), &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, f := range fixtures {
		t.Run(f.Name, func(t *testing.T) {
			var c map[string]any
			if err := json.Unmarshal([]byte(base), &c); err != nil {
				t.Fatal(err)
			}
			first := c["events"].([]any)[0].(map[string]any)
			if name, ok := f.Mutation["name"].(string); ok && strings.HasPrefix(name, "halvo:") {
				for _, candidate := range c["events"].([]any) {
					entry := candidate.(map[string]any)
					if entry["name"] == "halvo:webhook.test" {
						first = entry
						break
					}
				}
			}
			// A valid one-entry control prevents unrelated scope/duplicate errors
			// from masking the individual grammar rule each fixture exercises.
			c["events"] = []any{first}
			control, _ := json.Marshal(c)
			if _, err := parseActivity(bytes.NewReader(control)); err != nil {
				t.Fatalf("invalid fixture control: %v", err)
			}
			if f.Name == "halvo-missing-test-only" {
				delete(first, "test_only")
			}
			for k, v := range f.Mutation {
				switch k {
				case "duplicate":
					c["events"] = append(c["events"].([]any), first)
				case "subject":
					first["subjects"] = []any{v}
				case "property_type":
					first["properties"] = map[string]any{"value": map[string]any{"type": v}}
				case "max_len":
					first["properties"] = map[string]any{"value": map[string]any{"type": "string", "max_len": v}}
				case "property_count":
					props := map[string]any{}
					for i := 0; i < int(v.(float64)); i++ {
						props[fmt.Sprintf("key_%c", 'a'+i)] = map[string]any{"type": "bool"}
					}
					first["properties"] = props
				default:
					first[k] = v
				}
			}
			raw, _ := json.Marshal(c)
			if _, err := parseActivity(bytes.NewReader(raw)); err == nil {
				t.Fatal("invalid catalog accepted")
			}
		})
	}
	entries, err := parseActivity(strings.NewReader(base))
	if err != nil {
		t.Fatal(err)
	}
	// SPEC-0015 D35 (TASK-0350): the generated catalog matches the contract
	// one to one; the catalog size is not pinned to a sum of later deltas.
	if len(entries) < 113 || len(activity.All()) != len(entries) {
		t.Fatal("catalog size")
	}
	for _, e := range entries {
		d, ok := activity.Describe(activity.Name(e.Name))
		if !ok || d.Scope != e.Scope || d.NodeAllowed != e.NodeAllowed || d.EmittedBy != e.EmittedBy || d.DescriptionDE != e.DescriptionDE {
			t.Errorf("generated metadata %s", e.Name)
		}
		if e.Name == "server:console.command" && len(withoutLaterEventChanges(e).Properties) != 2 {
			t.Fatal("raw console property")
		}
		// SPEC-0014 D63 adds the optional restart_decision (TestSPEC0014ActivityDelta).
		if e.Name == "server:crashed" && len(e.Properties) != 4 {
			t.Fatal("raw crash property")
		}
	}
	for _, name := range []activity.Name{activity.ServerConsoleCommand, activity.ServerCrashed} {
		if activity.ValidateProperties(name, map[string]any{"command": "unknown-password", "logs": "https://example.com/?token=unknown"}) == nil {
			t.Fatal("raw text accepted")
		}
	}
}

func TestSPEC0008NormativeCatalog(t *testing.T) {
	var want map[string]struct {
		Scope      string
		EmittedBy  string `json:"emitted_by"`
		Subjects   []string
		Properties map[string]activityProperty
	}
	if err := json.Unmarshal([]byte(contractText(t, "tools/gen/testdata/spec0008-catalog-shapes.json")), &want); err != nil {
		t.Fatal(err)
	}
	entries, err := parseActivity(strings.NewReader(contractText(t, "contracts/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	// SPEC-0015 D35 (TASK-0350): every SPEC-0008 event keeps its normative
	// shape; later events are their specs' to check, so none is listed here.
	byName := map[string]activityEntry{}
	for _, e := range entries {
		byName[e.Name] = e
	}
	for name, w := range want {
		e, ok := byName[name]
		e = withoutLaterEventChanges(e)
		a, _ := json.Marshal(e.Properties)
		b, _ := json.Marshal(w.Properties)
		if !ok || e.Scope != w.Scope || e.EmittedBy != w.EmittedBy || !slices.Equal(e.Subjects, w.Subjects) || !bytes.Equal(a, b) {
			t.Errorf("normative shape drift: %s", name)
		}
	}
}

func TestSPEC0008FixturesAndBudgets(t *testing.T) {
	text := contractText(t, "contracts/activity-fixtures.yaml")
	entries, err := parseActivity(strings.NewReader(contractText(t, "contracts/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseActivityFixtures(strings.NewReader(text), entries); err != nil {
		t.Fatal(err)
	}
	var c struct{ Fixtures []activityFixture }
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&c); err != nil {
		t.Fatal(err)
	}
	for _, f := range c.Fixtures {
		t.Run(f.Name, func(t *testing.T) {
			raw, err := activity.CanonicalJSON(f.Properties)
			if err != nil || len(raw) != f.CanonicalBytes {
				t.Fatalf("canonical runtime bytes %d: %v", len(raw), err)
			}
			e := slices.IndexFunc(entries, func(e activityEntry) bool { return e.Name == f.Event })
			if got := activity.ValidateProperties(activity.Name(f.Event), f.Properties) == nil; e < 0 || got != (validateFixtureProperties(entries[e], fixtureInts(f.Properties)) == nil) {
				t.Errorf("runtime and generator disagree on properties: accepted=%t", got)
			}
			stored, _ := activity.CanonicalJSON(f.StoredEvent)
			ev := fixtureEvent(t, f.StoredEvent)
			envelope, err := activity.CanonicalEnvelope(ev)
			if err != nil || !bytes.Equal(envelope, stored) || len(envelope) != f.EventBytes {
				t.Fatalf("stored_event is not CanonicalEnvelope(Event): %d/%d bytes, %v", len(envelope), f.EventBytes, err)
			}
			wire, _ := json.Marshal(f.NodeEvent)
			node := new(daemonv1.ActivityEvent)
			if err := protojson.Unmarshal(wire, node); err != nil {
				t.Fatal(err)
			}
			if node.GetOccurredAt() == nil || node.GetOccurredAt().AsTime().Format(time.RFC3339Nano) != f.StoredEvent["occurred_at"] || node.GetIp() != f.StoredEvent["ip"] {
				t.Fatal("node fixture must carry the stored timestamp and IP explicitly")
			}
			encoded, err := proto.Marshal(node)
			if err != nil {
				t.Fatal(err)
			}
			decoded := new(daemonv1.ActivityEvent)
			if err := proto.Unmarshal(encoded, decoded); err != nil || !proto.Equal(node, decoded) {
				t.Fatal("protobuf roundtrip")
			}
			if proto.Size(node) != f.WireBytes {
				t.Fatalf("wire bytes %d != %d", proto.Size(node), f.WireBytes)
			}
			if accepted := activity.ValidateEvent(ev) == nil && activity.WithinEventBudget(proto.Size(node)); accepted != f.Valid {
				t.Fatalf("event accepted=%t, fixture valid=%t", accepted, f.Valid)
			}
		})
	}
	paths := slices.Repeat([]string{strings.Repeat("\"\\\n\t\x01", 102) + "aa"}, 20)
	props := map[string]any{"file_count": int64(20), "samples_truncated": true}
	selected := []string{}
	for _, path := range paths {
		candidate := append(append([]string{}, selected...), path)
		props["paths"] = candidate
		raw, err := activity.CanonicalJSON(props)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) <= activity.MaxPropertiesBytes {
			selected = candidate
		}
	}
	props["paths"] = selected
	if len(selected) >= 20 || props["samples_truncated"] != true || activity.ValidateProperties(activity.ServerSftpWrite, props) != nil {
		t.Fatal("worst-case escaping not trimmed")
	}
	if _, err := (activity.ServerConsoleCommandProperties{Length: 12, Source: "websocket"}).Build(); err != nil {
		t.Fatal(err)
	}
	if _, err := (activity.ServerConsoleCommandProperties{Source: strings.Repeat("x", 17)}).Build(); err == nil {
		t.Fatal("typed builder ignores bound")
	}
	goJSON, _ := activity.CanonicalJSON(map[string]any{"s": "<>&\xff"})
	genJSON, _ := activityCanonical(map[string]any{"s": "<>&\xff"})
	if !bytes.Equal(goJSON, genJSON) || bytes.Contains(goJSON, []byte(`\u003c`)) {
		t.Fatal("canonical encoding differs")
	}
	var broken map[string]any
	if err := json.Unmarshal([]byte(text), &broken); err != nil {
		t.Fatal(err)
	}
	broken["fixtures"].([]any)[0].(map[string]any)["canonical_bytes"] = 1
	bad, _ := json.Marshal(broken)
	if _, err := parseActivityFixtures(bytes.NewReader(bad), entries); err == nil {
		t.Fatal("bad fixture accepted")
	}
}

func TestAttackSPEC0008ListJSONShape(t *testing.T) {
	properties, err := (activity.ServerSftpWriteProperties{Paths: []string{}}).Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{[]string(nil), []any(nil)} {
		properties["paths"] = value
		if err := activity.ValidateProperties(activity.ServerSftpWrite, properties); err == nil {
			t.Fatalf("accepted %T nil slice, which serializes as JSON null", value)
		}
	}
	for _, value := range []any{[]string{}, []any{}} {
		properties["paths"] = value
		if err := activity.ValidateProperties(activity.ServerSftpWrite, properties); err != nil {
			t.Fatalf("empty %T array must remain valid: %v", value, err)
		}
	}
}

func TestAttackSPEC0008PropertiesJSONObject(t *testing.T) {
	if err := activity.ValidateProperties(activity.AuthLogout, map[string]any{}); err != nil {
		t.Fatalf("empty properties object must remain valid: %v", err)
	}
	if err := activity.ValidateProperties(activity.AuthLogout, nil); err == nil {
		t.Fatal("accepted nil properties map, which serializes as JSON null")
	}
}

// AC: SPEC-0008 AC-01
func TestSPEC0008Settings(t *testing.T) {
	text := contractText(t, "contracts/settings.yaml")
	entries, err := parseSettings(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	// SPEC-0009 D84 adds its keys (TestSPEC0009SettingsRootOnly).
	// SPEC-0015 D35 (TASK-0350): not pinned to a sum of later deltas.
	if len(entries) < 19 || len(settings.All()) != len(entries) {
		t.Fatal("setting count")
	}
	for _, e := range entries {
		d, ok := settings.Describe(settings.Key(e.Key))
		if !ok || d.Secret != e.Sensitive || d.Env != e.Env {
			t.Errorf("metadata %s", e.Key)
		}
	}
	for _, mutate := range []func(map[string]any){
		func(e map[string]any) { e["type"] = "secret" }, func(e map[string]any) { e["default"] = "wrong" }, func(e map[string]any) { e["min"] = 4000 }, func(e map[string]any) { e["env"] = "HOME" },
	} {
		var c map[string]any
		if err := json.Unmarshal([]byte(text), &c); err != nil {
			t.Fatal(err)
		}
		mutate(c["settings"].([]any)[0].(map[string]any))
		raw, _ := json.Marshal(c)
		if _, err := parseSettings(bytes.NewReader(raw)); err == nil {
			t.Fatal("invalid setting accepted")
		}
	}
}

func TestAttackSPEC0008ConfidentialSchemas(t *testing.T) {
	s := componentSchemas(t, "contracts/openapi/panel.yaml")
	for _, schema := range []string{"Webhook", "WebhookCreated", "WebhookHeader", "WebhookDelivery"} {
		props := lookup(lookup(s, schema), "properties")
		if lookup(props, "endpoint") != nil || lookup(props, "value") != nil {
			t.Errorf("%s leaks a value", schema)
		}
	}
	for _, schema := range []string{"WebhookCreate", "WebhookUpdate"} {
		p := lookup(lookup(lookup(s, schema), "properties"), "endpoint")
		if lookup(p, "writeOnly").Value != "true" {
			t.Fatal("endpoint must be write-only")
		}
	}
	closedObject(t, s, "WebhookHeader", "name has_value", "name has_value")
	// Closed objects cannot be extended with allOf: the base would reject
	// secret while the extension would reject every base field.
	created := lookup(s, "WebhookCreated")
	if lookup(created, "allOf") != nil || lookup(created, "additionalProperties").Value != "false" {
		t.Fatal("WebhookCreated must be one valid closed read model")
	}
	createdProperties := lookup(created, "properties")
	webhookProperties := lookup(lookup(s, "Webhook"), "properties")
	if len(createdProperties.Content) != len(webhookProperties.Content)+2 || !slices.Contains(names(lookup(created, "required")), "secret") {
		t.Fatal("WebhookCreated must contain exactly Webhook plus the once-only secret")
	}
	for i := 0; i < len(webhookProperties.Content); i += 2 {
		field := webhookProperties.Content[i].Value
		if lookup(createdProperties, field) == nil {
			t.Errorf("WebhookCreated lacks read field %s", field)
		}
	}
	for _, schema := range []string{"WebhookHeaderKeep", "WebhookHeaderValue"} {
		if lookup(lookup(s, schema), "additionalProperties").Value != "false" {
			t.Fatal("exclusive header update required")
		}
	}
	branches := lookup(lookup(s, "WebhookHeaderPatch"), "oneOf")
	if branches == nil || len(branches.Content) != 3 || lookup(branches.Content[2], "type").Value != "null" {
		t.Fatal("keep/value/null branches")
	}
	headers := lookup(lookup(lookup(s, "WebhookUpdate"), "properties"), "headers")
	if lookup(headers, "maxProperties").Value != "32" || lookup(lookup(headers, "propertyNames"), "maxLength").Value != "64" || lookup(lookup(headers, "additionalProperties"), "$ref").Value != componentPrefix+"WebhookHeaderPatch" {
		t.Fatal("D48 needs a bounded map of the exclusive keep/value/null union")
	}
	keep := lookup(lookup(lookup(s, "WebhookHeaderKeep"), "properties"), "keep")
	if values := lookup(keep, "enum"); values == nil || len(values.Content) != 1 || values.Content[0].Value != "true" {
		t.Fatal("keep must be literal true")
	}
	secret := lookup(lookup(lookup(s, "SecretSetting"), "properties"), "value")
	if lookup(secret, "type").Value != "null" {
		t.Fatal("secret setting returned")
	}
	values := lookup(lookup(lookup(lookup(s, "SettingsUpdate"), "properties"), "values"), "properties")
	if lookup(lookup(values, "mail.password"), "writeOnly").Value != "true" {
		t.Fatal("secret setting must be write-only")
	}
}

func TestSPEC0008HeaderPatchWireFormat(t *testing.T) {
	var absent, present openapi.WebhookUpdate
	if err := json.Unmarshal([]byte(`{}`), &absent); err != nil || absent.Headers != nil {
		t.Fatal("absent headers must stay absent")
	}
	raw := []byte(`{"headers":{"X-Keep":{"keep":true},"X-Replace":{"value":"new value"},"X-Delete":null}}`)
	if err := json.Unmarshal(raw, &present); err != nil || present.Headers == nil {
		t.Fatalf("decode patch: %v", err)
	}
	if (*present.Headers)["X-Delete"] != nil || (*present.Headers)["X-Keep"] == nil || (*present.Headers)["X-Replace"] == nil {
		t.Fatal("keep/replace/delete presence lost")
	}
	encoded, err := json.Marshal(present)
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	a, _ := activity.CanonicalJSON(want)
	b, _ := activity.CanonicalJSON(got)
	if !bytes.Equal(a, b) {
		t.Fatalf("header patch changed: %s", encoded)
	}
}

// AC: SPEC-0008 AC-01
func TestSPEC0008NodeLinkNumbers(t *testing.T) {
	fd := daemonv1.File_halvo_daemon_v1_node_link_proto
	for message, fields := range map[string]map[string]protoreflect.FieldNumber{
		"ConnectRequest": {"activity_batch": 7, "operation_event": 20, "backups_dir_usage": 21}, "ConnectResponse": {"activity_ack": 4, "operation_event_ack": 20},
		"ActivityBatch": {"epoch": 1, "events": 2, "dropped": 3, "first_seq": 4, "pruned_through": 5}, "ActivityAck": {"epoch": 1, "seq": 2, "rejected_seqs": 3},
		"ActivityEvent":    {"seq": 1, "event": 2, "server_id": 3, "user_id": 4, "occurred_at": 5, "ip": 6, "count": 8, "properties": 9},
		"ActivityProperty": {"key": 1, "s": 2, "i": 3, "b": 4, "list": 5}, "StringList": {"values": 1},
		"NodeSettings": {"settings_revision": 13}, "Command": {"apply_node_settings": 39}, "CommandResult": {"node_settings": 13}, "RestoreOutcome": {"skipped_absolute_symlinks": 4, "skipped_sample": 5},
	} {
		m := fd.Messages().ByName(protoreflect.Name(message))
		for field, n := range fields {
			f := m.Fields().ByName(protoreflect.Name(field))
			if f == nil || f.Number() != n {
				t.Errorf("%s.%s != %d", message, field, n)
			}
		}
	}
	if !fd.Messages().ByName("ActivityEvent").ReservedRanges().Has(7) {
		t.Fatal("raw text field 7 must be reserved")
	}
	before := &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ActivityBatch{ActivityBatch: &daemonv1.ActivityBatch{Epoch: 3, FirstSeq: 100, PrunedThrough: 99, Events: []*daemonv1.ActivityEvent{{Seq: 100, Event: "server:crashed"}}}}}
	raw, err := proto.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	after := new(daemonv1.ConnectRequest)
	if err := proto.Unmarshal(raw, after); err != nil || !proto.Equal(before, after) {
		t.Fatal("stream roundtrip")
	}
}

func TestSPEC0008GeneratedIDValidation(t *testing.T) {
	node, egg, cmd := ids.New(ids.Node), ids.New(ids.Egg), ids.New(ids.Command)
	if _, err := (activity.AdminServerCreateProperties{CommandId: cmd, NodeId: node, EggId: egg}).Build(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{egg, node + "x", strings.Replace(node, "node_", "node_O", 1), "node_01jd6x1q3h08r9e3t5x4mbz7kq", "node_01jd6x1q3hf8r0e3t5x4mbz7kq"} {
		if activity.ValidateProperties(activity.AdminServerCreate, map[string]any{"command_id": cmd, "node_id": bad, "egg_id": egg}) == nil {
			t.Errorf("invalid ID accepted: %s", bad)
		}
	}
}

type activityRecorderFunc func(context.Context, pgx.Tx, activity.Event, ...activity.RecordOption) error

func (f activityRecorderFunc) Record(ctx context.Context, tx pgx.Tx, ev activity.Event, opts ...activity.RecordOption) error {
	return f(ctx, tx, ev, opts...)
}

// AC: SPEC-0008 AC-01
func TestSPEC0008RecorderContract(t *testing.T) {
	properties, err := (activity.ServerSubuserCreateProperties{PermissionCount: 3}).Build()
	if err != nil {
		t.Fatal(err)
	}
	called := false
	var recorder activity.Recorder = activityRecorderFunc(func(ctx context.Context, tx pgx.Tx, ev activity.Event, opts ...activity.RecordOption) error {
		called = true
		if ctx == nil || tx != nil || ev.Name != activity.ServerSubuserCreate || ev.Actor.Kind != activity.UserActor || len(ev.Subjects) != 3 || len(opts) != 1 || !opts[0].SuppressesMail() {
			t.Fatal("Recorder signature, event fields or WithoutMail option lost")
		}
		return activity.ValidateProperties(ev.Name, ev.Properties)
	})
	if (activity.RecordOption{}).SuppressesMail() {
		t.Fatal("mail must be enabled by default")
	}
	err = recorder.Record(context.Background(), nil, activity.Event{
		Name: activity.ServerSubuserCreate, Actor: activity.Actor{Kind: activity.UserActor, ID: ids.New(ids.User)},
		Subjects:   []activity.Subject{{Type: "server", ID: ids.New(ids.Server)}, {Type: "user", ID: ids.New(ids.User)}, {Type: "subuser", ID: ids.New(ids.Subuser)}},
		Properties: properties,
	}, activity.WithoutMail())
	if err != nil || !called {
		t.Fatalf("record: called=%t, error=%v", called, err)
	}
}

func TestSPEC0008ReadinessDecisions(t *testing.T) {
	for _, name := range []activity.Name{activity.ServerPowerStart, activity.ServerPowerStop, activity.ServerPowerRestart, activity.ServerPowerKill} {
		cmd := ids.New(ids.Command)
		if activity.ValidateProperties(name, map[string]any{"command_id": cmd, "source": "websocket"}) == nil || activity.ValidateProperties(name, map[string]any{"command_id": cmd, "source": "schedule"}) != nil {
			t.Errorf("%s source enum", name)
		}
	}
	if activity.ValidateProperties(activity.ServerCrashed, map[string]any{"exit_code": int64(1), "exit_reason": "unknown", "buffered_line_count": int64(0)}) == nil {
		t.Fatal("unknown crash reason accepted")
	}
	if _, err := (activity.ServerBackupRestoreCompleteProperties{SkippedAbsoluteSymlinks: 2}).Build(); err != nil {
		t.Fatal(err)
	}
	codes, ok := apierrors.OperationErrors("testMail")
	if !ok || slices.Contains(codes, apierrors.MailSendFailed) || !slices.Contains(codes, apierrors.MailNotConfigured) {
		t.Fatal("testMail must return send failures in its 200 result, not as HTTP 502")
	}
	d, ok := apierrors.Describe(apierrors.MailSendFailed)
	if !ok || d.Type != "urn:halvo:problem:mail_send_failed" || d.Status != 502 {
		t.Fatal("mail_send_failed must remain in the catalog for result/outbox URNs")
	}
	s := componentSchemas(t, "contracts/openapi/panel.yaml")
	errorType := lookup(lookup(lookup(s, "MailTestResult"), "properties"), "error_type")
	if lookup(errorType, "$ref").Value != componentPrefix+"NullableProblemType" {
		t.Fatal("test-mail result must use the bounded nullable D62 URN")
	}
	identity := lookup(lookup(s, "ServerActivityUserIdentity"), "oneOf")
	if identity == nil || len(identity.Content) != 2 || lookup(identity.Content[1], "type").Value != "null" || strings.Contains(lookup(identity.Content[0], "pattern").Value, "usr_") {
		t.Fatal("server user projection must not expose global user IDs")
	}
	pattern := lookup(identity.Content[0], "pattern").Value
	if !strings.Contains(pattern, "sub_") || !strings.Contains(pattern, "owner") {
		t.Fatal("server identity projection must allow membership IDs and the owner marker")
	}
}

// AC: SPEC-0008 AC-01
func TestSPEC0008TSLabelsAndFixtures(t *testing.T) {
	entries, err := parseActivity(strings.NewReader(contractText(t, "contracts/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	fixtures, err := parseActivityFixtures(strings.NewReader(contractText(t, "contracts/activity-fixtures.yaml")), entries)
	if err != nil {
		t.Fatal(err)
	}
	ts := contractText(t, "web/api-client/src/activity.ts")
	if !bytes.Equal(renderActivityTS(entries, fixtures), []byte(ts)) {
		t.Fatal("published TypeScript catalog/fixtures differ from generation")
	}
	readExport := func(name string) []byte {
		t.Helper()
		start := strings.Index(ts, "export const "+name+" = ")
		if start < 0 {
			t.Fatalf("missing TS export %s", name)
		}
		start += len("export const " + name + " = ")
		end := strings.Index(ts[start:], " as const;")
		if end < 0 {
			t.Fatalf("unterminated TS export %s", name)
		}
		return []byte(ts[start : start+end])
	}
	var labels []activityEntry
	if err := json.Unmarshal(readExport("activityCatalog"), &labels); err != nil {
		t.Fatal(err)
	}
	if len(labels) != len(entries) {
		t.Fatal("missing TS labels")
	}
	for i, entry := range entries {
		if labels[i].Name != entry.Name || labels[i].DescriptionEN != entry.DescriptionEN || labels[i].DescriptionDE != entry.DescriptionDE {
			t.Errorf("label drift: %s", entry.Name)
		}
	}
	var source, exported any
	if err := json.Unmarshal([]byte(contractText(t, "contracts/activity-fixtures.yaml")), &source); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(readExport("activityFixtures"), &exported); err != nil {
		t.Fatal(err)
	}
	a, _ := activity.CanonicalJSON(source)
	b, _ := activity.CanonicalJSON(exported)
	if !bytes.Equal(a, b) {
		t.Fatal("TS fixture properties, envelopes or exact-byte expectations differ")
	}
}

func TestAttackSPEC0008FrozenBaseline(t *testing.T) {
	var hashes map[string]string
	if err := json.Unmarshal([]byte(contractText(t, "tools/gen/testdata/spec0007-baseline-hashes.json")), &hashes); err != nil {
		t.Fatal(err)
	}
	for file, want := range hashes {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, "tools/gen/breaking-spec0007/"+file)))); got != want {
			t.Errorf("baseline changed: %s", file)
		}
	}
	base, err := loadBaseline(realInputs(t).spec0007)
	if err != nil {
		t.Fatal(err)
	}
	current, err := loadBaseline(baselineInputs{strings.NewReader(contractText(t, "contracts/openapi/panel.yaml")), strings.NewReader(contractText(t, "contracts/errors.yaml")), strings.NewReader(contractText(t, "contracts/permissions.yaml"))})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkAdditive(base, current); err != nil {
		t.Fatal(err)
	}
	current.operations[firstBaselineOperation(t, base, current)].Permission = "server.activity.read"
	if checkAdditive(base, current) == nil {
		t.Fatal("baseline permission mutation accepted")
	}
}
