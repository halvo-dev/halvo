package configfile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/daemon/egg/template"
)

func regexEdits(key, pattern, value string) []Edit {
	return []Edit{{Key: key, Value: value, Type: TypeAuto, Matches: when(pattern), Replacement: replacement(value)}}
}

// replacement is the replacement of a template without placeholders.
func replacement(tpl string) []ReplacementPart {
	parts, _ := RenderReplacement(tpl, func(s string) (string, error) { return s, nil })
	return parts
}

var regexArrayCases = []struct {
	name  string
	json  string
	yaml  string
	edits []Edit
	wantJ string
	wantY string
	fails bool
}{
	// Array paths.
	{name: "index", json: `{"l":["a","b"]}`, yaml: "l:\n  - a # one\n  - b # two\nz: 1\n", edits: set1("l[1]", "c"),
		wantJ: "{\n  \"l\": [\n    \"a\",\n    \"c\"\n  ]\n}\n", wantY: "l:\n  - a # one\n  - c # two\nz: 1\n"},
	{name: "member of an element", json: `{"l":[{"p":1,"q":2}]}`, yaml: "l:\n  # first\n  - p: 1\n    q: 2\n", edits: set1("l[0].q", "3"),
		wantJ: "{\n  \"l\": [\n    {\n      \"p\": 1,\n      \"q\": 3\n    }\n  ]\n}\n", wantY: "l:\n  # first\n  - p: 1\n    q: 3\n"},
	{name: "index of an index", json: `{"l":[[1,2]]}`, yaml: "l:\n  - - 1\n    - 2\n", edits: set1("l[0][1]", "3"),
		wantJ: "{\n  \"l\": [\n    [\n      1,\n      3\n    ]\n  ]\n}\n", wantY: "l:\n  - - 1\n    - 3\n"},
	{name: "index with leading zeros", json: `{"l":[1,2]}`, yaml: "l:\n  - 1\n  - 2\n", edits: set1("l[001]", "3"),
		wantJ: "{\n  \"l\": [\n    1,\n    3\n  ]\n}\n", wantY: "l:\n  - 1\n  - 3\n"},
	{name: "array at the root", json: `[1,{"p":2}]`, yaml: "- 1\n- p: 2\n", edits: set1("[1].p", "3"),
		wantJ: "[\n  1,\n  {\n    \"p\": 3\n  }\n]\n", wantY: "- 1\n- p: 3\n"},
	{name: "every element", json: `{"l":[{"p":1},{"q":2}]}`, yaml: "l:\n  - p: 1\n  - q: 2\n", edits: set1("l[].p", "3"),
		wantJ: "{\n  \"l\": [\n    {\n      \"p\": 3\n    },\n    {\n      \"q\": 2,\n      \"p\": 3\n    }\n  ]\n}\n", wantY: "l:\n  - p: 3\n  - q: 2\n    p: 3\n"},
	{name: "every element below a wildcard", json: `{"s":{"a":{"l":[1,2]}}}`, yaml: "s:\n  a:\n    l:\n      - 1\n      - 2\n", edits: set1("s.*.l[]", "3"),
		wantJ: "{\n  \"s\": {\n    \"a\": {\n      \"l\": [\n        3,\n        3\n      ]\n    }\n  }\n}\n", wantY: "s:\n  a:\n    l:\n      - 3\n      - 3\n"},
	{name: "every element of an empty array", json: `{"l":[]}`, yaml: "l: []\n", edits: set1("l[]", "3"), wantJ: `{"l":[]}`, wantY: "l: []\n"},
	{name: "every element of a missing array", json: `{"x":1}`, yaml: "x: 1\n", edits: set1("l[].p", "3"), wantJ: `{"x":1}`, wantY: "x: 1\n"},
	{name: "index 0 creates a missing array", json: `{"x":1}`, yaml: "x: 1\n", edits: set1("l[0]", "3"),
		wantJ: "{\n  \"x\": 1,\n  \"l\": [\n    3\n  ]\n}\n", wantY: "x: 1\nl:\n  - 3\n"},
	{name: "edits share a created element", json: "<missing>", yaml: "<missing>", edits: append(set1("l[0].p", "1"), set1("l[0].q.r", "2")...),
		wantJ: "{\n  \"l\": [\n    {\n      \"p\": 1,\n      \"q\": {\n        \"r\": 2\n      }\n    }\n  ]\n}\n", wantY: "l:\n  - p: 1\n    q:\n      r: 2\n"},
	{name: "the first edit of an element wins", json: `{"l":[1]}`, yaml: "l:\n  - 1\n", edits: append(set1("l[0]", "2"), set1("l.0", "3")...),
		wantJ: "{\n  \"l\": [\n    2\n  ]\n}\n", wantY: "l:\n  - 2\n"},
	{name: "condition on an element", json: `{"l":["a","b"]}`, yaml: "l:\n  - a\n  - b\n", edits: []Edit{{Key: "l[]", Value: "b", Type: TypeAuto, When: when("a")}, {Key: "l[]", Value: "c", Type: TypeAuto, When: when("b")}},
		wantJ: "{\n  \"l\": [\n    \"b\",\n    \"c\"\n  ]\n}\n", wantY: "l:\n  - b\n  - c\n"},
	{name: "condition below a missing array never matches", json: `{"x":1}`, yaml: "x: 1\n", edits: []Edit{{Key: "l[7].p", Value: "b", Type: TypeAuto, When: when("a")}}, wantJ: `{"x":1}`, wantY: "x: 1\n"},
	{name: "index past the end", json: `{"l":[1]}`, yaml: "l:\n  - 1\n", edits: set1("l[1]", "2"), fails: true},
	{name: "index 0 of an empty array", json: `{"l":[]}`, yaml: "l: []\n", edits: set1("l[0]", "2"), fails: true},
	{name: "huge index of an array", json: `{"l":[1]}`, yaml: "l:\n  - 1\n", edits: set1("l[999999999]", "2"), fails: true},
	{name: "huge index of a missing array", json: `{}`, yaml: "{}\n", edits: set1("l[999999999]", "2"), fails: true},
	{name: "index beyond int64 of a missing array", json: `{}`, yaml: "{}\n", edits: set1("l[99999999999999999999]", "2"), fails: true},
	{name: "index on an object", json: `{"o":{"0":1}}`, yaml: "o:\n  \"0\": 1\n", edits: set1("o[0]", "2"), fails: true},
	{name: "every element of an object", json: `{"o":{"a":1}}`, yaml: "o:\n  a: 1\n", edits: set1("o[]", "2"), fails: true},
	{name: "index on a scalar", json: `{"s":1}`, yaml: "s: 1\n", edits: set1("s[0]", "2"), fails: true},
	{name: "index on null", json: `{"s":null}`, yaml: "s: null\n", edits: set1("s[0]", "2"), fails: true},
	{name: "container at an index", json: `{"l":[{"a":1}]}`, yaml: "l:\n  - a: 1\n", edits: set1("l[0]", "2"), fails: true},
	{name: "other brackets belong to the name", json: `{"a[b]":1,"c[0]d":1}`, yaml: "a[b]: 1\nc[0]d: 1\n", edits: append(set1("a[b]", "2"), set1("c[0]d", "3")...),
		wantJ: "{\n  \"a[b]\": 2,\n  \"c[0]d\": 3\n}\n", wantY: "a[b]: 2\nc[0]d: 3\n"},
	{name: "escaped brackets belong to the name", json: `{"a[0]":1}`, yaml: "a[0]: 1\n", edits: set1(`a\[0\]`, "2"), wantJ: "{\n  \"a[0]\": 2\n}\n", wantY: "a[0]: 2\n"},
	{name: "a wildcard finds names that look like indexes", json: `{"a[0]":{"p":1},"[]":{"p":1}}`, yaml: "a[0]:\n  p: 1\n\"[]\":\n  p: 1\n", edits: set1("*.p", "2"),
		wantJ: "{\n  \"a[0]\": {\n    \"p\": 2\n  },\n  \"[]\": {\n    \"p\": 2\n  }\n}\n", wantY: "a[0]:\n  p: 2\n\"[]\":\n  p: 2\n"},

	// Regex match and replace.
	{name: "regex with a group", json: `{"s":{"lobby":{"address":"localhost:25566"},"far":{"address":"192.0.2.7:25565"}}}`,
		yaml:  "s:\n  lobby:\n    address: localhost:25566 # local\n  far:\n    address: 192.0.2.7:25565\n",
		edits: regexEdits("s.*.address", `^(127\.0\.0\.1|localhost)(:\d{1,5})?$`, "172.30.0.1$2"),
		wantJ: "{\n  \"s\": {\n    \"lobby\": {\n      \"address\": \"172.30.0.1:25566\"\n    },\n    \"far\": {\n      \"address\": \"192.0.2.7:25565\"\n    }\n  }\n}\n",
		wantY: "s:\n  lobby:\n    address: \"172.30.0.1:25566\" # local\n  far:\n    address: 192.0.2.7:25565\n"},
	{name: "regex without its optional group", json: `{"a":"localhost"}`, yaml: "a: localhost\n", edits: regexEdits("a", `^localhost(:\d+)?$`, "db$1"), wantJ: "{\n  \"a\": \"db\"\n}\n", wantY: "a: db\n"},
	{name: "regex replaces every match", json: `{"a":"x-y-z"}`, yaml: "a: x-y-z\n", edits: regexEdits("a", `-`, "_"), wantJ: "{\n  \"a\": \"x_y_z\"\n}\n", wantY: "a: x_y_z\n"},
	{name: "regex keeps the text around the match", json: `{"a":"port 1 of 2"}`, yaml: "a: port 1 of 2\n", edits: regexEdits("a", `port \d`, "slot 9"), wantJ: "{\n  \"a\": \"slot 9 of 2\"\n}\n", wantY: "a: slot 9 of 2\n"},
	{name: "regex references", json: `{"a":"k=v"}`, yaml: "a: k=v\n", edits: regexEdits("a", `(?P<key>\w)=(\w)`, "${2}0 $key $$1 $3 $1x $"), wantJ: "{\n  \"a\": \"v0 k $1   $\"\n}\n", wantY: "a: v0 k $1   $\n"},
	{name: "group text is not expanded again", json: `{"a":"$2 b"}`, yaml: "a: $2 b\n", edits: regexEdits("a", `(\S+) (\S+)`, "$1!"), wantJ: "{\n  \"a\": \"$2!\"\n}\n", wantY: "a: $2!\n"},
	{name: "regex on an array element", json: `{"l":["a1","b2"]}`, yaml: "l:\n  - a1\n  - b2\n", edits: regexEdits("l[]", `^a(\d)$`, "c$1"), wantJ: "{\n  \"l\": [\n    \"c1\",\n    \"b2\"\n  ]\n}\n", wantY: "l:\n  - c1\n  - b2\n"},
	{name: "regex on a number", json: `{"a":1024}`, yaml: "a: 1024\n", edits: regexEdits("a", `^1`, "2"), wantJ: "{\n  \"a\": 2024\n}\n", wantY: "a: 2024\n"},
	{name: "regex result of type string", json: `{"a":"1"}`, yaml: "a: \"1\"\n", edits: []Edit{{Key: "a", Replacement: replacement("2"), Type: TypeString, Matches: when("1")}}, wantJ: "{\n  \"a\": \"2\"\n}\n", wantY: "a: \"2\"\n"},
	{name: "regex result does not fit the type", json: `{"a":"1"}`, yaml: "a: \"1\"\n", edits: []Edit{{Key: "a", Replacement: replacement("x"), Type: TypeInteger, Matches: when("1")}}, fails: true},
	{name: "regex without a match", json: `{"a":"b"}`, yaml: "a: b\n", edits: regexEdits("a", `^c$`, "d"), wantJ: `{"a":"b"}`, wantY: "a: b\n"},
	{name: "regex on a missing key", json: `{"x":1}`, yaml: "x: 1\n", edits: regexEdits("a", ``, "d"), wantJ: `{"x":1}`, wantY: "x: 1\n"},
	{name: "regex on null", json: `{"a":null}`, yaml: "a: null\n", edits: regexEdits("a", ``, "d"), wantJ: `{"a":null}`, wantY: "a: null\n"},
	{name: "regex matches the file as read", json: `{"a":"x"}`, yaml: "a: x\n", edits: append(regexEdits("a", `^x$`, "y"), regexEdits("a", `^y$`, "z")...), wantJ: "{\n  \"a\": \"y\"\n}\n", wantY: "a: y\n"},
	{name: "an unmatched regex leaves the key to the next edit", json: `{"a":"x"}`, yaml: "a: x\n", edits: append(regexEdits("a", `^q$`, "y"), set1("a", "z")...), wantJ: "{\n  \"a\": \"z\"\n}\n", wantY: "a: z\n"},
	{name: "regex result is escaped", json: `{"a":"x"}`, yaml: "a: x\n", edits: regexEdits("a", `x`, "q\"\nb: 1"), wantJ: "{\n  \"a\": \"q\\\"\\nb: 1\"\n}\n", wantY: "a: \"q\\\"\\nb: 1\"\n"},
	{name: "invalid regex", json: `{"a":"x"}`, yaml: "a: x\n", edits: regexEdits("a", `(`, "d"), fails: true},
	{name: "invalid regex on a missing key", json: `{}`, yaml: "{}\n", edits: regexEdits("a", `(?=x)`, "d"), fails: true},
}

