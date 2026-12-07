package release

import (
	"errors"
	"strings"
	"testing"
)

// GA-02 (TASK-0231): the shape check shares strictjson's verdicts; a lone
// surrogate escape is malformed instead of decoding to U+FFFD.
func TestDecodeStrictVerdicts(t *testing.T) {
	deep := strings.Repeat(`{"a":`, maxJSONDepth+1) + `1` + strings.Repeat(`}`, maxJSONDepth+1)
	atLimit := strings.Repeat(`{"a":`, maxJSONDepth) + `1` + strings.Repeat(`}`, maxJSONDepth)
	cases := []struct {
		in   string
		want error
	}{
		{`{"a":"x","b":[1,{"c":null}]}`, nil},
		{atLimit, nil},
		{deep, ErrTooLarge},
		{`{"a":"\ud800"}`, ErrMalformed},
		{`{"a":1,"a":2}`, ErrMalformed},
		{`{"a":{"b":1,"\u0062":2}}`, ErrMalformed},
		{`{"A":1}`, ErrMalformed},
		{`{"a":1} {}`, ErrMalformed},
		{`[1]`, ErrMalformed},
		{"{\"a\":\"\xff\"}", ErrMalformed},
	}
	for _, c := range cases {
		var v map[string]any
		err := decodeStrict([]byte(c.in), 1<<10, &v)
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("decodeStrict(%q) = %v, want %v", c.in, err, c.want)
		}
	}
}
