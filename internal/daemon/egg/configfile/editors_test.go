package configfile

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// SPEC-0014 AC-07: ini vectors (D17, D46).
// AC: SPEC-0014 AC-07
func TestINI(t *testing.T) {
	I := INI
	run(t, []parserCase{
		{name: "value in a section, layout and comments kept", parser: I, in: "; head\n[server]\nport = 1 \n# x\nname=a\n", edits: set1("server.port", "25565"), want: "; head\n[server]\nport = 25565\n# x\nname=a\n"},
		{name: "global key before the first section", parser: I, in: "a=1\n[s]\na=2\n", edits: set1("a", "9"), want: "a=9\n[s]\na=2\n"},
		{name: "missing global key after the global entries", parser: I, in: "a=1\n\n[s]\nb=2\n", edits: set1("c", "3"), want: "a=1\nc=3\n\n[s]\nb=2\n"},
		{name: "missing global key before the first header", parser: I, in: "[s]\nb=2\n", edits: set1("c", "3"), want: "c=3\n[s]\nb=2\n"},
		{name: "missing key after the last entry, style copied", parser: I, in: "[s]\n  a = 1\n\n[t]\nx=0\n", edits: set1("s.b", "2"), want: "[s]\n  a = 1\n  b = 2\n\n[t]\nx=0\n"},
		{name: "missing key in an empty section", parser: I, in: "[s]\n[t]\nx = 0\n", edits: set1("s.b", "2"), want: "[s]\nb = 2\n[t]\nx = 0\n"},
		{name: "missing section appended", parser: I, in: "[s]\na=1\n", edits: []Edit{{Key: "t.b", Value: "2"}, {Key: "t.c", Value: "3"}}, want: "[s]\na=1\n\n[t]\nb=2\nc=3\n"},
		{name: "missing section in a file without final newline", parser: I, in: "[s]\na=1", edits: set1("t.b", "2"), want: "[s]\na=1\n\n[t]\nb=2\n"},
		{name: "missing file", parser: I, in: "<missing>", edits: []Edit{{Key: "g", Value: "1"}, {Key: "s.a", Value: "x"}}, want: "g=1\n\n[s]\na=x\n"},
		{name: "every line of a repeated section", parser: I, in: "[s]\na=1\n[t]\na=x\n[s]\na=2\n", edits: set1("s.a", "9"), want: "[s]\na=9\n[t]\na=x\n[s]\na=9\n"},
		{name: "escaped dot in a section name", parser: I, in: "[/Script/Engine.GameSession]\nMaxPlayers=16\n", edits: set1(`/Script/Engine\.GameSession.MaxPlayers`, "32"), want: "[/Script/Engine.GameSession]\nMaxPlayers=32\n"},
		{name: "header with a comment", parser: I, in: "[s] ; c\na=1\n", edits: set1("s.a", "2"), want: "[s] ; c\na=2\n"},
		{name: "a header with trailing text ends the section and is opaque", parser: I, in: "[a]\nx=1\n[b] junk\nx=2\n", edits: set1("a.x", "9"), want: "[a]\nx=9\n[b] junk\nx=2\n"},
		{name: "a line starting with [ without ] ends the section", parser: I, in: "[a]\nx=1\n[b\nx=2\n", edits: set1("a.x", "9"), want: "[a]\nx=9\n[b\nx=2\n"},
		{name: "only = separates: a key: value line is not an entry", parser: I, in: "[a]\nx: 1\n", edits: set1("a.x", "9"), want: "[a]\nx=9\nx: 1\n"},
		{name: "lines without = kept", parser: I, in: "[s]\njunk line\na=1\n", edits: set1("s.a", "2"), want: "[s]\njunk line\na=2\n"},
		{name: "CRLF and BOM kept", parser: I, in: "\ufeffa=1\r\n[s]\r\nb=2\r\n", edits: []Edit{{Key: "a", Value: "x"}, {Key: "s.c", Value: "3"}}, want: "\ufeffa=x\r\n[s]\r\nb=2\r\nc=3\r\n"},
		{name: "BOM stays first before an inserted global key", parser: I, in: "\ufeff[s]\nb=2\n", edits: set1("c", "3"), want: "\ufeffc=3\n[s]\nb=2\n"},
		{name: "names are case-sensitive", parser: I, in: "[S]\nA=1\n", edits: set1("S.a", "2"), want: "[S]\nA=1\na=2\n"},
		{name: "unchanged value leaves the file unchanged", parser: I, in: "[s]\na = 1   \n", edits: set1("s.a", "1"), want: "[s]\na = 1   \n"},
		{name: "conditional mapping uses the snapshot", parser: I, in: "[s]\nv=a\n", edits: []Edit{{Key: "s.v", Value: "b", When: when("a")}, {Key: "s.v", Value: "c", When: when("b")}}, want: "[s]\nv=b\n"},
		{name: "condition on a missing key never matches", parser: I, in: "[s]\n", edits: []Edit{{Key: "s.v", Value: "b", When: when("")}}, want: "[s]\n"},
		{name: "condition compares the trimmed value", parser: I, in: "[s]\nv =  a  \n", edits: []Edit{{Key: "s.v", Value: "b", When: when("a")}}, want: "[s]\nv =  b\n"},
		{name: "value with a line break", parser: I, in: "[s]\n", edits: set1("s.a", "x\n[evil]"), fails: true},
		{name: "value with surrounding blanks", parser: I, in: "[s]\n", edits: set1("s.a", " x"), fails: true},
		{name: "three segments", parser: I, in: "", edits: set1("a.b.c", "1"), fails: true},
		{name: "wildcard", parser: I, in: "", edits: set1("*.c", "1"), fails: true},
		{name: "invalid UTF-8", parser: I, in: "a=\xff\n", edits: set1("a", "1"), fails: true},
	})
}

