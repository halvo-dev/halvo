package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// An https_url setting is a plain string of at most 2048 characters without a
// default: the catalog can ship no target of its own (SPEC-0010 D56, D60).
//
// Task: TASK-0543 AC-01
func TestTASK0543HTTPSURLFormat(t *testing.T) {
	entry := func(change map[string]any) string {
		e := map[string]any{"key": "integrations.sample.url", "type": "string", "default": "", "secret": false,
			"env": "HALVO_INTEGRATIONS_SAMPLE_URL", "max_len": 2048, "format": "https_url"}
		for k, v := range change {
			e[k] = v
			if v == nil {
				delete(e, k)
			}
		}
		raw, err := json.Marshal(map[string]any{"settings": []any{e}})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	list, err := parseSettings(strings.NewReader(entry(nil)))
	if err != nil || len(list) != 1 || list[0].Format != "https_url" {
		t.Fatalf("%+v, %v", list, err)
	}
	for name, change := range map[string]map[string]any{
		"with a target":       {"default": "https://paste.example.com"},
		"secret":              {"secret": true},
		"too long":            {"max_len": 2049},
		"with items":          {"max_items": 1},
		"another type":        {"type": "bool", "default": false, "max_len": nil},
		"another format":      {"format": "url"},
		"long without format": {"format": nil},
	} {
		if _, err := parseSettings(strings.NewReader(entry(change))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
