package configfile

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func when(s string) *string { return &s }

type parserCase struct {
	name   string
	in     string
	edits  []Edit
	want   string // golden output; ignored when fails
	fails  bool
	parser Parser
}

func run(t *testing.T, cases []parserCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var in []byte
			if c.in != "<missing>" {
				in = []byte(c.in)
			}
			got, err := Apply(context.Background(), c.parser, in, c.edits)
			if c.fails {
				if !errors.Is(err, ErrPatch) {
					t.Fatalf("err = %v, want ErrPatch (output %q)", err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if string(got) != c.want {
				t.Fatalf("got\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

func set1(key, value string) []Edit { return []Edit{{Key: key, Value: value, Type: TypeAuto}} }

// AC-23: properties rows of the parser table.
// AC: SPEC-0002 AC-23
func TestProperties(t *testing.T) {
	P := Properties
	run(t, []parserCase{
		{name: "replace", parser: P, in: "a=1\nb=2\n", edits: set1("b", "x"), want: "a=1\nb=x\n"},
		{name: "append when missing", parser: P, in: "a=1\n", edits: set1("c", "3"), want: "a=1\nc=3\n"},
		{name: "append to a file without final newline", parser: P, in: "a=1", edits: set1("c", "3"), want: "a=1\nc=3\n"},
		{name: "missing file is created", parser: P, in: "<missing>", edits: set1("eula", "true"), want: "eula=true\n"},
		{name: "comments and blanks kept byte for byte", parser: P, in: "# c=1\n! x\n\n   \t\na=1\n", edits: set1("a", "2"), want: "# c=1\n! x\n\n   \t\na=2\n"},
		{name: "comment line does not continue", parser: P, in: "# end \\\na=1\n", edits: set1("a", "2"), want: "# end \\\na=2\n"},
		{name: "continuation lines become one line", parser: P, in: "a=1\\\n   2\\\n 3\nb=4\n", edits: set1("a", "x"), want: "a=x\nb=4\n"},
		{name: "even backslashes do not continue", parser: P, in: "a=1\\\\\nb=2\n", edits: set1("b", "x"), want: "a=1\\\\\nb=x\n"},
		{name: "every logical line with the key", parser: P, in: "a=1\nb=2\na=3\n", edits: set1("a", "x"), want: "a=x\nb=2\na=x\n"},
		{name: "colon separator kept", parser: P, in: "a: 1\n", edits: set1("a", "2"), want: "a:2\n"},
		{name: "whitespace separator becomes =", parser: P, in: "a 1\n", edits: set1("a", "2"), want: "a=2\n"},
		{name: "escaped key matched and written escaped", parser: P, in: "my\\ key\\=x=1\n", edits: set1("my key=x", "2"), want: "my\\ key\\=x=2\n"},
		{name: "unicode escape in the key", parser: P, in: "\\u0041b=1\n", edits: set1("Ab", "2"), want: "Ab=2\n"},
		{name: "colon escape in the key", parser: P, in: "a\\:b=1\n", edits: set1("a:b", "2"), want: "a\\:b=2\n"},
		{name: "value escaping", parser: P, in: "", edits: set1("k", " lead\\back\nline"), want: "k=\\ lead\\\\back\\nline\n"},
		{name: "non-ASCII kept as UTF-8", parser: P, in: "motd=a\n", edits: set1("motd", "Grüße 😀"), want: "motd=Grüße 😀\n"},
		{name: "CRLF line endings kept", parser: P, in: "a=1\r\nb=2\r\n", edits: set1("c", "3"), want: "a=1\r\nb=2\r\nc=3\r\n"},
		{name: "condition matches the snapshot", parser: P, in: "level=a\n", edits: []Edit{{Key: "level", Value: "b", When: when("a")}, {Key: "level", Value: "c", When: when("b")}}, want: "level=b\n"},
		{name: "condition on a missing key never matches", parser: P, in: "x=1\n", edits: []Edit{{Key: "level", Value: "b", When: when("")}}, want: "x=1\n"},
		{name: "first matching edit wins", parser: P, in: "k=a\n", edits: []Edit{{Key: "k", Value: "1"}, {Key: "k", Value: "2"}}, want: "k=1\n"},
		{name: "unescaped value compared", parser: P, in: "k=\\u0061\n", edits: []Edit{{Key: "k", Value: "b", When: when("a")}}, want: "k=b\n"},
		{name: "malformed unicode escape", parser: P, in: "k=\\u00zz\n", edits: set1("k", "1"), fails: true},
		{name: "truncated unicode escape", parser: P, in: "k=\\u00", edits: set1("k", "1"), fails: true},
		{name: "invalid UTF-8", parser: P, in: "k=\xff\n", edits: set1("k", "1"), fails: true},
		{name: "empty key", parser: P, in: "", edits: set1("", "1"), fails: true},
	})
}

// AC-23: file rows of the parser table.
// AC: SPEC-0002 AC-23
func TestFileParser(t *testing.T) {
	F := File
	run(t, []parserCase{
		{name: "every line with the prefix", parser: F, in: "port 1\nname x\nport 2\n", edits: set1("port", "port 25565"), want: "port 25565\nname x\nport 25565\n"},
		{name: "append when missing", parser: F, in: "name x", edits: set1("port", "port 1"), want: "name x\nport 1\n"},
		{name: "missing file", parser: F, in: "<missing>", edits: set1("a", "a=1"), want: "a=1\n"},
		{name: "condition on the first matching line", parser: F, in: "mode=a\n", edits: []Edit{{Key: "mode", Value: "mode=b", When: when("mode=a")}, {Key: "mode", Value: "mode=c", When: when("mode=b")}}, want: "mode=b\n"},
		{name: "CRLF kept", parser: F, in: "a 1\r\n", edits: set1("a", "a 2"), want: "a 2\r\n"},
		{name: "value with a newline is refused", parser: F, in: "a\n", edits: set1("a", "a\ninjected"), fails: true},
		{name: "empty prefix is refused", parser: F, in: "a\n", edits: set1("", "x"), fails: true},
	})
}

var treeCases = []struct {
	name  string
	json  string
	yaml  string
	edits []Edit
	wantJ string
	wantY string
	fails bool
}{
	{name: "member on an object", json: `{"a":1,"b":"x"}`, yaml: "a: 1\nb: x\n", edits: set1("b", "y"), wantJ: "{\n  \"a\": 1,\n  \"b\": \"y\"\n}\n", wantY: "a: 1\nb: y\n"},
	{name: "missing last member is created", json: `{"a":1}`, yaml: "a: 1\n", edits: set1("c", "true"), wantJ: "{\n  \"a\": 1,\n  \"c\": true\n}\n", wantY: "a: 1\nc: true\n"},
	{name: "missing middle member creates an object", json: `{}`, yaml: "{}\n", edits: set1("a.b.c", "5"), wantJ: "{\n  \"a\": {\n    \"b\": {\n      \"c\": 5\n    }\n  }\n}\n", wantY: "a:\n  b:\n    c: 5\n"},
	{name: "array index in range", json: `{"l":[1,2]}`, yaml: "l:\n  - 1\n  - 2\n", edits: set1("l.1", "9"), wantJ: "{\n  \"l\": [\n    1,\n    9\n  ]\n}\n", wantY: "l:\n  - 1\n  - 9\n"},
	{name: "array index out of range", json: `{"l":[1]}`, yaml: "l: [1]\n", edits: set1("l.1", "9"), fails: true},
	{name: "digits segment on an object is a key", json: `{"o":{}}`, yaml: "o: {}\n", edits: set1("o.0", "x"), wantJ: "{\n  \"o\": {\n    \"0\": \"x\"\n  }\n}\n", wantY: "o:\n  \"0\": x\n"},
	{name: "wildcard over object members", json: `{"s":{"a":{"p":1},"b":{"p":2}}}`, yaml: "s:\n  a:\n    p: 1\n  b:\n    p: 2\n", edits: set1("s.*.p", "7"), wantJ: "{\n  \"s\": {\n    \"a\": {\n      \"p\": 7\n    },\n    \"b\": {\n      \"p\": 7\n    }\n  }\n}\n", wantY: "s:\n  a:\n    p: 7\n  b:\n    p: 7\n"},
	{name: "wildcard over array elements", json: `{"l":[{"p":1},{"p":2}]}`, yaml: "l:\n  - p: 1\n  - p: 2\n", edits: set1("l.*.p", "0"), wantJ: "{\n  \"l\": [\n    {\n      \"p\": 0\n    },\n    {\n      \"p\": 0\n    }\n  ]\n}\n", wantY: "l:\n  - p: 0\n  - p: 0\n"},
	{name: "wildcard matching nothing is a no-op", json: `{"s":{}}`, yaml: "s: {}\n", edits: set1("s.*.p", "7"), wantJ: `{"s":{}}`, wantY: "s: {}\n"},
	{name: "wildcard below a missing member is a no-op", json: `{"x":1}`, yaml: "x: 1\n", edits: set1("s.*.p", "7"), wantJ: `{"x":1}`, wantY: "x: 1\n"},
	{name: "path through a scalar", json: `{"a":1}`, yaml: "a: 1\n", edits: set1("a.b", "2"), fails: true},
	{name: "path through null", json: `{"a":null}`, yaml: "a: null\n", edits: set1("a.b", "2"), fails: true},
	{name: "object at the last segment", json: `{"a":{"b":1}}`, yaml: "a:\n  b: 1\n", edits: set1("a", "2"), fails: true},
	{name: "array at the last segment", json: `{"a":[1]}`, yaml: "a: [1]\n", edits: set1("a", "2"), fails: true},
	{name: "non-index segment on an array", json: `{"a":[1]}`, yaml: "a: [1]\n", edits: set1("a.x", "2"), fails: true},
	{name: "escaped dot is a literal dot", json: `{"a.b":1}`, yaml: "a.b: 1\n", edits: set1(`a\.b`, "2"), wantJ: "{\n  \"a.b\": 2\n}\n", wantY: "a.b: 2\n"},
	{name: "type string keeps digits a string", json: `{"a":1}`, yaml: "a: 1\n", edits: []Edit{{Key: "a", Value: "25565", Type: TypeString}}, wantJ: "{\n  \"a\": \"25565\"\n}\n", wantY: "a: \"25565\"\n"},
	{name: "type integer", json: `{"a":"x"}`, yaml: "a: x\n", edits: []Edit{{Key: "a", Value: "-12", Type: TypeInteger}}, wantJ: "{\n  \"a\": -12\n}\n", wantY: "a: -12\n"},
	{name: "type integer refuses a non-integer", json: `{}`, yaml: "{}\n", edits: []Edit{{Key: "a", Value: "1.5", Type: TypeInteger}}, fails: true},
	{name: "type integer refuses a leading zero", json: `{}`, yaml: "{}\n", edits: []Edit{{Key: "a", Value: "01", Type: TypeInteger}}, fails: true},
	{name: "type boolean", json: `{}`, yaml: "{}\n", edits: []Edit{{Key: "a", Value: "false", Type: TypeBoolean}}, wantJ: "{\n  \"a\": false\n}\n", wantY: "a: false\n"},
	{name: "type boolean refuses other text", json: `{}`, yaml: "{}\n", edits: []Edit{{Key: "a", Value: "yes", Type: TypeBoolean}}, fails: true},
	{name: "type auto picks a string", json: `{}`, yaml: "{}\n", edits: set1("a", "hello world"), wantJ: "{\n  \"a\": \"hello world\"\n}\n", wantY: "a: hello world\n"},
	{name: "key order kept", json: `{"z":1,"a":2,"m":3}`, yaml: "z: 1\na: 2\nm: 3\n", edits: set1("a", "0"), wantJ: "{\n  \"z\": 1,\n  \"a\": 0,\n  \"m\": 3\n}\n", wantY: "z: 1\na: 0\nm: 3\n"},
	{name: "conditional mapping uses the snapshot", json: `{"v":"a"}`, yaml: "v: a\n", edits: []Edit{{Key: "v", Value: "b", Type: TypeAuto, When: when("a")}, {Key: "v", Value: "c", Type: TypeAuto, When: when("b")}}, wantJ: "{\n  \"v\": \"b\"\n}\n", wantY: "v: b\n"},
	{name: "condition on a missing key never matches", json: `{}`, yaml: "{}\n", edits: []Edit{{Key: "v", Value: "b", Type: TypeAuto, When: when("")}}, wantJ: `{}`, wantY: "{}\n"},
	{name: "missing file", json: "<missing>", yaml: "<missing>", edits: set1("a", "1"), wantJ: "{\n  \"a\": 1\n}\n", wantY: "a: 1\n"},
	{name: "invalid dot path key", json: `{}`, yaml: "{}\n", edits: set1(`a\b`, "1"), fails: true},
	{name: "empty segment", json: `{}`, yaml: "{}\n", edits: set1("a..b", "1"), fails: true},
	{name: "duplicate keys", json: `{"a":1,"a":2}`, yaml: "a: 1\na: 2\n", edits: set1("b", "1"), fails: true},
	{name: "syntax error", json: `{"a":`, yaml: "a: [\n", edits: set1("b", "1"), fails: true},
}

// AC-23: json and yaml rows of the parser table and every dot-path case.
// AC: SPEC-0002 AC-23
func TestJSONAndYAML(t *testing.T) {
	var j, y []parserCase
	for _, c := range treeCases {
		j = append(j, parserCase{name: c.name, parser: JSON, in: c.json, edits: c.edits, want: c.wantJ, fails: c.fails})
		y = append(y, parserCase{name: c.name, parser: YAML, in: c.yaml, edits: c.edits, want: c.wantY, fails: c.fails})
	}
	t.Run("json", func(t *testing.T) { run(t, j) })
	t.Run("yaml", func(t *testing.T) { run(t, y) })
}

func TestJSONLimits(t *testing.T) {
	deep := strings.Repeat("[", 65) + strings.Repeat("]", 65)
	ok := strings.Repeat("[", 64) + strings.Repeat("]", 64)
	wide := "[" + strings.Repeat("0,", 100000) + "0]"
	run(t, []parserCase{
		{name: "depth 65", parser: JSON, in: deep, edits: nil, fails: true},
		{name: "nodes over the limit", parser: JSON, in: wide, edits: nil, fails: true},
		{name: "trailing data", parser: JSON, in: `{} {}`, edits: nil, fails: true},
		{name: "invalid UTF-8", parser: JSON, in: "{\"a\":\"\xff\"}", fails: true},
		{name: "file over 8 MiB", parser: JSON, in: `"` + strings.Repeat("a", MaxFileBytes) + `"`, fails: true},
	})
	if _, err := Apply(context.Background(), JSON, []byte(ok), nil); err != nil {
		t.Fatalf("depth 64 refused: %v", err)
	}
}

// AC-23, D8: YAML anchors, aliases, merge keys, tags and deep documents are
// refused; comments are kept where the node API keeps them.
// AC: SPEC-0002 AC-23
func TestYAMLRefusalsAndComments(t *testing.T) {
	laughs := "a: &a [x,x,x,x,x,x,x,x,x]\nb: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a]\nc: [*b,*b,*b,*b,*b,*b,*b,*b,*b]\n"
	run(t, []parserCase{
		{name: "anchor", parser: YAML, in: "a: &x 1\n", edits: set1("b", "1"), fails: true},
		{name: "alias", parser: YAML, in: "a: &x 1\nb: *x\n", edits: set1("c", "1"), fails: true},
		{name: "billion laughs", parser: YAML, in: laughs, edits: set1("d", "1"), fails: true},
		{name: "merge key", parser: YAML, in: "base: {a: 1}\nx:\n  <<: {a: 2}\n", edits: set1("c", "1"), fails: true},
		{name: "explicit tag", parser: YAML, in: "a: !!str 1\n", edits: set1("c", "1"), fails: true},
		{name: "custom tag", parser: YAML, in: "a: !evil x\n", edits: set1("c", "1"), fails: true},
		{name: "deep", parser: YAML, in: strings.Repeat("[", 70) + strings.Repeat("]", 70) + "\n", edits: nil, fails: true},
		{name: "two documents", parser: YAML, in: "a: 1\n---\nb: 2\n", edits: nil, fails: true},
		{name: "comment kept", parser: YAML, in: "# head\na: 1 # line\nb: 2\n", edits: set1("a", "3"), want: "# head\na: 3 # line\nb: 2\n"},
	})
}

func TestTimeout(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, p := range []Parser{Properties, File, JSON, YAML} {
		_, err := Apply(ctx, p, []byte(strings.Repeat("a=1\n", 10000)), set1("a", "2"))
		if p == JSON || p == YAML {
			continue // a syntax error may be found before the deadline check
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("parser %d: %v", p, err)
		}
	}
}

func TestValidKey(t *testing.T) {
	for _, c := range []struct {
		p    Parser
		key  string
		want bool
	}{{Properties, "a b", true}, {File, "x", true}, {JSON, "a.b", true}, {JSON, `a\.b`, true}, {JSON, `a\\b`, true}, {JSON, `a\b`, false}, {YAML, "a.", false}, {JSON, "", false}, {JSON, strings.Repeat("a.", 64) + "a", false}} {
		if got := ValidKey(c.p, c.key); got != c.want {
			t.Errorf("ValidKey(%d, %q) = %v", c.p, c.key, got)
		}
	}
}

// A YAML edit key segment "<<" would write a merge key, which the parser
// rejects when it reads the file again (FuzzYAMLConfig crasher 90a59d01).
func TestYAMLMergeKeySegmentIsInvalid(t *testing.T) {
	for _, key := range []string{"<<", "a.<<", "<<.b"} {
		if ValidKey(YAML, key) {
			t.Errorf("ValidKey(YAML, %q) = true, want false", key)
		}
		if _, err := Apply(context.Background(), YAML, []byte(""), []Edit{{Key: key, Value: "0", Type: TypeAuto}}); err == nil {
			t.Errorf("Apply(YAML, %q) succeeded, want an error", key)
		}
	}
	if !ValidKey(JSON, "<<") {
		t.Error(`ValidKey(JSON, "<<") = false; "<<" is an ordinary JSON key`)
	}
}