// SPEC-0014 AC-07: xml vectors (D17, D46).
// AC: SPEC-0014 AC-07
func TestXML(t *testing.T) {
	X := XML
	doc := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!-- head -->\n<config>\n  <port>1</port> <!-- c -->\n  <name a='x' b=\"y\">n</name>\n  <empty/>\n</config>\n"
	run(t, []parserCase{
		{name: "element text, everything else kept", parser: X, in: doc, edits: set1("config.port", "25565"), want: strings.Replace(doc, "<port>1<", "<port>25565<", 1)},
		{name: "attribute value with its quotes", parser: X, in: doc, edits: set1("config.name.@a", "z"), want: strings.Replace(doc, "a='x'", "a='z'", 1)},
		{name: "missing attribute added", parser: X, in: doc, edits: set1("config.port.@max", "2"), want: strings.Replace(doc, "<port>", `<port max="2">`, 1)},
		{name: "self-closing element text", parser: X, in: doc, edits: set1("config.empty", "v"), want: strings.Replace(doc, "<empty/>", "<empty>v</empty>", 1)},
		{name: "self-closing element attribute and text", parser: X, in: "<a><b /></a>", edits: []Edit{{Key: "a.b", Value: "t"}, {Key: "a.b.@k", Value: "1"}}, want: `<a><b  k="1">t</b></a>`},
		{name: "text escaped", parser: X, in: "<a><b/></a>", edits: set1("a.b", `<&>"' x`), want: `<a><b>&lt;&amp;&gt;"' x</b></a>`},
		{name: "attribute escaped", parser: X, in: `<a k=""/>`, edits: set1("a.@k", "<&\"'\n"), want: `<a k="&lt;&amp;&quot;&apos;&#xa;"/>`},
		{name: "every matching element", parser: X, in: "<a><p>1</p><p>2</p></a>", edits: set1("a.p", "0"), want: "<a><p>0</p><p>0</p></a>"},
		{name: "condition per element", parser: X, in: "<a><p>x</p><p>y</p></a>", edits: []Edit{{Key: "a.p", Value: "y", When: when("x")}, {Key: "a.p", Value: "z", When: when("y")}}, want: "<a><p>y</p><p>z</p></a>"},
		{name: "condition on a missing attribute never matches", parser: X, in: "<a/>", edits: []Edit{{Key: "a.@k", Value: "1", When: when("")}}, want: "<a/>"},
		{name: "condition compares decoded text", parser: X, in: "<a>&#65;&amp;</a>", edits: []Edit{{Key: "a", Value: "b", When: when("A&")}}, want: "<a>b</a>"},
		{name: "wildcard", parser: X, in: "<a><s><p>1</p></s><t><p>2</p></t></a>", edits: set1("a.*.p", "7"), want: "<a><s><p>7</p></s><t><p>7</p></t></a>"},
		{name: "wildcard matching nothing is a no-op", parser: X, in: "<a><s/></a>", edits: set1("a.*.p", "7"), want: "<a><s/></a>"},
		{name: "prefixed names as written", parser: X, in: `<ns:a xmlns:ns="u"><ns:b>1</ns:b></ns:a>`, edits: set1("ns:a.ns:b", "2"), want: `<ns:a xmlns:ns="u"><ns:b>2</ns:b></ns:a>`},
		{name: "CDATA text replaced", parser: X, in: "<a><![CDATA[x<y]]></a>", edits: set1("a", "z"), want: "<a>z</a>"},
		{name: "unchanged value leaves the file unchanged", parser: X, in: "<a k='1'>&#49;</a>", edits: []Edit{{Key: "a", Value: "1"}, {Key: "a.@k", Value: "1"}}, want: "<a k='1'>&#49;</a>"},
		{name: "BOM kept", parser: X, in: "\ufeff<a>1</a>", edits: set1("a", "2"), want: "\ufeff<a>2</a>"},
		{name: "missing element is created", parser: X, in: "<a/>", edits: set1("a.b", "1"), want: "<a>\n  <b>1</b>\n</a>"},
		{name: "wrong root", parser: X, in: "<a/>", edits: set1("b", "1"), fails: true},
		{name: "element with child elements", parser: X, in: "<a><b/></a>", edits: set1("a", "1"), fails: true},
		{name: "element with a comment inside", parser: X, in: "<a><!-- c -->1</a>", edits: set1("a", "2"), fails: true},
		{name: "value with a character XML cannot hold", parser: X, in: "<a/>", edits: set1("a", "\x01"), fails: true},
		{name: "attribute segment not last", parser: X, in: "<a/>", edits: set1("a.@k.b", "1"), fails: true},
		{name: "two root elements", parser: X, in: "<a/><b/>", edits: set1("a", "1"), fails: true},
		{name: "text outside the root", parser: X, in: "<a/>x", edits: set1("a", "1"), fails: true},
		{name: "mismatched end tag", parser: X, in: "<a></b>", edits: set1("a", "1"), fails: true},
		{name: "declared non-UTF-8 encoding", parser: X, in: "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><a/>", edits: set1("a", "1"), fails: true},
		{name: "missing file", parser: X, in: "<missing>", edits: set1("a", "1"), want: "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<a>1</a>\n"},
	})
}

