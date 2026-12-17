package main

import (
	"encoding/json"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	activity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/proto"
)

// fixtureEvent rebuilds the recording input from a stored_event vector, so the
// fixtures and activity.Event provably share every name and field (D53, N5).
func fixtureEvent(t *testing.T, stored map[string]any) activity.Event {
	t.Helper()
	str := func(v any) string {
		s, _ := v.(string)
		return s
	}
	stamp := func(v any) time.Time {
		if v == nil {
			return time.Time{}
		}
		at, err := time.Parse(time.RFC3339Nano, str(v))
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	actor := stored["actor"].(map[string]any)
	ev := activity.Event{
		Name:           activity.Name(str(stored["event"])),
		Actor:          activity.Actor{Kind: activity.ActorKind(str(actor["kind"])), ID: str(actor["id"]), IsAdmin: actor["is_admin"] == true},
		Subjects:       []activity.Subject{},
		Properties:     map[string]any{},
		OccurredAt:     stamp(stored["occurred_at"]),
		UserAgent:      str(stored["user_agent"]),
		BatchID:        str(stored["batch_id"]),
		ServerID:       str(stored["server_id"]),
		ReportedByNode: stored["reported_by_node"] == true,
		ReceivedAt:     stamp(stored["received_at"]),
		ClockAdjusted:  stored["clock_adjusted"] == true,
	}
	if ip := str(stored["ip"]); ip != "" {
		ev.IP = netip.MustParseAddr(ip)
	}
	for _, s := range stored["subjects"].([]any) {
		m := s.(map[string]any)
		ev.Subjects = append(ev.Subjects, activity.Subject{Type: str(m["type"]), ID: str(m["id"])})
	}
	for k, v := range stored["properties"].(map[string]any) {
		if n, ok := v.(json.Number); ok {
			i, err := n.Int64()
			if err != nil {
				t.Fatal(err)
			}
			v = i
		}
		ev.Properties[k] = v
	}
	return ev
}

func validRecordedEvent(t *testing.T) activity.Event {
	t.Helper()
	properties, err := (activity.ServerSftpWriteProperties{FileCount: 1, Paths: []string{"plugins/a.jar"}}).Build()
	if err != nil {
		t.Fatal(err)
	}
	server := ids.New(ids.Server)
	return activity.Event{
		Name: activity.ServerSftpWrite, Actor: activity.Actor{Kind: activity.UserActor, ID: ids.New(ids.User)},
		Subjects: []activity.Subject{{Type: "server", ID: server}}, Properties: properties, ServerID: server,
		OccurredAt: time.Date(2026, 11, 24, 12, 0, 0, 123456789, time.FixedZone("x", 3600)), ReportedByNode: true,
	}
}

// D53/N5: one measuring function at the exact 16 KiB boundary.
func TestSPEC0008CanonicalEnvelopeBoundary(t *testing.T) {
	ev := validRecordedEvent(t)
	if err := activity.ValidateEvent(ev); err != nil {
		t.Fatal(err)
	}
	raw, err := activity.CanonicalEnvelope(ev)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := checkStoredEnvelopeShape(decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["occurred_at"] != "2026-11-24T11:00:00.123456Z" || decoded["ip"] != nil || decoded["user_agent"] != nil || decoded["received_at"] != nil {
		t.Fatalf("UTC microsecond timestamps and null optionals: %s", raw)
	}
	// The budget function decides at exactly 16384/16385, for the canonical
	// envelope and for the protobuf ActivityEvent alike (D53).
	for size, want := range map[int]bool{0: true, activity.MaxEventBytes: true, activity.MaxEventBytes + 1: false, -1: false} {
		if activity.WithinEventBudget(size) != want {
			t.Errorf("WithinEventBudget(%d) != %t", size, want)
		}
	}
	// Exact-size blobs are only reachable with out-of-schema values; the
	// Recorder refuses the oversized field before the budget would.
	base := len(raw)
	for _, size := range []int{activity.MaxEventBytes, activity.MaxEventBytes + 1} {
		oversized := ev
		oversized.BatchID = strings.Repeat("b", size-base+len("null")-len(`""`))
		blob, _ := activity.CanonicalEnvelope(oversized)
		if len(blob) != size || activity.WithinEventBudget(len(blob)) != (size == activity.MaxEventBytes) || activity.ValidateEvent(oversized) == nil {
			t.Fatalf("%d-byte envelope: budget or batch_id bound", size)
		}
		wire := &daemonv1.ActivityEvent{Seq: 1, Event: string(activity.ServerSftpWrite)}
		wire.Properties = []*daemonv1.ActivityProperty{{Key: "paths", Value: &daemonv1.ActivityProperty_S{S: ""}}}
		for n := size; proto.Size(wire) != size && n > 0; n -= proto.Size(wire) - size {
			wire.Properties[0].Value = &daemonv1.ActivityProperty_S{S: strings.Repeat("w", n)}
		}
		if proto.Size(wire) != size || activity.WithinEventBudget(proto.Size(wire)) != (size == activity.MaxEventBytes) {
			t.Fatalf("%d-byte wire event: %d", size, proto.Size(wire))
		}
	}
}

// R1: with every field at its bound, every catalog event stays within the
// 16 KiB budget, so no in-schema event depends on the envelope check.
func TestSPEC0008EnvelopeBudgetHoldsAtMaximum(t *testing.T) {
	at := time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)
	worst := 0
	for _, name := range activity.All() {
		d, _ := activity.Describe(name)
		// Upper bound of the canonical properties: every string escaped at 6
		// bytes per input byte (\u0001), enums at their longest value, ints at
		// 20 digits, capped by the 12288-byte properties budget.
		props := 2
		for key, p := range d.Properties {
			props += len(key) + 4
			switch p.Type {
			case "string":
				n := 6 * p.MaxLen
				if len(p.Values) > 0 {
					n = 0
					for _, v := range p.Values {
						n = max(n, len(v))
					}
				}
				props += n + 2
			case "id":
				props += len(p.Prefix) + 29
			case "int":
				props += 20
			case "bool":
				props += 5
			case "string_list":
				props += 2 + p.MaxItems*(6*p.MaxLen+3)
			}
		}
		props = min(props, activity.MaxPropertiesBytes)
		subject, longest := "", 0
		for _, s := range d.Subjects {
			prefix, _ := activity.SubjectPrefix(s)
			if len(s)+len(prefix) > longest {
				subject, longest = s, len(s)+len(prefix)
			}
		}
		prefix, _ := activity.SubjectPrefix(subject)
		subjects := slices.Repeat([]activity.Subject{{Type: subject, ID: prefix + "_" + strings.Repeat("0", 27)}}, activity.MaxSubjects)
		zone := strings.Repeat("\x01", activity.MaxIPBytes-len("fe80::1%"))
		ev := activity.Event{
			Name: name, Actor: activity.Actor{Kind: activity.APIKeyActor, ID: "key_" + strings.Repeat("0", 27)}, Subjects: subjects,
			Properties: map[string]any{}, OccurredAt: at, ReceivedAt: at, IP: netip.MustParseAddr("fe80::1%" + zone),
			UserAgent: strings.Repeat("\\", activity.MaxUserAgentBytes), BatchID: strings.Repeat("\x01", activity.MaxBatchIDBytes),
			ServerID: "srv_" + strings.Repeat("0", 27),
		}
		raw, err := activity.CanonicalEnvelope(ev)
		if err != nil {
			t.Fatal(err)
		}
		total := len(raw) - len("{}") + props
		worst = max(worst, total)
		if !activity.WithinEventBudget(total) {
			t.Errorf("%s: bounded maximum %d exceeds the event budget", name, total)
		}
	}
	t.Logf("largest bounded envelope upper bound: %d bytes", worst)
}

func TestAttackSPEC0008ValidateEvent(t *testing.T) {
	test, err := (activity.HalvoWebhookTestProperties{WebhookId: ids.New(ids.Webhook)}).Build()
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*activity.Event){
		"test-only event": func(e *activity.Event) { e.Name, e.Properties = activity.HalvoWebhookTest, test },
		"node reports panel event": func(e *activity.Event) {
			e.Name, e.Properties = activity.ServerSettingsRename, map[string]any{"old_name": "a", "new_name": "b"}
		},
		"unknown actor kind":   func(e *activity.Event) { e.Actor.Kind = "root" },
		"actor prefix":         func(e *activity.Event) { e.Actor.ID = ids.New(ids.Server) },
		"system actor with ID": func(e *activity.Event) { e.Actor = activity.Actor{Kind: activity.SystemActor, ID: ids.New(ids.User)} },
		"foreign subject type": func(e *activity.Event) {
			e.Subjects = append(e.Subjects, activity.Subject{Type: "backup", ID: ids.New(ids.Backup)})
		},
		"subject prefix":                  func(e *activity.Event) { e.Subjects[0].ID = ids.New(ids.User) },
		"too many subjects":               func(e *activity.Event) { e.Subjects = slices.Repeat(e.Subjects, activity.MaxSubjects+1) },
		"server event without server ID":  func(e *activity.Event) { e.ServerID = "" },
		"zero occurred_at":                func(e *activity.Event) { e.OccurredAt = time.Time{} },
		"long user agent":                 func(e *activity.Event) { e.UserAgent = strings.Repeat("a", activity.MaxUserAgentBytes+1) },
		"NUL in user agent":               func(e *activity.Event) { e.UserAgent = "curl\x00" },
		"NUL in batch ID":                 func(e *activity.Event) { e.BatchID = "b\x00" },
		"NUL in path":                     func(e *activity.Event) { e.Properties["paths"] = []string{"a\x00b"} },
		"nil properties":                  func(e *activity.Event) { e.Properties = nil },
		"batch ID over 64 bytes":          func(e *activity.Event) { e.BatchID = strings.Repeat("b", activity.MaxBatchIDBytes+1) },
		"invalid UTF-8 user agent":        func(e *activity.Event) { e.UserAgent = "curl\xff" },
		"control character in user agent": func(e *activity.Event) { e.UserAgent = "curl\x01" },
		"IP over 45 bytes":                func(e *activity.Event) { e.IP = netip.MustParseAddr("fe80::1%" + strings.Repeat("z", 40)) },
		"node console source schedule": func(e *activity.Event) {
			e.Name, e.Subjects, e.Properties = activity.ServerConsoleCommand, e.Subjects[:1], map[string]any{"length": int64(4), "source": "schedule"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ev := validRecordedEvent(t)
			mutate(&ev)
			if activity.ValidateEvent(ev) == nil {
				t.Fatal("accepted")
			}
		})
	}
	// D9: the node reports console commands only from the websocket; the panel
	// records scheduled and HTTP commands itself.
	for _, c := range []struct {
		source string
		node   bool
	}{{"websocket", true}, {"schedule", false}, {"api", false}, {"websocket", false}} {
		ev := validRecordedEvent(t)
		ev.Name, ev.ReportedByNode, ev.Properties = activity.ServerConsoleCommand, c.node, map[string]any{"length": int64(4), "source": c.source}
		if err := activity.ValidateEvent(ev); err != nil {
			t.Errorf("console source %s node=%t refused: %v", c.source, c.node, err)
		}
	}
	ev := validRecordedEvent(t)
	ev.Name, ev.ReportedByNode, ev.Properties = activity.ServerConsoleCommand, true, map[string]any{"length": int64(4), "source": "api"}
	if err := activity.ValidateEvent(ev); err == nil {
		t.Fatal("a node must not report a panel HTTP console command")
	}
	ev = validRecordedEvent(t)
	ev.UserAgent, ev.BatchID = "Mozilla/5.0\t(X11) "+strings.Repeat("\u00e4", 100), strings.Repeat("b", activity.MaxBatchIDBytes)
	if err := activity.ValidateEvent(ev); err != nil {
		t.Fatalf("bounded user agent and batch ID refused: %v", err)
	}
	// U+0000 in jsonb/text is refused in every string-typed property (D59).
	for _, props := range []map[string]any{{"old_name": "a\x00", "new_name": "b"}} {
		if activity.ValidateProperties(activity.ServerSettingsRename, props) == nil {
			t.Fatal("NUL string property accepted")
		}
	}
	if activity.ValidateProperties(activity.AdminServerCreate, map[string]any{"node_id": ids.New(ids.Node) + "\x00", "egg_id": ids.New(ids.Egg)}) == nil {
		t.Fatal("NUL ID property accepted")
	}
	for typ, prefix := range activitySubjectPrefixes {
		if got, ok := activity.SubjectPrefix(typ); !ok || got != string(prefix) || !slices.Contains(ids.Prefixes(), prefix) {
			t.Errorf("subject prefix %s", typ)
		}
	}
}

