package tokens

import (
	"errors"
	"strings"
	"testing"
)

// GA-02 (TASK-0231): header and claims share strictjson's verdicts; a
// lone surrogate escape is invalid instead of decoding to U+FFFD.
func TestDecodeStrictSharedVerdicts(t *testing.T) {
	schema := map[string]jsonKind{"a": kindString}
	optional := map[string]jsonKind{"p": kindStringArray}
	cases := []struct {
		in, want string
	}{
		{`{"a":"x"}`, ""},
		{`{"a":"x","p":["r"]}`, ""},
		{`{"a":"\ud800"}`, "invalid"},
		{`{"a":"x","a":"y"}`, `duplicate member "a"`},
		{`{"a":"x","\u0061":"y"}`, `duplicate member "a"`},
		{`{"a":"x","p":[{"q":1,"q":2}]}`, `member "p"`},
		{`{"a":{"b":1}}`, "want a string"},
		{`{"a":"x"} {}`, "trailing data"},
		{`{"b":"x"}`, `unexpected member "b"`},
		{`{}`, `missing member "a"`},
		{`[]`, "not a JSON object"},
	}
	for _, c := range cases {
		_, err := decodeStrict("claims", []byte(c.in), schema, optional)
		if c.want == "" {
			if err != nil {
				t.Errorf("decodeStrict(%q) = %v", c.in, err)
			}
			continue
		}
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("decodeStrict(%q) = %v, want %q", c.in, err, c.want)
		}
	}
}