// SPEC-0014 AC-07 and the task's negative case: DTDs, entity expansion and
// depth bombs are refused.
// AC: SPEC-0014 AC-07
func TestXMLRefusals(t *testing.T) {
	laughs := `<?xml version="1.0"?><!DOCTYPE lolz [<!ENTITY lol "lol"><!ENTITY lol2 "&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;">]><lolz>&lol2;</lolz>`
	run(t, []parserCase{
		{name: "billion laughs", parser: XML, in: laughs, edits: set1("lolz", "1"), fails: true},
		{name: "internal entity", parser: XML, in: `<!DOCTYPE a [<!ENTITY x "y">]><a>&x;</a>`, edits: set1("a", "1"), fails: true},
		{name: "external entity", parser: XML, in: `<!DOCTYPE a [<!ENTITY x SYSTEM "file:///etc/passwd">]><a>&x;</a>`, edits: set1("a", "1"), fails: true},
		{name: "external DTD", parser: XML, in: `<!DOCTYPE a SYSTEM "http://example.invalid/a.dtd"><a/>`, edits: set1("a", "1"), fails: true},
		{name: "internal DTD without a reference", parser: XML, in: `<!DOCTYPE a [<!ENTITY x "y">]><a>1</a>`, edits: set1("a", "2"), fails: true},
		{name: "directive inside the root", parser: XML, in: `<a><!DOCTYPE b>1</a>`, edits: set1("a", "2"), fails: true},
		{name: "undeclared entity", parser: XML, in: `<a>&x;</a>`, edits: set1("a", "1"), fails: true},
		{name: "depth 65", parser: XML, in: strings.Repeat("<a>", 65) + strings.Repeat("</a>", 65), edits: nil, fails: true},
		{name: "nodes over the limit", parser: XML, in: "<a>" + strings.Repeat("<b/>", MaxNodes) + "</a>", edits: nil, fails: true},
	})
	ok := strings.Repeat("<a>", 64) + strings.Repeat("</a>", 64)
	if _, err := Apply(context.Background(), XML, []byte(ok), nil); err != nil {
		t.Fatalf("depth 64 refused: %v", err)
	}
}

