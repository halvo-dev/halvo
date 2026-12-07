package activity

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"

	genactivity "github.com/halvo/halvo/gen/activity"
)

// SPEC-0008 D65: catalog string properties are bounded in bytes (D53),
// while API inputs are bounded in code points, so a valid multibyte name
// can exceed its property bound. Recording never fails a valid operation
// on that bound: the Recorder truncates such a string at the last complete
// UTF-8 code point within the bound (no marker; subject IDs stay exact).
// Every other validation failure still refuses the event.

// Truncate returns s cut at the last complete UTF-8 code point within
// maxBytes. A string within the bound, or one that is not valid UTF-8 (the
// catalog check refuses it), is returned unchanged.
func Truncate(s string, maxBytes int) string {
	if maxBytes < 0 || len(s) <= maxBytes || !utf8.ValidString(s) {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// truncateProperties returns props with every free-text string property of
// d (type string, no closed value set) truncated to its bound (D65). The
// caller's map is never modified; it is copied only when a value changes.
func truncateProperties(d genactivity.Definition, props map[string]any) map[string]any {
	out, copied := props, false
	for k, p := range d.Properties {
		if p.Type != "string" || len(p.Values) > 0 || p.MaxLen <= 0 {
			continue
		}
		s, ok := props[k].(string)
		if !ok {
			continue
		}
		t := Truncate(s, p.MaxLen)
		if t == s {
			continue
		}
		if !copied {
			out, copied = make(map[string]any, len(props)), true
			for key, v := range props {
				out[key] = v
			}
		}
		out[k] = t
	}
	return out
}

// Properties encodes a generated property struct into the map the Recorder
// takes, like its Build method, but leaves the catalog check to the
// Recorder (D65): Build refuses a multibyte string over its byte bound,
// which Record truncates instead.
func Properties(p any) (map[string]any, error) {
	raw, err := genactivity.CanonicalJSON(p)
	if err != nil {
		return nil, err
	}
	var values map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&values); err != nil {
		return nil, err
	}
	return values, nil
}
