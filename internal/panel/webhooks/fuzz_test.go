package webhooks_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/webhooks"
	"github.com/halvo/halvo/internal/shared/ids"
)

// fuzzKeys are the placeholder paths the fuzz values are bound to; each
// value carries its own sentinel and a valid placeholder of the next key,
// so a renderer that scanned substituted text again would multiply the
// next key's sentinel.
var fuzzKeys = []string{"event", "server.name", "properties.name", "properties.paths", "actor.id", "properties.count", "properties.flag", "properties.size"}

func sentinel(key string) string { return "\x01S:" + key + "\x01" }

// strings collects every string (object keys included) of a decoded JSON
// value.
func allStrings(v any, out *[]string) {
	switch x := v.(type) {
	case string:
		*out = append(*out, x)
	case []any:
		for _, item := range x {
			allStrings(item, out)
		}
	case map[string]any:
		for k, item := range x {
			*out = append(*out, k)
			allStrings(item, out)
		}
	}
}

func count(list []string, needle string) int {
	n := 0
	for _, s := range list {
		n += strings.Count(s, needle)
	}
	return n
}

// FuzzWebhookTemplate (AC-16, S-05-style single pass, D24, D46 (5)): any
// template is refused at parse time or renders, for string, list, int,
// json.Number, bool and null values, to valid JSON of at most 64 KiB or
// ErrTemplate. The oracle (cross-review F5): each value carries its key's
// sentinel and a placeholder of another key; in the output, no key's
// sentinel may occur more often than the template references that key
// (plus literal occurrences in the template), so substituted text is never
// evaluated again. The render budget runs on a fake clock. Wired into
// `task attack` by TASK-0075.
// AC: SPEC-0008 AC-16
func FuzzWebhookTemplate(f *testing.F) {
	for _, seed := range []struct {
		tmpl, value string
		n           int64
	}{
		{`{"content":"{{server.name}}: {{event}}"}`, "{{event}}", 1},
		{`["{{properties.name}}","{{properties.name}}{{properties.name}}"]`, `"\` + "\n\x01", -7},
		{`{"a":{"b":["{{actor.id}}",1,true,null,"{{properties.count}}","{{properties.flag}}"]}}`, "}}{{", 1 << 62},
		{`"{{properties.name}}"`, strings.Repeat("{{properties.name}}", 20), 0},
		{`{"{{event}}":"{{properties.name"}`, "x", 3},
		{`{"s":"{{properties.size}} {{properties.paths}}","t":"{{properties.paths}}"}`, "y", 9},
		{`[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]`, "", 0},
		{`{"n":1E700,"m":-1e999,"k":"{{event}}"}`, "", 0},
	} {
		f.Add(seed.tmpl, seed.value, seed.n)
	}
	f.Fuzz(func(t *testing.T, src, value string, n int64) {
		tmpl, err := webhooks.ParseTemplate(src)
		if err != nil {
			if !isTemplateErr(err) {
				t.Fatalf("parse error outside ErrTemplate: %v", err)
			}
			return
		}
		next := func(i int) string { return "{{" + fuzzKeys[(i+1)%len(fuzzKeys)] + "}}" }
		values := webhooks.Values{}
		for i, k := range fuzzKeys {
			switch k {
			case "actor.id":
				values[k] = nil
			case "properties.paths":
				values[k] = []string{sentinel(k) + next(i), value}
			case "properties.count":
				values[k] = n
			case "properties.flag":
				values[k] = n%2 == 0
			case "properties.size":
				values[k] = json.Number("12.5e3")
			default:
				values[k] = sentinel(k) + value + next(i)
			}
		}
		clock := time.Unix(0, 0)
		tick := func() time.Time { clock = clock.Add(10 * time.Microsecond); return clock }
		out, err := tmpl.Render(values, tick)
		if err != nil {
			if !isTemplateErr(err) {
				t.Fatalf("render error outside ErrTemplate: %v", err)
			}
			return
		}
		if len(out) > webhooks.MaxPayloadBytes || !json.Valid(out) {
			t.Fatalf("invalid result (%d bytes)", len(out))
		}
		var tv, ov any
		if err := json.Unmarshal([]byte(src), &tv); err != nil {
			t.Fatalf("parsed template is not JSON: %v", err)
		}
		if err := json.Unmarshal(out, &ov); err != nil {
			t.Fatal(err)
		}
		var ts, os []string
		allStrings(tv, &ts)
		allStrings(ov, &os)
		for _, k := range fuzzKeys {
			allowed := count(ts, "{{"+k+"}}") + count(ts, sentinel(k))
			if strings.Contains(value, sentinel(k)) {
				// The fuzzed value itself may carry a sentinel: bound it by
				// every substitution of a value that contains it.
				allowed += count(ts, "{{") * (strings.Count(value, sentinel(k)) + 1)
			}
			if got := count(os, sentinel(k)); got > allowed {
				t.Fatalf("sentinel of %s appears %d times, template allows %d: substituted text was evaluated again", k, got, allowed)
			}
		}
	})
}

// FuzzWebhookRender drives the full body builder (regular, server
// projection, Discord, template) with fuzzed names and property values: the
// body is valid JSON ≤ 64 KiB and a server webhook body never contains a
// usr_ ID (D4).
func FuzzWebhookRender(f *testing.F) {
	f.Add("Lobby", "old", "{{server.name}}", uint8(0))
	f.Add("@everyone \"x\"\n", strings.Repeat("ä", 191), "", uint8(3))
	f.Fuzz(func(t *testing.T, serverName, oldName, newName string, mode uint8) {
		props, err := genactivity.ServerSettingsRenameProperties{OldName: oldName, NewName: newName}.Build()
		if err != nil || genactivity.ValidateProperties(genactivity.ServerSettingsRename, props) != nil {
			return
		}
		owner, admin := ids.New(ids.User), ids.New(ids.User)
		srv := &webhooks.ServerInfo{ID: ids.New(ids.Server), Name: serverName, OwnerID: owner, Members: map[string]string{}}
		ev := genactivity.Event{Name: genactivity.ServerSettingsRename, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: admin},
			ServerID: srv.ID, Subjects: []genactivity.Subject{{Type: "server", ID: srv.ID}}, Properties: props, OccurredAt: time.Unix(1764072000, 0)}
		target := webhooks.Target{Scope: webhooks.ScopeGlobal, Type: webhooks.TypeRegular}
		if mode&1 == 1 {
			target.Scope = webhooks.ScopeServer
		}
		if mode&2 == 2 {
			target.Type = webhooks.TypeDiscord
		}
		if mode&4 == 4 {
			tmpl, err := webhooks.ParseTemplate(`{"t":"{{properties.new_name}} / {{server.name}}","o":"{{properties.old_name}}","a":"{{actor.id}}"}`)
			if err != nil {
				t.Fatal(err)
			}
			target.Template = tmpl
		}
		body, err := webhooks.Render(target, ev, srv, nil)
		if err != nil {
			if !isTemplateErr(err) {
				t.Fatalf("render: %v", err)
			}
			return
		}
		if len(body) > webhooks.MaxPayloadBytes || !json.Valid(body) {
			t.Fatalf("invalid body (%d bytes)", len(body))
		}
		if target.Scope == webhooks.ScopeServer && strings.Contains(string(body), admin) {
			t.Fatalf("server body leaks the global user ID: %s", body)
		}
	})
}