// SPEC-0014 AC-07: toml vectors (D17, D46).
// AC: SPEC-0014 AC-07
func TestTOML(t *testing.T) {
	T := TOML
	run(t, []parserCase{
		{name: "value in a table, comments kept", parser: T, in: "# head\n[server]\nport = 1 # the port\nname = \"x\"\n", edits: set1("server.port", "25565"), want: "# head\n[server]\nport = 25565 # the port\nname = \"x\"\n"},
		{name: "string escaped", parser: T, in: "[s]\nname = 'x'\n", edits: []Edit{{Key: "s.name", Value: "a\"b\\c\n", Type: TypeString}}, want: "[s]\nname = \"a\\\"b\\\\c\\n\"\n"},
		{name: "type string keeps digits a string", parser: T, in: "a = 1\n", edits: []Edit{{Key: "a", Value: "25565", Type: TypeString}}, want: "a = \"25565\"\n"},
		{name: "type auto picks a boolean", parser: T, in: "a = \"x\"\n", edits: set1("a", "true"), want: "a = true\n"},
		{name: "missing key after the last entry of its table", parser: T, in: "[a]\nx = 1\n\n[b]\ny = 2\n", edits: set1("a.z", "true"), want: "[a]\nx = 1\nz = true\n\n[b]\ny = 2\n"},
		{name: "missing key in an empty table", parser: T, in: "[a]\n[b]\n", edits: set1("a.z", "1"), want: "[a]\nz = 1\n[b]\n"},
		{name: "missing root key before the first header", parser: T, in: "[a]\nx = 1\n", edits: set1("top", "1"), want: "top = 1\n[a]\nx = 1\n"},
		{name: "missing root key after the root entries", parser: T, in: "a = 1\n\n[t]\n", edits: set1("b", "2"), want: "a = 1\nb = 2\n\n[t]\n"},
		{name: "missing table appended once", parser: T, in: "a = 1", edits: []Edit{{Key: "t.x", Value: "1", Type: TypeAuto}, {Key: "t.y", Value: "v", Type: TypeAuto}}, want: "a = 1\n\n[t]\nx = 1\ny = \"v\"\n"},
		{name: "missing file", parser: T, in: "<missing>", edits: []Edit{{Key: "a", Value: "1", Type: TypeAuto}, {Key: `my\.t.k`, Value: "x", Type: TypeAuto}}, want: "a = 1\n[\"my.t\"]\nk = \"x\"\n"},
		{name: "dotted key in its literal form", parser: T, in: "server.port = 1\n", edits: set1("server.port", "2"), want: "server.port = 2\n"},
		{name: "dotted key below a table", parser: T, in: "[a]\nb.c = 1\n", edits: set1("a.b.c", "2"), want: "[a]\nb.c = 2\n"},
		{name: "quoted key", parser: T, in: "\"a.b\" = 1\n'c' = 2\n", edits: []Edit{{Key: `a\.b`, Value: "3", Type: TypeAuto}, {Key: "c", Value: "4", Type: TypeAuto}}, want: "\"a.b\" = 3\n'c' = 4\n"},
		{name: "keys inside a multi-line string are not keys", parser: T, in: "motd = \"\"\"\nx = 1\n\"\"\"\n", edits: set1("x", "2"), want: "motd = \"\"\"\nx = 1\n\"\"\"\nx = 2\n"},
		{name: "date-time with a space", parser: T, in: "d = 1979-05-27 07:32:00Z\nx = 1\n", edits: set1("x", "2"), want: "d = 1979-05-27 07:32:00Z\nx = 2\n"},
		{name: "multi-line array skipped", parser: T, in: "a = [\n  1, # c\n  2,\n]\nb = 1\n", edits: set1("b", "2"), want: "a = [\n  1, # c\n  2,\n]\nb = 2\n"},
		{name: "CRLF kept", parser: T, in: "a = 1\r\n", edits: set1("b", "2"), want: "a = 1\r\nb = 2\r\n"},
		{name: "unchanged value leaves the file unchanged", parser: T, in: "a = 1 # x\nb = 'v'\n", edits: []Edit{{Key: "a", Value: "1", Type: TypeAuto}, {Key: "b", Value: "v", Type: TypeAuto}}, want: "a = 1 # x\nb = 'v'\n"},
		{name: "conditional mapping uses the snapshot", parser: T, in: "v = \"a\"\n", edits: []Edit{{Key: "v", Value: "b", Type: TypeAuto, When: when("a")}, {Key: "v", Value: "c", Type: TypeAuto, When: when("b")}}, want: "v = \"b\"\n"},
		{name: "condition compares the decoded string", parser: T, in: "v = 'x\\y'\n", edits: []Edit{{Key: "v", Value: "z", Type: TypeAuto, When: when(`x\y`)}}, want: "v = \"z\"\n"},
		{name: "condition on a missing key never matches", parser: T, in: "", edits: []Edit{{Key: "v", Value: "b", Type: TypeAuto, When: when("")}}, want: ""},
		{name: "key holding a multi-line string", parser: T, in: "motd = '''\nx\n'''\n", edits: set1("motd", "y"), fails: true},
		{name: "key inside an [[array]] table", parser: T, in: "[[servers]]\nname = \"a\"\n", edits: set1("servers.name", "b"), fails: true},
		{name: "new key inside an [[array]] table", parser: T, in: "[[servers]]\nname = \"a\"\n", edits: set1("servers.port", "1"), fails: true},
		{name: "sub-table of an [[array]] table", parser: T, in: "[[s]]\n[s.t]\nk = 1\n", edits: set1("s.t.k", "2"), fails: true},
		{name: "inline table is entered", parser: T, in: "a = { b = 1 }\n", edits: set1("a.b", "2"), want: "a = { b = 2 }\n"},
		{name: "array at the last segment", parser: T, in: "a = [1, 2]\n", edits: set1("a", "2"), fails: true},
		{name: "path through a scalar", parser: T, in: "a = 1\n", edits: set1("a.b", "2"), fails: true},
		{name: "table at the last segment", parser: T, in: "[a]\nb = 1\n", edits: set1("a", "2"), fails: true},
		{name: "dotted keys match only their literal form", parser: T, in: "a.b = 1\n", edits: set1("a.c", "2"), fails: true},
		{name: "type integer refuses a non-integer", parser: T, in: "", edits: []Edit{{Key: "a", Value: "1.5", Type: TypeInteger}}, fails: true},
		{name: "syntax error", parser: T, in: "a = \n", edits: set1("b", "1"), fails: true},
		{name: "lone CR", parser: T, in: "a = 1\rb = 2\n", edits: set1("b", "1"), fails: true},
		{name: "deep array", parser: T, in: "a = " + strings.Repeat("[", 65) + strings.Repeat("]", 65) + "\n", edits: nil, fails: true},
		{name: "wildcard", parser: T, in: "", edits: set1("*", "1"), fails: true},
	})
}

