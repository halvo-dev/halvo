package strictjson_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/strictjson"
)

var lim = strictjson.Limits{MaxBytes: 1 << 10, MaxDepth: 3}

func TestCheckVerdicts(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want error
	}{
		{"object", `{"a":1,"b":[true,null,"x"]}`, nil},
		{"scalar", `"x"`, nil},
		{"whitespace around", " \n{}\t ", nil},
		{"depth at the limit", `{"a":{"b":[1]}}`, nil},
		{"empty container at the limit", `[[[]]]`, nil},
		{"too deep", `{"a":{"b":[[1]]}}`, strictjson.ErrTooDeep},
		{"too deep empty", `[[[[]]]]`, strictjson.ErrTooDeep},
		{"duplicate top-level", `{"a":1,"a":2}`, strictjson.ErrDuplicate},
		{"duplicate nested", `{"x":[{"a":1,"a":1}]}`, strictjson.ErrDuplicate},
		{"duplicate by escape", `{"a":1,"\u0061":2}`, strictjson.ErrDuplicate},
		// GA-02: encoding/json's Decoder.Token turned a lone surrogate into
		// U+FFFD; the strict reader rejects it.
		{"lone surrogate", `{"a":"\ud800"}`, strictjson.ErrSyntax},
		{"lone surrogate key", `{"\udc00":1}`, strictjson.ErrSyntax},
		{"invalid UTF-8", "{\"a\":\"\xff\"}", strictjson.ErrSyntax},
		{"trailing value", `{} {}`, strictjson.ErrTrailing},
		{"trailing garbage", `{}x`, strictjson.ErrTrailing},
		{"unterminated", `{"a":1`, strictjson.ErrSyntax},
		{"empty", ``, strictjson.ErrSyntax},
		{"bad number", `{"a":01}`, strictjson.ErrSyntax},
		{"too large", `"` + strings.Repeat("x", 1<<10) + `"`, strictjson.ErrTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := strictjson.Check([]byte(c.in), lim)
			if c.want == nil {
				if err != nil {
					t.Fatalf("Check(%q) = %v, want nil", c.in, err)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("Check(%q) = %v, want %v", c.in, err, c.want)
			}
		})
	}
}

func TestCheckObject(t *testing.T) {
	if err := strictjson.CheckObject([]byte(` {"a":1}`), lim); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{`[1]`, `"x"`, `1`, `null`} {
		if err := strictjson.CheckObject([]byte(in), lim); !errors.Is(err, strictjson.ErrSyntax) {
			t.Fatalf("CheckObject(%q) = %v, want ErrSyntax", in, err)
		}
	}
}

func TestDecoderTokens(t *testing.T) {
	d, err := strictjson.NewDecoder([]byte(`{"s":"a\u00e9","n":-1.5e3,"t":true,"f":false,"z":null,"a":[]}`), lim)
	if err != nil {
		t.Fatal(err)
	}
	var got []any
	for {
		tok, err := d.Token()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, tok)
		if tok == json.Delim('}') {
			break
		}
	}
	want := []any{json.Delim('{'), "s", "aé", "n", json.Number("-1.5e3"), "t", true, "f", false, "z", nil, "a", json.Delim('['), json.Delim(']'), json.Delim('}')}
	if len(got) != len(want) {
		t.Fatalf("tokens %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("token %d = %#v, want %#v", i, got[i], want[i])
		}
	}
	if err := d.End(); err != nil {
		t.Fatal(err)
	}
}

func TestDecoderMoreAndStickyError(t *testing.T) {
	d, _ := strictjson.NewDecoder([]byte(`[1,"a","a"}`), lim)
	if _, err := d.Token(); err != nil {
		t.Fatal(err)
	}
	n := 0
	for d.More() {
		if _, err := d.Token(); err != nil {
			t.Fatal(err)
		}
		n++
	}
	if n != 3 {
		t.Fatalf("More saw %d elements, want 3", n)
	}
	_, err := d.Token()
	if !errors.Is(err, strictjson.ErrSyntax) {
		t.Fatalf("closing token = %v, want ErrSyntax", err)
	}
	if d.More() {
		t.Fatal("More after an error")
	}
	if _, again := d.Token(); !errors.Is(again, strictjson.ErrSyntax) {
		t.Fatalf("Token after an error = %v", again)
	}
	if !errors.Is(d.End(), strictjson.ErrSyntax) {
		t.Fatal("End after an error must return it")
	}
}

func TestDecoderValue(t *testing.T) {
	d, _ := strictjson.NewDecoder([]byte(`{"a": {"b":[1, 2]}, "c":"x"}`), lim)
	if _, err := d.Token(); err != nil {
		t.Fatal(err)
	}
	if k, _ := d.Token(); k != "a" {
		t.Fatalf("key %v", k)
	}
	v, err := d.Value()
	if err != nil || string(v) != `{"b":[1, 2]}` {
		t.Fatalf("Value = %q, %v", v, err)
	}
	if k, _ := d.Token(); k != "c" {
		t.Fatalf("key %v", k)
	}
	if v, err = d.Value(); err != nil || string(v) != `"x"` {
		t.Fatalf("Value = %q, %v", v, err)
	}
	if _, err := d.Token(); err != nil {
		t.Fatal(err)
	}
	if err := d.End(); err != nil {
		t.Fatal(err)
	}

	deep, _ := strictjson.NewDecoder([]byte(`{"a":{"b":[[1]]}}`), lim)
	_, _ = deep.Token()
	_, _ = deep.Token()
	if _, err := deep.Value(); !errors.Is(err, strictjson.ErrTooDeep) {
		t.Fatalf("Value of a too deep member = %v, want ErrTooDeep", err)
	}
	dup, _ := strictjson.NewDecoder([]byte(`{"a":{"b":1,"b":2}}`), lim)
	_, _ = dup.Token()
	_, _ = dup.Token()
	if _, err := dup.Value(); !errors.Is(err, strictjson.ErrDuplicate) {
		t.Fatalf("Value with a duplicate = %v, want ErrDuplicate", err)
	}
}

