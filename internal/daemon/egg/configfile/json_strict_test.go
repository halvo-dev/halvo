package configfile

import (
	"strings"
	"testing"
)

// GA-02 (TASK-0231): config-file JSON shares strictjson's verdicts; a lone
// surrogate escape fails the patch instead of being rewritten as U+FFFD.
func TestDecodeJSONStrict(t *testing.T) {
	for _, in := range []string{
		`{"motd":"\ud800"}`,
		`{"a":1,"\u0061":2}`,
		`{"a":{"b":1,"b":2}}`,
		`{"a":1} {}`,
		`{"a":` + strings.Repeat("[", MaxDepth) + strings.Repeat("]", MaxDepth) + `}`,
	} {
		if _, err := decodeJSON(t.Context(), []byte(in)); err == nil {
			t.Errorf("decodeJSON(%q) accepted", in)
		}
	}
	at := strings.Repeat("[", MaxDepth) + "1" + strings.Repeat("]", MaxDepth)
	if _, err := decodeJSON(t.Context(), []byte(at)); err != nil {
		t.Errorf("depth %d: %v", MaxDepth, err)
	}
}