// D46: a patch the go-toml/v2 re-parse refuses fails with the key path.
func TestTOMLReparseRefusal(t *testing.T) {
	for _, c := range []struct {
		name, in string
		edits    []Edit
		key      string
	}{
		{name: "duplicate key in the file", in: "a = 1\na = 2\n", edits: set1("b", "1"), key: "b"},
		{name: "table defined twice", in: "a.b = 1\n", edits: []Edit{{Key: "x", Value: "1", Type: TypeAuto}, {Key: "a.c", Value: "2", Type: TypeAuto}}, key: "a.c"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Apply(context.Background(), TOML, []byte(c.in), c.edits)
			var ke *KeyError
			if !errors.Is(err, ErrPatch) || !errors.As(err, &ke) || ke.Key != c.key {
				t.Fatalf("err = %v, want a KeyError for %q", err, c.key)
			}
		})
	}
}

// SPEC-0002 § Behavior 8 for every parser: conditions are evaluated against
// the file as read, the first matching edit per key wins, a missing key never
// matches.
func TestIfValueUniform(t *testing.T) {
	for _, c := range []struct {
		parser        Parser
		key, in, want string
		missingIn     string
		missingKey    string
	}{
		{Properties, "v", "v=a\n", "v=b\n", "x=1\n", "v"},
		{File, "v", "v=a\n", "v=b\n", "x=1\n", "v"},
		{JSON, "v", `{"v":"a"}`, "{\n  \"v\": \"b\"\n}\n", `{}`, "v"},
		{YAML, "v", "v: a\n", "v: b\n", "{}\n", "v"},
		{INI, "s.v", "[s]\nv=a\n", "[s]\nv=b\n", "[s]\n", "s.v"},
		{XML, "c.v", "<c><v>a</v></c>", "<c><v>b</v></c>", "<c v2='1'/>", "c.@v"},
		{TOML, "s.v", "[s]\nv = \"a\"\n", "[s]\nv = \"b\"\n", "[s]\n", "s.v"},
	} {
		value := func(s string) string {
			if c.parser == File {
				return "v=" + s
			}
			return s
		}
		cond := func(s string) *string { v := value(s); return &v }
		mapping := []Edit{{Key: c.key, Value: value("b"), Type: TypeAuto, When: cond("a")}, {Key: c.key, Value: value("c"), Type: TypeAuto, When: cond("b")}}
		got, err := Apply(context.Background(), c.parser, []byte(c.in), mapping)
		if err != nil || string(got) != c.want {
			t.Errorf("parser %d mapping: %q, %v", c.parser, got, err)
		}
		first := []Edit{{Key: c.key, Value: value("b"), Type: TypeAuto}, {Key: c.key, Value: value("c"), Type: TypeAuto}}
		if got, err = Apply(context.Background(), c.parser, []byte(c.in), first); err != nil || string(got) != c.want {
			t.Errorf("parser %d first wins: %q, %v", c.parser, got, err)
		}
		missing := []Edit{{Key: c.missingKey, Value: value("b"), Type: TypeAuto, When: cond("")}}
		if got, err = Apply(context.Background(), c.parser, []byte(c.missingIn), missing); err != nil || string(got) != c.missingIn {
			t.Errorf("parser %d missing key: %q, %v", c.parser, got, err)
		}
	}
}