// Task: TASK-0562 AC-01
func TestRegexAndArrayEdits(t *testing.T) {
	var j, y []parserCase
	for _, c := range regexArrayCases {
		j = append(j, parserCase{name: c.name, parser: JSON, in: c.json, edits: c.edits, want: c.wantJ, fails: c.fails})
		y = append(y, parserCase{name: c.name, parser: YAML, in: c.yaml, edits: c.edits, want: c.wantY, fails: c.fails})
	}
	t.Run("json", func(t *testing.T) { run(t, j) })
	t.Run("yaml", func(t *testing.T) { run(t, y) })
}

// A proxy configuration as the community eggs patch it, first on a missing
// file, then on the file a player's proxy has written.
// Task: TASK-0562 AC-01
func TestProxyConfigEdits(t *testing.T) {
	edits := []Edit{
		{Key: "listeners[0].query_port", Value: "25577", Type: TypeAuto},
		{Key: "listeners[0].host", Value: "0.0.0.0:25577", Type: TypeAuto},
		{Key: "servers.*.address", Replacement: replacement("172.30.0.1$2"), Type: TypeAuto, Matches: when(`^(127\.0\.0\.1|localhost)(:\d{1,5})?$`)},
	}
	run(t, []parserCase{
		{name: "missing", parser: YAML, in: "<missing>", edits: edits, want: "listeners:\n  - query_port: 25577\n    host: \"0.0.0.0:25577\"\n"},
		{name: "written", parser: YAML, edits: edits,
			in:   "# proxy\nservers:\n  hub:\n    motd: '&1Hub'\n    address: 127.0.0.1:25565 # keep\n    restricted: false\nlisteners:\n  - query_port: 1\n    motd: '&1Hi'\n    host: 0.0.0.0:1\n",
			want: "# proxy\nservers:\n  hub:\n    motd: '&1Hub'\n    address: \"172.30.0.1:25565\" # keep\n    restricted: false\nlisteners:\n  - query_port: 25577\n    motd: '&1Hi'\n    host: \"0.0.0.0:25577\"\n"},
	})
}