func TestNewDecoderNeedsDepth(t *testing.T) {
	if _, err := strictjson.NewDecoder([]byte(`{}`), strictjson.Limits{}); err == nil {
		t.Fatal("MaxDepth 0 accepted")
	}
}

func TestUnmarshal(t *testing.T) {
	type doc struct {
		A int `json:"a"`
	}
	var v doc
	if err := strictjson.Unmarshal([]byte(`{"a":2,"extra":1}`), &v, lim); err != nil || v.A != 2 {
		t.Fatalf("Unmarshal = %+v, %v", v, err)
	}
	if err := strictjson.Unmarshal([]byte(`{"a":1,"a":2}`), &v, lim); !errors.Is(err, strictjson.ErrDuplicate) {
		t.Fatalf("duplicate = %v", err)
	}
	if err := strictjson.Unmarshal([]byte(`{"a":"x"}`), &v, lim); !errors.Is(err, strictjson.ErrSchema) {
		t.Fatalf("type mismatch = %v", err)
	}
	if err := strictjson.UnmarshalKnown([]byte(`{"a":2,"extra":1}`), &v, lim); !errors.Is(err, strictjson.ErrSchema) {
		t.Fatalf("UnmarshalKnown with an unknown member = %v", err)
	}
	if err := strictjson.UnmarshalKnown([]byte(`{"a":3}`), &v, lim); err != nil || v.A != 3 {
		t.Fatalf("UnmarshalKnown = %+v, %v", v, err)
	}
	// Names match exactly: encoding/json's case folding would let "A"
	// (or "\u212a" for "k") stand in for a field.
	if err := strictjson.UnmarshalKnown([]byte(`{"A":4}`), &v, lim); !errors.Is(err, strictjson.ErrSchema) {
		t.Fatalf("UnmarshalKnown with a case-folded name = %v", err)
	}
	v = doc{}
	if err := strictjson.Unmarshal([]byte(`{"A":4}`), &v, lim); err != nil || v.A != 0 {
		t.Fatalf("Unmarshal with a case-folded name = %+v, %v", v, err)
	}
}

// FuzzCheck: whatever Check accepts is valid JSON for encoding/json, has no
// duplicate names, and Check never panics. A stream of the same bytes gets the
// same verdict; with a small bound the only other one is ErrTooLarge.
func FuzzCheck(f *testing.F) {
	for _, s := range []string{`{}`, `{"a":[1,{"b":null}]}`, `{"a":1,"a":2}`, `"\ud800"`, `[[[[[]]]]]`, "{\"\xff\":1}", ` [ 1 , "aé" ] x`, `123456789`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if strictjson.Check(data, strictjson.Limits{MaxBytes: 4096, MaxDepth: 4}) == nil && !json.Valid(data) {
			t.Fatalf("Check accepted invalid JSON %q", data)
		}
		if len(data) == 0 || len(data) > 4096 {
			return
		}
		same(t, "fuzz", string(data), strictjson.Limits{MaxDepth: 4})
		sameWithLittle(t, string(data), 1+int(data[0])+int(data[len(data)-1]), strictjson.Limits{MaxDepth: 4})
	})
}

func TestErrorNamesTheDuplicate(t *testing.T) {
	err := strictjson.Check([]byte(`{"x":[{"b/c":1,"b\/c":2}]}`), lim)
	se, ok := errors.AsType[*strictjson.Error](err)
	if !ok || !errors.Is(err, strictjson.ErrDuplicate) {
		t.Fatalf("err = %v", err)
	}
	if se.Pointer != "/x/0/b~1c" || se.Pointer.LastToken() != "b/c" {
		t.Fatalf("pointer = %q", se.Pointer)
	}
	if !strings.Contains(err.Error(), `"b/c"`) {
		t.Fatalf("message %q does not name the member", err)
	}
}

// MaxValues is exact, for tokens and for whole values, and holds wherever the
// document comes from. Without it nothing is counted.
//
// Task: TASK-0756 AC-01
// Task: TASK-0756 AC-03
func TestMaxValues(t *testing.T) {
	for _, tc := range []struct {
		in     string
		values int
	}{
		{`1`, 1},
		{`"x"`, 1},
		{`[]`, 1},
		{`{}`, 8},
		{`[1,"x",true,false,null]`, 6},
		{`[[],[1],{}]`, 12},
		{`{"a":1}`, 11},
		{`{"a":"b","c":["d",{"e":null}]}`, 26},
	} {
		for _, limit := range []int{0, tc.values, tc.values - 1} {
			if limit == 0 && tc.values == 1 {
				continue // one less is no limit here
			}
			var want error
			if limit == tc.values-1 {
				want = strictjson.ErrTooMany
			}
			same(t, tc.in, tc.in, strictjson.Limits{MaxDepth: 5, MaxValues: limit})
			for _, values := range []bool{false, true} {
				d, err := strictjson.NewDecoder([]byte(tc.in), strictjson.Limits{MaxDepth: 5, MaxValues: limit})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := walk(d, values); !errors.Is(err, want) || (want == nil) != (err == nil) {
					t.Errorf("%s with a limit of %d, whole values %v: %v, want %v", tc.in, limit, values, err, want)
				}
			}
		}
	}
}
