package eggindex_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggindex"
)

func doc(eggs ...map[string]any) []byte {
	if eggs == nil {
		eggs = []map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"schema": 1, "eggs": eggs, "issued_at": "2026-11-26T10:00:00Z", "expires_at": "2026-12-26T10:00:00Z"})
	return b
}

func egg(mod func(map[string]any)) map[string]any {
	e := map[string]any{"id": "paper", "name": "Paper", "description": "A server.\nTwo lines.", "tags": []string{"minecraft"},
		"egg_url": "https://example.com/paper.json", "sha256": strings.Repeat("a", 64), "format": "PLCN_v3"}
	if mod != nil {
		mod(e)
	}
	return e
}

// SPEC-0012 D38(13), S-07: the index parser (review F12) and the label rule
// against visual spoofing (N6).
func TestParseIndex(t *testing.T) {
	for name, c := range map[string]struct {
		data []byte
		ok   bool
	}{
		"valid":            {doc(egg(nil)), true},
		"empty":            {doc(), true},
		"bidi override":    {doc(egg(func(e map[string]any) { e["name"] = "Pap\u202ere" })), false},
		"zero width tag":   {doc(egg(func(e map[string]any) { e["tags"] = []string{"mine\u200bcraft"} })), false},
		"control in name":  {doc(egg(func(e map[string]any) { e["name"] = "a\x1b[31m" })), false},
		"upper-case sha":   {doc(egg(func(e map[string]any) { e["sha256"] = strings.Repeat("A", 64) })), false},
		"unknown format":   {doc(egg(func(e map[string]any) { e["format"] = "zip" })), false},
		"user info url":    {doc(egg(func(e map[string]any) { e["egg_url"] = "https://u:p@example.com/e.json" })), false},
		"bad id":           {doc(egg(func(e map[string]any) { e["id"] = "Paper" })), false},
		"17 tags":          {doc(egg(func(e map[string]any) { e["tags"] = strings.Split(strings.Repeat("t,", 16)+"t", ",") })), false},
		"trailing data":    {append(doc(), []byte(" {}")...), false},
		"missing issued":   {[]byte(`{"schema":1,"eggs":[],"expires_at":"2026-12-26T10:00:00Z"}`), false},
		"null eggs":        {[]byte(`{"schema":1,"eggs":null,"issued_at":"2026-11-26T10:00:00Z","expires_at":"2026-12-26T10:00:00Z"}`), false},
		"not an object":    {[]byte(`[]`), false},
		"description 4097": {doc(egg(func(e map[string]any) { e["description"] = strings.Repeat("d", 4097) })), false},
		// GA-02 (TASK-0231): one verdict per document; encoding/json let
		// the last duplicate or a case-folded member win.
		"duplicate schema":   {[]byte(`{"schema":2,"schema":1,"eggs":[],"issued_at":"2026-11-26T10:00:00Z","expires_at":"2026-12-26T10:00:00Z"}`), false},
		"case-folded member": {[]byte(`{"Schema":1,"eggs":[],"issued_at":"2026-11-26T10:00:00Z","expires_at":"2026-12-26T10:00:00Z"}`), false},
		"lone surrogate":     {bytes.Replace(doc(egg(func(e map[string]any) { e["description"] = "SURROGATE" })), []byte("SURROGATE"), []byte(`\ud800`), 1), false},
	} {
		_, err := eggindex.ParseIndex(c.data)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	if eggindex.ValidSourceName("Halvo\u2066x") || !eggindex.ValidSourceName("Gemeinschaft") {
		t.Error("source name rule")
	}
}

// FuzzEggIndex (S-07): ParseIndex never panics and every accepted index is
// within its bounds.
func FuzzEggIndex(f *testing.F) {
	f.Add(doc(egg(nil)))
	f.Add(doc())
	f.Add([]byte(`{"schema":1}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		idx, err := eggindex.ParseIndex(data)
		if err != nil {
			if idx != nil {
				t.Fatal("index with an error")
			}
			return
		}
		if len(idx.Eggs) > eggindex.MaxEntries || idx.Schema != 1 || idx.IssuedAt.IsZero() || idx.ExpiresAt.IsZero() {
			t.Fatalf("accepted out of bounds: %+v", idx)
		}
		for _, e := range idx.Eggs {
			if !eggindex.ValidEntryID(e.ID) {
				t.Fatalf("accepted id %q", e.ID)
			}
		}
	})
}