// D46: the size and time limits of every new editor.
func TestEditorLimits(t *testing.T) {
	big := strings.Repeat("a", MaxFileBytes+1)
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	inputs := map[Parser]string{INI: strings.Repeat("a=1\n", 10000), XML: "<a>" + strings.Repeat("<b>1</b>", 10000) + "</a>", TOML: strings.Repeat("[t]\n", 10000)}
	for p, in := range inputs {
		if _, err := Apply(context.Background(), p, []byte(big), nil); !errors.Is(err, ErrPatch) {
			t.Errorf("parser %d: file over the limit: %v", p, err)
		}
		if _, err := Apply(expired, p, []byte(in), set1("x", "1")); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("parser %d: deadline: %v", p, err)
		}
	}
	if _, err := Apply(context.Background(), INI, []byte(strings.Repeat("\n", MaxNodes+1)), nil); !errors.Is(err, ErrPatch) {
		t.Errorf("ini lines over the limit: %v", err)
	}
	if _, err := Apply(context.Background(), TOML, []byte(strings.Repeat("\n", MaxNodes+2)), nil); !errors.Is(err, ErrPatch) {
		t.Errorf("toml lines over the limit: %v", err)
	}
}

// A refused edit names its key path (D46), never file content.
func TestKeyErrorNamesTheKey(t *testing.T) {
	for p, in := range map[Parser]string{INI: "[s]\nsecret=hunter2\n", XML: "<s><secret>hunter2</secret><b><c/></b></s>", TOML: "secret = 'hunter2'\nb = [1]\n"} {
		key := map[Parser]string{INI: "s.secret", XML: "s.b", TOML: "b"}[p]
		value := map[Parser]string{INI: "x\ny", XML: "1", TOML: "1"}[p]
		_, err := Apply(context.Background(), p, []byte(in), set1(key, value))
		var ke *KeyError
		if !errors.As(err, &ke) || ke.Key != key || !errors.Is(err, ErrPatch) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("parser %d: %v", p, err)
		}
	}
}

