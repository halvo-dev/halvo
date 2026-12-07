package jsonbody_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// nest is depth objects, the innermost holding a scalar member.
func nest(depth int) string {
	return strings.Repeat(`{"a":`, depth) + `1` + strings.Repeat(`}`, depth)
}

func TestParse(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		code   apierrors.Code
		detail string
	}{
		{"object", `{"a":"x","n":1,"o":{"b":[true,null]}}`, "", ""},
		{"depth at the limit", nest(jsonbody.MaxDepth), "", ""},
		{"too deep", nest(jsonbody.MaxDepth + 1), apierrors.BadRequest, "The request body is nested too deeply."},
		// TASK-0231: MaxDepth counts objects and arrays, so an empty object
		// one level below the limit is refused like a non-empty one.
		{"too deep empty", strings.Repeat(`{"a":`, jsonbody.MaxDepth) + `{}` + strings.Repeat(`}`, jsonbody.MaxDepth), apierrors.BadRequest, "The request body is nested too deeply."},
		{"duplicate", `{"a":1,"a":2}`, apierrors.BadRequest, "The request body has a duplicate member."},
		{"duplicate nested", `{"o":{"a":1,"\u0061":2}}`, apierrors.BadRequest, "The request body has a duplicate member."},
		// GA-02: a lone surrogate escape is not valid JSON text (RFC 8259
		// § 8.2); it must not be decoded to U+FFFD.
		{"lone surrogate", `{"a":"\ud800"}`, apierrors.BadRequest, "The request body is not valid JSON."},
		{"invalid UTF-8", "{\"a\":\"\xff\"}", apierrors.BadRequest, "The request body is not valid JSON."},
		{"trailing", `{} {}`, apierrors.BadRequest, "The request body is not valid JSON."},
		{"malformed", `{"a":`, apierrors.BadRequest, "The request body is not valid JSON."},
		{"not an object", `[1]`, apierrors.ValidationFailed, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obj, err := jsonbody.Parse([]byte(c.in))
			if c.code == "" {
				if err != nil || obj == nil {
					t.Fatalf("Parse(%q) = %v, %v", c.in, obj, err)
				}
				return
			}
			if got := problem.CodeOf(err); got != c.code {
				t.Fatalf("Parse(%q) code = %q (%v), want %q", c.in, got, err, c.code)
			}
			if pe, ok := errors.AsType[*problem.Error](err); c.detail != "" && (!ok || pe.Detail != c.detail) {
				t.Fatalf("Parse(%q) = %v, want detail %q", c.in, err, c.detail)
			}
		})
	}
}

func TestParseValues(t *testing.T) {
	obj, err := jsonbody.Parse([]byte(`{"s":"x","n":12,"b":false,"z":null,"a":[1],"o":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	if obj["s"] != "x" || obj["n"] != json.Number("12") || obj["b"] != false || obj["z"] != nil {
		t.Fatalf("scalars %#v", obj)
	}
	if a, ok := obj["a"].([]any); !ok || len(a) != 1 || a[0] != json.Number("1") {
		t.Fatalf("array %#v", obj["a"])
	}
	if o, ok := obj["o"].(jsonbody.Object); !ok || len(o) != 0 {
		t.Fatalf("object %#v", obj["o"])
	}
}