// A pattern works in every parser, and "regex:" in a literal condition is
// text like any other.
// Task: TASK-0566 AC-02
func TestPatternInEveryParser(t *testing.T) {
	literal := func(key string) []Edit {
		return []Edit{{Key: key, Value: "$1", Type: TypeAuto, When: when("regex:^(o)ld")}, {Key: key, Value: "$2", Type: TypeAuto, When: when("regex:")}}
	}
	for _, c := range []struct {
		name          string
		parser        Parser
		key, line, in string // in has one %s for the value
	}{
		{"properties", Properties, "a", "", "a=%s\nb=1\n"},
		{"file", File, "a ", "a ", "x\n%s\n"},
		{"json", JSON, "a", "", "{\n  \"a\": \"%s\"\n}\n"},
		{"yaml", YAML, "a", "", "a: %s # keep\n"},
		{"ini", INI, "s.a", "", "[s]\na=%s\n"},
		{"xml", XML, "r.*", "", "<r><a>%s</a><!-- keep --></r>"},
		{"xml attribute", XML, "r.a.@b", "", "<r><a b=\"%s\"/></r>"},
		{"toml", TOML, "a", "", "a = \"%s\" # keep\n"},
	} {
		file := func(value string) string { return fmt.Sprintf(c.in, c.line+value) }
		run(t, []parserCase{
			{name: c.name + " match", parser: c.parser, in: file("old-1"), edits: regexEdits(c.key, `(o)ld-(\d)`, "${2}n$1"), want: file("1no")},
			{name: c.name + " no match", parser: c.parser, in: file("old-1"), edits: regexEdits(c.key, `^x$`, "new"), want: file("old-1")},
			{name: c.name + " same result", parser: c.parser, in: file("old-1"), edits: append(regexEdits(c.key, `old`, "old"), set1(c.key, "new")...), want: file("old-1")},
			{name: c.name + " literal prefix", parser: c.parser, in: file("old-1"), edits: literal(c.key), want: file("old-1")},
			{name: c.name + " invalid pattern", parser: c.parser, in: file("old-1"), edits: regexEdits(c.key, `(`, "new"), fails: true},
			{name: c.name + " two conditions", parser: c.parser, in: file("old-1"), edits: []Edit{{Key: c.key, Type: TypeAuto, When: when("old-1"), Matches: when("old")}}, fails: true},
		})
	}
	run(t, []parserCase{
		{name: "literal prefix equals", parser: YAML, in: "a: regex:x\n", edits: []Edit{{Key: "a", Value: "$1", Type: TypeAuto, When: when("regex:x")}}, want: "a: $1\n"},
		{name: "each xml element has its own result", parser: XML, in: "<r><a>1</a><a>2</a><a>x</a></r>", edits: regexEdits("r.a", `^(\d)$`, "n$1"), want: "<r><a>n1</a><a>n2</a><a>x</a></r>"},
		{name: "the same result keeps the type", parser: TOML, in: "a = 1.50 # keep\nb = 'x'\n", edits: append(regexEdits("a", `^1`, "1"), regexEdits("b", `x`, "x")...), want: "a = 1.50 # keep\nb = 'x'\n"},
		{name: "a pattern creates nothing", parser: XML, in: "<r></r>", edits: regexEdits("r.a", ``, "n"), want: "<r></r>"},
		{name: "a missing key is no match", parser: Properties, in: "b=1\n", edits: regexEdits("a", ``, "n"), want: "b=1\n"},
	})
}