func TestValidKeyEditors(t *testing.T) {
	for _, c := range []struct {
		p    Parser
		key  string
		want bool
	}{
		{INI, "a", true}, {INI, "s.a", true}, {INI, `s\.t.a`, true}, {INI, "a.b.c", false}, {INI, "*.a", false}, {INI, "s.a=b", false}, {INI, " s.a", false},
		{XML, "a.b", true}, {XML, "a.*.c", true}, {XML, "a.@k", true}, {XML, "@k", false}, {XML, "a.@k.b", false}, {XML, "a.0", false}, {XML, "a b", false},
		{TOML, "a.b", true}, {TOML, `a\.b`, true}, {TOML, "a.0", true}, {TOML, "a.*", false}, {TOML, "a..b", false},
	} {
		if got := ValidKey(c.p, c.key); got != c.want {
			t.Errorf("ValidKey(%d, %q) = %v", c.p, c.key, got)
		}
	}
	for _, p := range []Parser{Properties, File, JSON, YAML} {
		if Lenient(p) {
			t.Errorf("Lenient(%d)", p)
		}
	}
	for _, p := range []Parser{INI, XML, TOML} {
		if !Lenient(p) {
			t.Errorf("not Lenient(%d)", p)
		}
	}
}

func FuzzIniEdit(f *testing.F) {
	fuzzParser(f, INI, []string{"a=1\n[a]\nb=2\n", "; c\n[s] # x\n  k = v\r\n", "\ufeff[a.b]\nx=\n", "[a\nb=1", ""})
}

func FuzzXmlEdit(f *testing.F) {
	fuzzParser(f, XML, []string{"<a><b>1</b></a>", "<?xml version=\"1.0\"?><!--c--><a k='v'><b/><x><y>1</y></x></a>", "<a>&amp;<![CDATA[x]]></a>", "<!DOCTYPE a><a/>", "<ns:a xmlns:ns='u' b=\"&lt;\"/>",
		"", "<?xml version=\"1.0\"?>\n<!--c-->", "<a>\r\n\t<c/>\r\n\t<x>\r\n\t\t<y/></x>\r\n</a>", "<a><!--c--></a>", "<a k='1' />", "<x><a/> <a><y>1</y></a></x>"})
}

func FuzzTomlEdit(f *testing.F) {
	fuzzParser(f, TOML, []string{"a = 1\n[a]\nb = 2\n", "# c\n[x.y]\nz = 'v' # d\n", "[[x]]\ny = 1\n", "s = \"\"\"\na = 1\n\"\"\"\n", "a = [1, {b = 2}]\nd = 1979-05-27 07:32:00Z\n", "a.b = true\n",
		"", "[[a]]\n[a.c]\nd = 1\n[[a]]\nb = 1\n", "a = [{b = 1, c = {}}, { }]", "a = { b = { c.d = 1 } } # c\n[x]", "[[a]]\n[[a.b]]\n[y]\n[a.b.c]\n", "[a.b]\n[a]\nc = [[1], [2]]\n"})
}