// D24: the template allowlist is generated for Go and TS from the catalog.
func TestSPEC0008TemplatePlaceholders(t *testing.T) {
	entries, err := parseActivity(strings.NewReader(contractText(t, "contracts/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	ts := contractText(t, "web/api-client/src/activity.ts")
	start := strings.Index(ts, "export const activityTemplatePlaceholders = ")
	end := strings.LastIndex(ts, " as const satisfies Record<ActivityName, readonly string[]>;")
	if start < 0 || end < start {
		t.Fatal("missing TS placeholder export")
	}
	var exported map[string][]string
	if err := json.Unmarshal([]byte(ts[start+len("export const activityTemplatePlaceholders = "):end]), &exported); err != nil {
		t.Fatal(err)
	}
	if len(exported) != len(entries) {
		t.Fatal("TS placeholders do not cover the catalog")
	}
	for _, e := range entries {
		want := []string{"event", "occurred_at", "actor.kind", "actor.id", "server.id", "server.name"}
		for _, k := range sortedActivityKeys(e.Properties) {
			want = append(want, "properties."+k)
		}
		got, ok := activity.TemplatePlaceholders(activity.Name(e.Name))
		if !ok || !slices.Equal(got, want) || !slices.Equal(exported[e.Name], want) {
			t.Errorf("%s placeholders: go %v, ts %v", e.Name, got, exported[e.Name])
		}
	}
	if _, ok := activity.TemplatePlaceholders("server:unknown"); ok {
		t.Fatal("unknown event has placeholders")
	}
}

// D56/D59: every SPEC-0008 write operation has an event or is not recorded.
func TestSPEC0008ClosedWriteSet(t *testing.T) {
	c, err := parseActivityCatalog(strings.NewReader(contractText(t, "contracts/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.NotRecorded, activity.NotRecorded()) {
		t.Fatal("generated not_recorded drift")
	}
	panelOps := map[string]string{}
	for _, file := range []string{"contracts/openapi/panel.yaml", "contracts/openapi/daemon.yaml"} {
		paths := lookup(loadPanel(t, file), "paths")
		for i := 0; i < len(paths.Content); i += 2 {
			item := paths.Content[i+1]
			for j := 0; j < len(item.Content); j += 2 {
				if id, ok := stringValue(lookup(item.Content[j+1], "operationId")); ok {
					panelOps[id] = strings.ToUpper(item.Content[j].Value)
				}
			}
		}
	}
	for _, id := range c.NotRecorded {
		if _, ok := panelOps[id]; !ok {
			t.Errorf("not_recorded names unknown operation %s", id)
		}
	}
	recordedBy := map[string][]activity.Name{
		"updateSettings": {activity.AdminSettingsUpdate}, "requestPasswordReset": {activity.AccountPasswordResetRequest},
		"confirmPasswordReset": {activity.AccountPasswordReset}, "setupAccount": {activity.AccountSetup},
		"resendAdminAccountSetup": {activity.AdminUserSetupResend},
		"createAdminWebhook":      {activity.AdminWebhookCreate}, "updateAdminWebhook": {activity.AdminWebhookUpdate}, "deleteAdminWebhook": {activity.AdminWebhookDelete},
		"rotateAdminWebhookSecret": {activity.AdminWebhookRotateSecret},
		"createServerWebhook":      {activity.ServerWebhookCreate}, "updateServerWebhook": {activity.ServerWebhookUpdate}, "deleteServerWebhook": {activity.ServerWebhookDelete},
		"rotateServerWebhookSecret": {activity.ServerWebhookRotateSecret},
	}
	for _, op := range spec0008Manifest {
		if op.Method == "GET" {
			continue
		}
		events, recorded := recordedBy[op.ID]
		if recorded == slices.Contains(c.NotRecorded, op.ID) {
			t.Errorf("%s must have exactly one of an event or a not_recorded entry", op.ID)
		}
		for _, name := range events {
			if d, ok := activity.Describe(name); !ok || d.TestOnly {
				t.Errorf("%s records unknown event %s", op.ID, name)
			}
		}
	}
	for _, name := range []activity.Name{activity.AdminWebhookRotateSecret, activity.ServerWebhookRotateSecret} {
		if _, err := (activity.AdminWebhookRotateSecretProperties{SecretVersion: 2}).Build(); err != nil || activity.ValidateProperties(name, map[string]any{"secret_version": int64(2)}) != nil {
			t.Errorf("%s secret_version", name)
		}
	}
	for _, bad := range [][]string{{"b", "a"}, {"a", "a"}, {"Bad"}, {}} {
		var raw map[string]any
		if err := json.Unmarshal([]byte(contractText(t, "contracts/activity.yaml")), &raw); err != nil {
			t.Fatal(err)
		}
		raw["not_recorded"] = bad
		data, _ := json.Marshal(raw)
		if _, err := parseActivityCatalog(strings.NewReader(string(data))); err == nil {
			t.Errorf("not_recorded %v accepted", bad)
		}
	}
}

func schemaPattern(t *testing.T, n *yaml.Node) *regexp.Regexp {
	t.Helper()
	p, ok := stringValue(lookup(n, "pattern"))
	if !ok {
		return nil
	}
	re, err := regexp.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	return re
}

// F2/F3/F5/F8: server projection, wire contract, bounded filters, closed reasons.
func TestAttackSPEC0008ProjectionAndWireSchemas(t *testing.T) {
	s := componentSchemas(t, "contracts/openapi/panel.yaml")
	usr, sub, srv := ids.New(ids.User), ids.New(ids.Subuser), ids.New(ids.Server)
	for _, c := range []struct{ schema, field string }{
		{"ServerActivityActor", "id"}, {"ServerActivitySubject", "id"}, {"ServerWebhookPayloadActor", "id"}, {"ServerWebhookPayloadSubject", "id"},
	} {
		re := schemaPattern(t, lookup(lookup(lookup(s, c.schema), "properties"), c.field))
		if re == nil || re.MatchString(usr) || !re.MatchString(sub) || !re.MatchString("owner") {
			t.Errorf("%s.%s must admit sub_/owner and refuse usr_", c.schema, c.field)
		}
	}
	if re := schemaPattern(t, lookup(lookup(lookup(s, "ServerActivitySubject"), "properties"), "id")); !re.MatchString(srv) {
		t.Error("server subjects keep their resource IDs")
	}
	closedObject(t, s, "ServerActivityEvent", "id occurred_at event actor subjects properties ip batch_id reported_by_node", "id occurred_at event actor subjects properties ip batch_id reported_by_node")
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	ref := func(n *yaml.Node) string {
		v, _ := stringValue(lookup(n, "$ref"))
		return strings.TrimPrefix(v, componentPrefix)
	}
	response := lookup(lookup(lookup(lookup(lookup(operationNode(t, paths, "listServerActivity"), "responses"), "200"), "content"), "application/json"), "schema")
	if ref(response) != "ServerActivityList" || ref(lookup(lookup(lookup(lookup(s, "ServerActivityList"), "properties"), "data"), "items")) != "ServerActivityEvent" {
		t.Fatal("server activity must use the D4 projection schema")
	}
	for _, schema := range []string{"ServerActivityEvent", "ServerWebhookPayload"} {
		props := lookup(lookup(s, schema), "properties")
		if !strings.HasPrefix(ref(lookup(props, "actor")), "Server") {
			t.Errorf("%s actor is not projected", schema)
		}
	}
	// Admin filters are typed, never open strings.
	params := map[string]*yaml.Node{}
	for _, p := range lookup(operationNode(t, paths, "listAdminActivity"), "parameters").Content {
		params[lookup(p, "name").Value] = lookup(p, "schema")
	}
	for name, want := range map[string]string{"event": "ActivityName", "actor_id": "ActivityGlobalID", "subject_type": "ActivitySubjectType", "subject_id": "ActivityGlobalID", "server_id": "ServerID"} {
		if ref(params[name]) != want {
			t.Errorf("filter %s = %q", name, ref(params[name]))
		}
	}
	if names(lookup(params["scope"], "enum")) == nil || len(lookup(params["scope"], "enum").Content) != 3 {
		t.Error("scope filter must be the scope enum")
	}
	// D25/D46 (6)/D50/D59 webhook wire contract.
	closedObject(t, s, "WebhookDeliveryHeaders", "X-Halvo-Event X-Halvo-Delivery X-Halvo-Timestamp X-Halvo-Signature", "X-Halvo-Event X-Halvo-Delivery X-Halvo-Timestamp X-Halvo-Signature")
	headers := lookup(lookup(s, "WebhookDeliveryHeaders"), "properties")
	signature, timestamp := schemaPattern(t, lookup(headers, "X-Halvo-Signature")), schemaPattern(t, lookup(headers, "X-Halvo-Timestamp"))
	if !signature.MatchString("v1="+strings.Repeat("ab", 32)+"; kid=3") || signature.MatchString("v1="+strings.Repeat("AB", 32)+"; kid=3") || signature.MatchString("v1="+strings.Repeat("ab", 32)+"; kid=0") {
		t.Error("signature grammar")
	}
	if !timestamp.MatchString("1795521600") || timestamp.MatchString("2026-11-24T12:00:00Z") {
		t.Error("timestamp must be Unix seconds")
	}
	event := schemaPattern(t, lookup(s, "WebhookEventName"))
	if !event.MatchString("halvo:webhook.test") || event.MatchString("halvo:other") || !event.MatchString("server:sftp.write") {
		t.Error("webhook event header")
	}
	description := lookup(lookup(s, "WebhookDeliveryHeaders"), "description").Value
	for _, rule := range []string{"raw 32 secret bytes", `X-Halvo-Timestamp + "." + the exact request body bytes`, "kid", "halvo:webhook.test", "application/json"} {
		if !strings.Contains(description, rule) {
			t.Errorf("wire contract lacks %q", rule)
		}
	}
	secret := lookup(lookup(lookup(s, "WebhookCreated"), "properties"), "secret")
	if re := schemaPattern(t, secret); re == nil || !re.MatchString(strings.Repeat("A_-", 14)+"a") || re.MatchString(strings.Repeat("a", 44)) || re.MatchString(strings.Repeat("a", 42)+"=") {
		t.Error("secret is 43 unpadded base64url characters")
	}
	if !strings.Contains(lookup(lookup(lookup(s, "WebhookDelivery"), "properties"), "secret_version").Value+lookup(lookup(lookup(lookup(s, "WebhookDelivery"), "properties"), "secret_version"), "description").Value, "most recent attempt") {
		t.Error("delivery secret_version meaning")
	}
	var fixtures struct{ Fixtures []activityFixture }
	if err := json.Unmarshal([]byte(contractText(t, "contracts/activity-fixtures.yaml")), &fixtures); err != nil {
		t.Fatal(err)
	}
	required := names(lookup(lookup(s, "WebhookPayload"), "required"))
	for _, f := range fixtures.Fixtures {
		keys := make([]string, 0, len(f.WebhookPayload))
		for k := range f.WebhookPayload {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		want := slices.Sorted(slices.Values(required))
		if !slices.Equal(keys, want) {
			t.Errorf("%s webhook_payload keys %v != WebhookPayload %v", f.Name, keys, want)
		}
	}
	for _, schema := range []string{"Webhook", "WebhookCreated"} {
		branches := lookup(lookup(lookup(s, schema), "properties"), "deactivated_reason")
		enum := names(lookup(lookup(branches, "oneOf").Content[0], "enum"))
		if !slices.Equal(enum, []string{"consecutive_failures", "owner_changed", "permission_lost"}) {
			t.Errorf("%s deactivated_reason = %v", schema, enum)
		}
	}
}

// D59: no SPEC-0008 request string admits U+0000.
func TestAttackSPEC0008RequestStringsRefuseNUL(t *testing.T) {
	s := componentSchemas(t, "contracts/openapi/panel.yaml")
	checked := 0
	var walk func(path string, n *yaml.Node)
	walk = func(path string, n *yaml.Node) {
		if n == nil {
			return
		}
		if r := lookup(n, "$ref"); r != nil {
			walk(path, lookup(s, strings.TrimPrefix(r.Value, componentPrefix)))
			return
		}
		isString := false
		if typ := lookup(n, "type"); typ != nil {
			isString = typ.Value == "string" || slices.Contains(names(typ), "string")
		}
		if isString && lookup(n, "enum") == nil {
			checked++
			if re := schemaPattern(t, n); re == nil || re.MatchString("a\x00b") {
				t.Errorf("%s admits U+0000", path)
			}
		}
		for _, key := range []string{"oneOf", "anyOf"} {
			if branches := lookup(n, key); branches != nil {
				for i, b := range branches.Content {
					walk(path+"/"+key+string(rune('0'+i)), b)
				}
			}
		}
		if props := lookup(n, "properties"); props != nil {
			for i := 0; i < len(props.Content); i += 2 {
				walk(path+"."+props.Content[i].Value, props.Content[i+1])
			}
		}
		walk(path+"[]", lookup(n, "items"))
		if extra := lookup(n, "additionalProperties"); extra != nil && extra.Kind == yaml.MappingNode {
			walk(path+"{}", extra)
		}
	}
	for _, schema := range []string{"SettingsUpdate", "MailTestRequest", "PasswordResetRequest", "PasswordResetConfirm", "AccountSetupRequest", "AccountSetupResendRequest", "WebhookCreate", "WebhookUpdate"} {
		walk(schema, lookup(s, schema))
	}
	if checked < 20 {
		t.Fatalf("only %d request strings checked", checked)
	}
}

// fixtureInts converts json.Number values to int64, the generator's YAML integer shape.
func fixtureInts(values map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range values {
		if n, ok := v.(json.Number); ok {
			if i, err := n.Int64(); err == nil {
				v = i
			}
		}
		out[k] = v
	}
	return out
}