// The time limit also ends a list of patterns that all belong to one key.
// Task: TASK-0566 AC-02
func TestPatternsEndWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	reads := 0
	_, err := winners(ctx, append(regexEdits("a", `x`, "y"), regexEdits("a", `z`, "y")...), func(e Edit) string { return e.Key }, func(string) (string, bool) {
		reads++
		cancel()
		return "old", true
	})
	if !errors.Is(err, context.Canceled) || reads != 1 {
		t.Errorf("%d values read, %v", reads, err)
	}
}

// Except for toml, the other parsers keep brackets in their keys.
// Task: TASK-0562 AC-01
func TestArraysOnlyInTreeKeys(t *testing.T) {
	run(t, []parserCase{
		{name: "properties key", parser: Properties, in: "a[0]=x\n", edits: set1("a[0]", "y"), want: "a[0]=y\n"},
		{name: "ini key", parser: INI, in: "[s]\na[0]=x\n", edits: set1("s.a[0]", "y"), want: "[s]\na[0]=y\n"},
	})
	for _, p := range []Parser{INI, XML} {
		if ValidKey(p, `a\[0\]`) {
			t.Errorf("parser %d accepts escaped brackets", p)
		}
	}
}

func TestValidArrayKey(t *testing.T) {
	for key, want := range map[string]bool{
		"a[0]": true, "a[]": true, "a[0][1].b": true, "[0]": true, "a.[0]": true, "a[b]": true, "a[": true, "a]": true, "a[999999999]": true,
		"a[0].": false, "a[0]..b": false, ".[0]": false, `a\{`: false, `a\`: false, strings.Repeat("[0]", 64): true, strings.Repeat("[0]", 65): false,
	} {
		for _, p := range []Parser{JSON, YAML} {
			if got := ValidKey(p, key); got != want {
				t.Errorf("ValidKey(%d, %q) = %v", p, key, got)
			}
		}
	}
	if ValidKey(YAML, "<<[0]") {
		t.Error("a YAML merge key is valid with an index")
	}
}

// Every bound ends in a clear error that names the edit and never the
// content of the file.
// Task: TASK-0562 negative case 1
func TestRegexBounds(t *testing.T) {
	text := func(n int) string { return strings.Repeat("a", n) }
	for _, c := range []struct {
		name, pattern, value, current string
		reason                        string // empty: the edit succeeds
	}{
		{name: "pattern at the limit", pattern: text(MaxRegexPattern), value: "b", current: text(MaxRegexPattern)},
		{name: "pattern over the limit", pattern: text(MaxRegexPattern + 1), value: "b", current: "a", reason: "regular expression too long"},
		{name: "nested repetition", pattern: `((a{1,30}){1,30}){1,30}`, value: "b", current: "a", reason: "invalid regular expression"},
		{name: "repetition in a row", pattern: strings.Repeat(`\w{1,1000}`, 3), value: "b", current: "a", reason: "regular expression too complex"},
		{name: "repetition over the RE2 limit", pattern: `a{1001}`, value: "b", current: "a", reason: "invalid regular expression"},
		{name: "backtracking pattern is linear", pattern: `^(a+)+$`, value: "b", current: text(4096) + "!"},
		{name: "expensive pattern on a long value", pattern: `(.{1,500}x)+`, value: "b", current: text(MaxRegexValue), reason: "regular expression too complex for the value"},
		{name: "quadratic matches", pattern: `a.*?b|a`, value: "c", current: text(16 << 10), reason: "regular expression needs too much work for the value"},
		{name: "value at the limit", pattern: `^a`, value: "b", current: text(MaxRegexValue)},
		{name: "value over the limit", pattern: `^a`, value: "b", current: text(MaxRegexValue + 1), reason: "value too long for a regular expression"},
		{name: "result over the limit by its text", pattern: `a`, value: text(1024), current: text(65), reason: "regular expression result too long"},
		{name: "result over the limit by a group", pattern: `^(a+)$`, value: strings.Repeat("$1", 32<<10), current: text(32 << 10), reason: "regular expression result too long"},
		{name: "result over the limit by the rest", pattern: `^a`, value: "bb", current: text(MaxRegexValue), reason: "regular expression result too long"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for parser, in := range map[Parser]string{JSON: `{"key":"` + c.current + `"}`, YAML: "key: " + c.current + "\n"} {
				start := time.Now()
				_, err := Apply(context.Background(), parser, []byte(in), regexEdits("key", c.pattern, c.value))
				if took := time.Since(start); took > PerFileTimeout && !raceEnabled {
					t.Errorf("parser %d took %v", parser, took)
				}
				if c.reason == "" {
					if err != nil {
						t.Errorf("parser %d: %v", parser, err)
					}
					continue
				}
				want := `config edit "key": config patch failed: ` + c.reason
				if !errors.Is(err, ErrPatch) || err.Error() != want {
					t.Errorf("parser %d: err = %v, want %s", parser, err, want)
				}
			}
		})
	}
}

// Many targets cannot multiply a value or the path above them past the file
// limits before the result is measured.
// Task: TASK-0562 negative case 1
func TestTargetBounds(t *testing.T) {
	elements := "[" + strings.Repeat(`"a",`, 50000) + `"a"]`
	long := strings.Repeat("k", 1<<20)
	for _, c := range []struct {
		name, in, reason string
		edits            []Edit
	}{
		{name: "values", in: elements, edits: set1("[]", strings.Repeat("b", 64<<10)), reason: "result too large"},
		{name: "regex results", in: elements, edits: regexEdits("[]", "a", strings.Repeat("$0", 32<<10)), reason: "result too large"},
		{name: "paths", in: `{"` + long + `":` + elements + `}`, edits: set1("*[]", "b"), reason: "too many targets"},
		{name: "deep document", in: strings.Repeat("[", MaxDepth+1) + strings.Repeat("]", MaxDepth+1), edits: set1("[0]", "b"), reason: "JSON too deep"},
		{name: "huge file", in: strings.Repeat(" ", MaxFileBytes) + "[]", edits: set1("[0]", "b"), reason: "file too large"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Apply(context.Background(), JSON, []byte(c.in), c.edits)
			if want := "config patch failed: " + c.reason; !errors.Is(err, ErrPatch) || err.Error() != want {
				t.Fatalf("err = %v, want %s", err, want)
			}
		})
	}
}

// FuzzConfigPath checks the json and yaml path parser: accepted paths are
// bounded and survive being written again, an escaped name is always one
// literal segment, and an edit of an empty file creates a small document that
// the same edit does not change again.
// Task: TASK-0562 AC-02
func FuzzConfigPath(f *testing.F) {
	for _, s := range []string{"a", "a.b", "a[0].b", "a[]", "[0][0]", "a.[0]", "*[0].*", "a[b]", "a[0]b[1]", `a\[0\]`, `a\\[0]`, "a[999999999999999999999]", "a[", "a]", "a[0].", "a[0]..b", "<<[0]"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, key string) {
		if key != "" {
			literal, err := splitTreePath(escapeTreeSegment(key))
			if err != nil || len(literal) != 1 || literal[0].text != key || literal[0].array {
				t.Fatalf("escaped name parses to %+v, %v", literal, err)
			}
		}
		segments, err := splitTreePath(key)
		if err != nil {
			if ValidKey(JSON, key) || ValidKey(YAML, key) {
				t.Fatal("a refused path is a valid key")
			}
			return
		}
		if len(segments) == 0 || len(segments) > MaxDepth {
			t.Fatalf("%d segments", len(segments))
		}
		var again []string
		for _, s := range segments {
			switch {
			case s.array && s.wildcard:
				again = append(again, "[]")
			case s.array:
				if s.index < 0 || s.index > MaxNodes || s.text != "" {
					t.Fatalf("array segment %+v", s)
				}
				again = append(again, "["+strconv.Itoa(s.index)+"]")
			default:
				again = append(again, escapeTreeSegment(s.text))
			}
		}
		second, err := splitTreePath(strings.Join(again, "."))
		if err != nil || len(second) != len(segments) {
			t.Fatalf("written again: %+v, %v; want %+v", second, err, segments)
		}
		for i := range segments {
			if second[i] != segments[i] {
				t.Fatalf("segment %d written again: %+v, want %+v", i, second[i], segments[i])
			}
		}
		for _, parser := range []Parser{JSON, YAML} {
			if !utf8.ValidString(key) || !ValidKey(parser, key) {
				continue
			}
			first, err := Apply(context.Background(), parser, nil, set1(key, "1"))
			if err != nil {
				if !errors.Is(err, ErrPatch) {
					t.Fatal(err)
				}
				continue
			}
			if len(first) > 64<<10 {
				t.Fatalf("%d bytes created", len(first))
			}
			if len(first) == 0 {
				continue // only wildcards: nothing to create
			}
			second, err := Apply(context.Background(), parser, first, set1(key, "1"))
			if err != nil || !bytes.Equal(first, second) {
				t.Fatalf("not idempotent: %v\n%q\n%q", err, first, second)
			}
		}
	})
}

// FuzzConfigRegex renders a replacement template with the daemon's renderer
// and one variable, and compares the bounded replacement with the unbounded
// one of the standard library. There the placeholder is a character that ends
// every reference, and the variable takes its place only in the result: its
// text never names or completes a group (S-05).
// Task: TASK-0562 AC-02
func FuzzConfigRegex(f *testing.F) {
	const placeholder, mark = "{{var.S}}", "\x00"
	f.Add(`^(127\.0\.0\.1|localhost)(:\d+)?$`, "10.0.0.1$2", "", "localhost:25565")
	f.Add(`(?P<n>a)|b*`, "${n}$1x$$ $", "", "abba")
	f.Add(`((a{1,30}){1,30}){1,30}`, "$0$0", "", "aaaa")
	f.Add(`\b`, "${01}${1", "", "ä b")
	f.Add(`a.*?b|a`, "$9", "", "aaaaaaaa")
	f.Add(`^(old)(-x)$`, "cost ${{var.S}}", "$1", "old-x")
	f.Add(`^(old)(-x)$`, "$2{{var.S}}", "25565", "old-x")
	f.Add(`^(?P<n>old)(-x)$`, "$$${{var.S}}$n{{var.S}}", "{n}", "old-x")
	f.Add(`(o)`, "${1{{var.S}}", "}", "old")
	f.Fuzz(func(t *testing.T, pattern, tpl, variable, current string) {
		if !utf8.ValidString(pattern+tpl+variable+current) || strings.Contains(tpl+variable+current, mark) {
			return // Apply refuses invalid UTF-8; the mark must be unique
		}
		render := func(s string) (string, error) {
			return template.Render(s, template.Context{Vars: map[string]string{"S": variable}})
		}
		if _, err := render(tpl); err != nil {
			return
		}
		parts, err := RenderReplacement(tpl, render)
		if err != nil {
			t.Fatalf("a valid template is refused in parts: %v", err)
		}
		start := time.Now()
		edit, err := compileRegexEdit(Edit{Replacement: parts, Matches: &pattern})
		got, matched := "", false
		if err == nil {
			got, matched, err = edit.replace(current)
		}
		if took := time.Since(start); took > PerFileTimeout && !raceEnabled {
			t.Fatalf("took %v", took)
		}
		if err != nil {
			if !errors.Is(err, ErrPatch) {
				t.Fatal(err)
			}
			return
		}
		if len(got) > MaxRegexValue {
			t.Fatalf("%d bytes", len(got))
		}
		re := regexp.MustCompile(pattern)
		if matched != re.MatchString(current) {
			t.Fatalf("matched = %v", matched)
		}
		marked := strings.ReplaceAll(tpl, placeholder, mark)
		if !matched || strings.Contains(marked, "{{") || len(tpl)*len(current) >= 1<<20 {
			return // the oracle knows no other placeholder and has no bounds
		}
		if want := strings.ReplaceAll(re.ReplaceAllString(current, marked), mark, variable); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}
