package webhooks_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/webhooks"
)

func mustTemplate(t *testing.T, src string) *webhooks.Template {
	t.Helper()
	tmpl, err := webhooks.ParseTemplate(src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return tmpl
}

// AC-11, AC-22, D24, D46 (5): one pass on parsed string values, then one
// marshal: a value that itself looks like a placeholder stays literal,
// quotes, newlines, backslashes and control characters are escaped, a
// string that is exactly one placeholder keeps the value's type, member
// order is kept.
// AC: SPEC-0008 AC-11
// AC: SPEC-0008 AC-22
func TestTemplateSinglePass(t *testing.T) {
	tmpl := mustTemplate(t, `{"z":"{{properties.new_name}}","a":["{{event}} on {{server.name}}","{{properties.count}}",{"n":"{{properties.paths}}"}],"lit":"{{ not a path }}","keep":1.50,"t":true,"nil":null}`)
	out, err := tmpl.Render(webhooks.Values{
		"event": "server:settings.rename", "server.name": "a\"b\\c\nd\x01",
		"properties.new_name": "{{server.name}}", "properties.count": int64(7), "properties.paths": []string{"x", "y"},
	}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"z":"{{server.name}}","a":["server:settings.rename on a\"b\\c\nd\u0001",7,{"n":["x","y"]}],"lit":"{{ not a path }}","keep":1.50,"t":true,"nil":null}`
	if string(out) != want {
		t.Fatalf("\n got %s\nwant %s", out, want)
	}
	if !json.Valid(out) {
		t.Fatal("invalid JSON")
	}
	// Absent paths render as null or the empty string.
	out, err = mustTemplate(t, `{"a":"{{actor.id}}","b":"x{{actor.id}}y"}`).Render(webhooks.Values{"actor.id": nil}, nil)
	if err != nil || string(out) != `{"a":null,"b":"xy"}` {
		t.Fatalf("%s %v", out, err)
	}
}

// AC-22, D46 (5): depth ≤ 32, ≤ 4 096 nodes, ≤ 16 KiB, no duplicate keys,
// nothing after the document, no U+0000.
// AC: SPEC-0008 AC-22
func TestTemplateBounds(t *testing.T) {
	deep := func(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }
	if _, err := webhooks.ParseTemplate(deep(32)); err != nil {
		t.Fatalf("depth 32: %v", err)
	}
	refused := map[string]string{
		"depth 33":    deep(33),
		"nodes":       "[" + strings.Repeat("1,", 4096) + "1]",
		"size":        `"` + strings.Repeat("a", webhooks.MaxTemplateBytes) + `"`,
		"duplicate":   `{"a":1,"a":2}`,
		"trailing":    `{"a":1} {}`,
		"syntax":      `{"a":}`,
		"nul":         `{"a":"\u0000"}`,
		"raw nul":     "{\"a\":\"\x00\"}",
		"invalid utf": "{\"a\":\"\xff\"}",
		// GA-02 (TASK-0231): not U+FFFD, refused.
		"lone surrogate":    `{"a":"\ud800"}`,
		"escaped duplicate": `{"a":1,"\u0061":2}`,
		"empty":             ``,
	}
	for name, src := range refused {
		if _, err := webhooks.ParseTemplate(src); !isTemplateErr(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := webhooks.ParseTemplate("[" + strings.Repeat("1,", 4094) + "1]"); err != nil {
		t.Errorf("4 096 nodes: %v", err)
	}
}

// D24: the rendered payload is at most 64 KiB, else the delivery fails
// webhook_template_invalid; the 50 ms budget bounds the render.
func TestTemplateResultBounds(t *testing.T) {
	tmpl := mustTemplate(t, `["`+strings.Repeat("{{properties.name}}", 200)+`"]`)
	if _, err := tmpl.Render(webhooks.Values{"properties.name": strings.Repeat("x", 512)}, nil); !isTemplateErr(err) {
		t.Fatalf("100 KiB result: %v", err)
	}
	clock := time.Unix(0, 0)
	tick := func() time.Time { clock = clock.Add(time.Millisecond); return clock }
	big := mustTemplate(t, "["+strings.Repeat(`"a",`, 4000)+`"a"]`)
	if _, err := big.Render(webhooks.Values{}, tick); !isTemplateErr(err) {
		t.Fatalf("budget: %v", err)
	}
}

// D24: placeholders are an allowlist generated from the catalog.
func TestTemplatePlaceholders(t *testing.T) {
	tmpl := mustTemplate(t, `{"a":"{{properties.bytes}} {{server.name}}","b":"{{properties.paths}}"}`)
	if err := tmpl.CheckPlaceholders([]genactivity.Name{genactivity.ServerBackupComplete}); !isTemplateErr(err) {
		t.Fatalf("paths is not a backup.complete property: %v", err)
	}
	if err := tmpl.CheckPlaceholders([]genactivity.Name{genactivity.ServerBackupComplete, genactivity.ServerSftpWrite}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tmpl.Placeholders(), ","); got != "properties.bytes,properties.paths,server.name" {
		t.Fatal(got)
	}
	if err := mustTemplate(t, `"{{secret}}"`).CheckPlaceholders([]genactivity.Name{genactivity.ServerBackupComplete}); !isTemplateErr(err) {
		t.Fatal("unknown path accepted")
	}
}

// The single-pass property of the fuzz target, checked exactly.
func TestTemplateNeverReevaluates(t *testing.T) {
	tmpl := mustTemplate(t, `{"a":"{{server.name}}","b":"<{{properties.name}}>"}`)
	out, err := tmpl.Render(webhooks.Values{"server.name": "{{event}}", "properties.name": "{{server.name}}", "event": "boom"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `{"a":"{{event}}","b":"<{{server.name}}>"}` {
		t.Fatal(string(out))
	}
}

// F9: the budget applies to small templates too (first node and every
// string node).
func TestTemplateBudgetSmall(t *testing.T) {
	clock := time.Unix(0, 0)
	slow := func() time.Time { clock = clock.Add(30 * time.Millisecond); return clock }
	if _, err := mustTemplate(t, `["a","b"]`).Render(webhooks.Values{}, slow); !isTemplateErr(err) {
		t.Fatalf("budget not applied: %v", err)
	}
}
