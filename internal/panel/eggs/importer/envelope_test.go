package importer_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

func envelope(t *testing.T, mut func(m map[string]any)) []byte {
	t.Helper()
	def, err := format.Canonical(format.TestServer())
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]any{"format": importer.FormatEnvelope, "exported_at": "2026-12-25T09:30:00Z",
		"uuid": "0F5E7C1A-3b52-4c0e-9d55-6a1f0f3b7e21", "update_url": "https://eggs.example.test/a.json", "icon": nil,
		"definition": json.RawMessage(def)}
	if mut != nil {
		mut(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The native export file imports as its definition, with the UUID and
// update URL as provenance, in JSON and YAML.
//
// Task: TASK-0569 AC-01
func TestEnvelopeImport(t *testing.T) {
	want, _ := format.Canonical(format.TestServer())
	block := `format: halvo.egg-export/v1
exported_at: "2026-12-25T09:30:00Z"
uuid: 0f5e7c1a-3b52-4c0e-9d55-6a1f0f3b7e21
update_url: https://eggs.example.test/a.json
icon: null
definition: ` + string(want) + "\n"
	for encoding, src := range map[string][]byte{importer.EncodingJSON: envelope(t, nil), importer.EncodingYAML: []byte(block)} {
		res := run(t, src)
		if len(res.Issues) != 0 || res.Format != importer.FormatHalvo || res.Encoding != encoding {
			t.Errorf("%s: %s/%s, issues:\n%s", encoding, res.Format, res.Encoding, dump(res))
		}
		if got, _ := format.Canonical(def(t, res)); string(got) != string(want) {
			t.Errorf("%s: another definition: %s", encoding, got)
		}
		if deref(res.SourceUUID) != "0f5e7c1a-3b52-4c0e-9d55-6a1f0f3b7e21" || deref(res.UpdateURL) != "https://eggs.example.test/a.json" {
			t.Errorf("%s: provenance %v %v", encoding, res.SourceUUID, res.UpdateURL)
		}
	}
}

// Task: TASK-0569 AC-01
func TestEnvelopeProblems(t *testing.T) {
	for _, definition := range []any{nil, "x", []any{}} {
		rejectWith(t, envelope(t, func(m map[string]any) { m["definition"] = definition }), "has no definition object")
	}
	rejectWith(t, envelope(t, func(m map[string]any) { delete(m, "definition") }), "has no definition object")
	rejectWith(t, envelope(t, func(m map[string]any) { m["format"] = "halvo.egg-export/v2" }), "no supported format marker")

	res := run(t, envelope(t, func(m map[string]any) {
		m["uuid"], m["update_url"], m["icon"], m["extra"] = "nope", "http://plain.example.test", "data:image/png;base64,AAAA", 1
	}))
	expectIssue(t, res, "warning", "field_invalid", "/uuid", "")
	expectIssue(t, res, "warning", "field_invalid", "/update_url", "")
	expectIssue(t, res, "info", "field_ignored", "/icon", "")
	expectIssue(t, res, "warning", "field_ignored", "/extra", "")
	if res.SourceUUID != nil || res.UpdateURL != nil || res.ErrorCount != 0 {
		t.Errorf("provenance %v %v, %d errors", res.SourceUUID, res.UpdateURL, res.ErrorCount)
	}

	// The definition is decoded strictly and validated; source pointers
	// lead into the envelope, target pointers into the definition.
	res = run(t, envelope(t, func(m map[string]any) { m["definition"] = map[string]any{"format": "halvo.egg/v1", "bad": 1} }))
	if res.Definition != nil || res.ErrorCount == 0 || !hasIssue(res, "error", "field_invalid", "/definition/bad", "/bad") {
		t.Errorf("schema: %s", dump(res))
	}
	broken := format.TestServer()
	broken.DefaultPort = 1
	b, _ := format.Canonical(broken)
	res = run(t, envelope(t, func(m map[string]any) { m["definition"] = json.RawMessage(b) }))
	if !strings.Contains(dump(res), "/definition/default_port -> /default_port") {
		t.Errorf("validation: %s", dump(res))
	}
}

// Brackets and quotes in a script are text, not YAML nesting, however the
// script is written; real flow nesting is still refused before parsing.
//
// Task: TASK-0569 AC-01
func TestFlowDepthIgnoresText(t *testing.T) {
	brackets := strings.Repeat("if [ x ]; then echo '[[[ {{{'; # it's [\n", 40)
	lines := strings.Split(strings.TrimSuffix(brackets, "\n"), "\n")
	head := "meta: {version: PLCN_v3}\nname: x\n"
	for name, src := range map[string]string{
		"literal":         head + "script: |\n  " + strings.Join(lines, "\n  ") + "\nb: 1\n",
		"literal, strip":  head + "script: |2-  # note\n  " + strings.Join(lines, "\n  ") + "\nb: 1\n",
		"folded in list":  head + "l:\n  - >\n    " + strings.Join(lines, "\n    ") + "\n  - b\n",
		"mapping in list": head + "l:\n  - s: |\n      " + strings.Join(lines, "\n      ") + "\n    b: 1\n",
		"quoted key":      head + "\"a: b\": |\n  " + strings.Join(lines, "\n  ") + "\n",
		"plain apostrophe": head + strings.Repeat("a: don't [\n", 0) + "a: don't\n" +
			"b: ['it''s [[x', \"\\\"[[\"]\n",
	} {
		if _, err := importer.Import([]byte(src), importer.Options{}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	deep := strings.Repeat("[", 5000) + strings.Repeat("]", 5000)
	for name, src := range map[string]string{
		"after a block":   head + "a: |\n  text\nb: " + deep + "\n",
		"behind a quote":  head + "a: don't\nb: " + deep + "\n",
		"behind a string": head + "a: x 'y\nb: " + deep + "\n",
		"fake block":      head + "a: \"|\"\nb: " + deep + "\n",
		"quoted header":   head + "a: 'x: |'\n  \nb: " + deep + "\n",
	} {
		start := time.Now()
		rejectWith(t, []byte(src), "")
		if d := time.Since(start); d > raceFactor*250*time.Millisecond {
			t.Errorf("%s: refused after %v", name, d)
		}
	}
}

// Every rejection of the 2 MiB bound also applies to the envelope.
func TestEnvelopeCorpusExtraMembers(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "attack", "yaml-billion-laughs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	rejectWith(t, append([]byte("format: halvo.egg-export/v1\n"), data...), "")
}