// allocated runs f and returns the bytes it allocated.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// rv0134 H1, H2: many targets of one edit with a large value are refused
// before the output is built; memory stays O(input + output).
func TestEditorsBoundMemoryByOutput(t *testing.T) {
	value := strings.Repeat("&", 64<<10) // the largest rendered template value
	for _, c := range []struct {
		name   string
		parser Parser
		in     string
		key    string
	}{
		{"ini duplicate lines", INI, "[s]\n" + strings.Repeat("k=\n", MaxNodes-2), "s.k"},
		{"xml siblings", XML, "<a>" + strings.Repeat("<b/>", MaxNodes/2-2) + "</a>", "a.b.@k"},
		{"xml sibling text", XML, "<a>" + strings.Repeat("<b/>", MaxNodes/2-2) + "</a>", "a.b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var err error
			start := time.Now()
			n := allocated(func() { _, err = Apply(context.Background(), c.parser, []byte(c.in), set1(c.key, value)) })
			var ke *KeyError
			if !errors.Is(err, ErrPatch) || !errors.As(err, &ke) || ke.Key != c.key {
				t.Fatalf("err = %v, want a refusal of %q", err, c.key)
			}
			// The input structures plus at most one output budget.
			if limit := uint64(64 << 20); n > limit {
				t.Fatalf("allocated %d MiB for a %d KiB input, limit %d MiB", n>>20, len(c.in)>>10, limit>>20)
			}
			t.Logf("input %d KiB, allocated %d MiB, %v", len(c.in)>>10, n>>20, time.Since(start))
		})
	}
}

// rv0134 H3, M1: a toml file over maxTOMLKeys is refused before the
// quadratic go-toml/v2 re-parse; scanning many headers is linear; the
// worst re-parse at the bound (refused, so bisected) stays well under 2 s.
func TestTOMLReparseBound(t *testing.T) {
	var keys, tables, atBound strings.Builder
	for i := 0; i < 99000; i++ {
		fmt.Fprintf(&keys, "k%d = 1\n", i)
		fmt.Fprintf(&tables, "[t%d]\n", i)
	}
	for i := 0; i < maxTOMLKeys-200; i++ {
		fmt.Fprintf(&atBound, "k%d = 1\n", i)
	}
	atBound.WriteString("k0 = 2\n") // a duplicate key: go-toml/v2 refuses the result
	var many []Edit
	for i := 0; i < 128; i++ {
		many = append(many, Edit{Key: fmt.Sprintf("n%d", i), Value: "1", Type: TypeAuto})
	}
	for _, c := range []struct {
		name  string
		in    string
		edits []Edit
		fails bool
		max   time.Duration
	}{
		{name: "99 000 keys, one edit", in: keys.String(), edits: set1("k1", "2"), fails: true, max: time.Second},
		{name: "99 000 tables, one edit", in: tables.String(), edits: set1("t1.x", "2"), fails: true, max: time.Second},
		{name: "99 000 tables, nothing changes", in: tables.String(), edits: nil, max: time.Second},
		{name: "refused re-parse at the bound, 128 edits", in: atBound.String(), edits: many, fails: true, max: time.Second},
		{name: "re-parse at the bound", in: atBound.String()[:strings.LastIndex(atBound.String(), "k0 = 2\n")], edits: many, max: time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			timeout := PerFileTimeout
			if raceEnabled {
				timeout = time.Minute
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			start := time.Now()
			_, err := Apply(ctx, TOML, []byte(c.in), c.edits)
			took := time.Since(start)
			if c.fails != errors.Is(err, ErrPatch) || (!c.fails && err != nil) {
				t.Fatalf("err = %v", err)
			}
			if took > c.max && !raceEnabled {
				t.Fatalf("took %v, limit %v", took, c.max)
			}
			t.Logf("%v (%v)", took, err)
		})
	}
}

// D75: the 2 s per-file limit of ini, xml and toml is a warning; the
// config deadline and every refusal of the other parsers are not.
func TestSoftFailure(t *testing.T) {
	alive := context.Background()
	done, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		ctx    context.Context
		parser Parser
		err    error
		want   bool
	}{
		{alive, TOML, fail("x"), true},
		{alive, XML, &KeyError{Key: "a", Err: fail("x")}, true},
		{alive, INI, context.DeadlineExceeded, true},
		{done, INI, context.DeadlineExceeded, false},
		{alive, YAML, fail("x"), false},
		{alive, TOML, errors.New("fs refusal"), false},
	} {
		if got := softFailure(c.ctx, c.parser, c.err); got != c.want {
			t.Errorf("softFailure(%d, %v) = %v", c.parser, c.err, got)
		}
	}
}
