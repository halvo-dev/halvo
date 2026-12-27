package configfile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const dedicatedXML = `<?xml version="1.0"?>
<!-- written by the game -->
<DedicatedConfig xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <SessionSettings>
    <GameMode>Survival</GameMode> <!-- or Creative -->
    <MaxPlayers>4</MaxPlayers>
  </SessionSettings>
  <LoadWorld xsi:nil="true" />
  <Administrators></Administrators>
</DedicatedConfig>
`

// Missing elements are created where the file ends the last one it has, in
// the layout of the file; everything else stays byte for byte.
// Task: TASK-0563 AC-01
func TestXMLCreate(t *testing.T) {
	X := XML
	at := func(old, replacement string) string { return strings.Replace(dedicatedXML, old, replacement, 1) }
	run(t, []parserCase{
		{name: "fixture", parser: X, in: dedicatedXML,
			edits: []Edit{
				{Key: "DedicatedConfig.ServerPort", Value: "27016"},
				{Key: "DedicatedConfig.SessionSettings.MaxPlayers", Value: "16"},
				{Key: "DedicatedConfig.SessionSettings.AutoSave.Minutes", Value: "5"},
				{Key: "DedicatedConfig.SessionSettings.AutoSave.@enabled", Value: "true"},
				{Key: "DedicatedConfig.Administrators.unsignedLong", Value: "76561190000000000"},
				{Key: "DedicatedConfig.ServerName", Value: "A & B"},
			},
			want: `<?xml version="1.0"?>
<!-- written by the game -->
<DedicatedConfig xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <SessionSettings>
    <GameMode>Survival</GameMode> <!-- or Creative -->
    <MaxPlayers>16</MaxPlayers>
    <AutoSave enabled="true">
      <Minutes>5</Minutes>
    </AutoSave>
  </SessionSettings>
  <LoadWorld xsi:nil="true" />
  <Administrators>
    <unsignedLong>76561190000000000</unsignedLong>
  </Administrators>
  <ServerPort>27016</ServerPort>
  <ServerName>A &amp; B</ServerName>
</DedicatedConfig>
`},
		{name: "a comment stays with the element before it", parser: X, in: at("    <MaxPlayers>4</MaxPlayers>\n", ""), edits: set1("DedicatedConfig.SessionSettings.MaxPlayers", "8"), want: at("<MaxPlayers>4<", "<MaxPlayers>8<")},
		{name: "self-closing parent keeps its attributes", parser: X, in: dedicatedXML, edits: []Edit{{Key: "DedicatedConfig.LoadWorld.Path", Value: "w"}, {Key: "DedicatedConfig.LoadWorld.@id", Value: "1"}}, want: at(`<LoadWorld xsi:nil="true" />`, "<LoadWorld xsi:nil=\"true\"  id=\"1\">\n    <Path>w</Path>\n  </LoadWorld>")},
		{name: "tabs and CRLF", parser: X, in: "<a>\r\n\t<b>\r\n\t\t<c/>\r\n\t</b>\r\n</a>\r\n", edits: set1("a.b.d.e", "1"), want: "<a>\r\n\t<b>\r\n\t\t<c/>\r\n\t\t<d>\r\n\t\t\t<e>1</e>\r\n\t\t</d>\r\n\t</b>\r\n</a>\r\n"},
		{name: "one line stays one line", parser: X, in: "<a><b><c/></b></a>", edits: set1("a.b.d.e", "1"), want: "<a><b><c/><d><e>1</e></d></b></a>"},
		{name: "one line, empty parent", parser: X, in: "<a><b/></a>", edits: set1("a.b.c", "1"), want: "<a><b><c>1</c></b></a>"},
		{name: "blanks are text", parser: X, in: "<a><motd>   </motd></a>", edits: set1("a.motd.x", "1"), want: "<a><motd>   <x>1</x></motd></a>"},
		{name: "blanks are text, on lines", parser: X, in: "<a>\n  <motd> \t </motd>\n</a>\n", edits: set1("a.motd.x", "1"), want: "<a>\n  <motd> \t \n    <x>1</x>\n  </motd>\n</a>\n"},
		{name: "blank lines stay", parser: X, in: "<a>\n  <motd>\n\n  </motd>\n</a>\n", edits: set1("a.motd.x", "1"), want: "<a>\n  <motd>\n    <x>1</x>\n\n  </motd>\n</a>\n"},
		{name: "a line break in one line stays", parser: X, in: "<a><motd>\r\n</motd></a>", edits: set1("a.motd.x", "1"), want: "<a><motd><x>1</x>\r\n</motd></a>"},
		{name: "blanks after a comment stay", parser: X, in: "<a>\n  <motd> <!-- c -->  </motd>\n</a>\n", edits: set1("a.motd.x", "1"), want: "<a>\n  <motd> <!-- c -->  \n    <x>1</x>\n  </motd>\n</a>\n"},
		{name: "blanks in a CDATA section stay", parser: X, in: "<a><motd><![CDATA[  ]]></motd></a>", edits: set1("a.motd.x", "1"), want: "<a><motd><![CDATA[  ]]><x>1</x></motd></a>"},
		{name: "parent with a comment only", parser: X, in: "<a>\n  <!-- none -->\n</a>\n", edits: set1("a.b", "1"), want: "<a>\n  <!-- none -->\n  <b>1</b>\n</a>\n"},
		{name: "the first element of a name gets the child", parser: X, in: "<a><p/><p/></a>", edits: set1("a.p.q", "1"), want: "<a><p><q>1</q></p><p/></a>"},
		{name: "an element that has the path wins", parser: X, in: "<a><p/><p><q>0</q></p></a>", edits: set1("a.p.q", "1"), want: "<a><p/><p><q>1</q></p></a>"},
		{name: "empty value", parser: X, in: "<a><b/></a>", edits: set1("a.c", ""), want: "<a><b/><c/></a>"},
		{name: "attribute of a missing element", parser: X, in: "<a><b/></a>", edits: set1("a.c.@k", `"1"`), want: `<a><b/><c k="&quot;1&quot;"/></a>`},
		{name: "first edit of a missing element wins", parser: X, in: "<a><b/></a>", edits: []Edit{{Key: "a.c", Value: "1"}, {Key: "a.c", Value: "2"}, {Key: "a.c.@k", Value: "1"}, {Key: "a.c.@k", Value: "2"}}, want: `<a><b/><c k="1">1</c></a>`},
		{name: "condition creates nothing", parser: X, in: "<a><b/></a>", edits: []Edit{{Key: "a.c", Value: "1", When: when("")}, {Key: "x.c", Value: "1", When: when("")}}, want: "<a><b/></a>"},
		{name: "wildcard creates nothing", parser: X, in: "<a><b/></a>", edits: []Edit{{Key: "a.*.c", Value: "1"}, {Key: "a.c.*", Value: "1"}}, want: "<a><b/></a>"},
		{name: "wildcard does not see a created element", parser: X, in: "<a><b/></a>", edits: []Edit{{Key: "a.c.d", Value: "1"}, {Key: "a.*.d", Value: "2"}}, want: "<a><b/><c><d>1</d></c></a>"},
		{name: "document without a root element", parser: X, in: "<?xml version=\"1.0\"?>\n<!-- c -->", edits: []Edit{{Key: "a.b", Value: "1"}, {Key: "a.@k", Value: "2"}}, want: "<?xml version=\"1.0\"?>\n<!-- c -->\n<a k=\"2\">\n  <b>1</b>\n</a>\n"},
		{name: "blank file with a byte order mark", parser: X, in: "\ufeff \n", edits: set1("a", "1"), want: "\ufeff<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<a>1</a>\n"},
		{name: "blank file without an edit", parser: X, in: "\n", edits: []Edit{{Key: "a", Value: "1", When: when("")}}, fails: true},
		{name: "second root element", parser: X, in: "<a/>", edits: set1("b.c", "1"), fails: true},
		{name: "second root element in a blank file", parser: X, in: "", edits: []Edit{{Key: "a.c", Value: "1"}, {Key: "b.c", Value: "1"}}, fails: true},
		{name: "child of an element with text", parser: X, in: "<a><b>text</b></a>", edits: set1("a.b.c", "1"), fails: true},
		{name: "child of an element whose text is set", parser: X, in: "<a><b/></a>", edits: []Edit{{Key: "a.b", Value: "1"}, {Key: "a.b.c", Value: "1"}}, fails: true},
		{name: "text of an element that gets a child", parser: X, in: "<a><b/></a>", edits: []Edit{{Key: "a.b.c", Value: "1"}, {Key: "a.b", Value: ""}}, fails: true},
		{name: "child of a created element with text", parser: X, in: "<a/>", edits: []Edit{{Key: "a.b", Value: ""}, {Key: "a.b.c", Value: "1"}}, fails: true},
		{name: "text of a created element with a child", parser: X, in: "<a/>", edits: []Edit{{Key: "a.b.c", Value: "1"}, {Key: "a.b", Value: "1"}}, fails: true},
		{name: "name the parser does not read", parser: X, in: "<a/>", edits: set1("a.b:c:d", "1"), fails: true},
		{name: "attribute name the parser does not read", parser: X, in: "<a/>", edits: set1("a.b.@\u00d7", "1"), fails: true},
		{name: "value with a character XML cannot hold", parser: X, in: "<a/>", edits: set1("a.b", "\x01"), fails: true},
	})
}

const proxyTOML = `# proxy
bindPort = 7000
auth = { method = "token", token = "" } # inline
ports = [ 25565, 25566 ] # both

[[proxies]]
name = "survival"
localPort = 25565 # java
health = { type = "tcp", limits = { interval = 10 } }

[proxies.transport]
bandwidthLimit = "1MB"

[[proxies.plugins]]
type = "a"

[[proxies.plugins]]
type = "b"

[[proxies]]
name = "creative"
localPort = 25566

# the log
[log]
level = "info"
`

// Table arrays, arrays and inline tables are edited in place; new keys and
// tables go to the element they belong to.
// Task: TASK-0563 AC-01
func TestTOMLArraysAndInlineTables(t *testing.T) {
	T := TOML
	at := func(old, replacement string) string {
		if !strings.Contains(proxyTOML, old) {
			t.Fatalf("the fixture has no %q", old)
		}
		return strings.Replace(proxyTOML, old, replacement, 1)
	}
	edit := func(name, key, value, old, replacement string) parserCase {
		return parserCase{name: name, parser: T, in: proxyTOML, edits: set1(key, value), want: at(old, replacement)}
	}
	run(t, []parserCase{
		edit("key of an element", "proxies[1].localPort", "25570", "localPort = 25566", "localPort = 25570"),
		edit("key of a sub-table of an element", "proxies[0].transport.bandwidthLimit", "2MB", `"1MB"`, `"2MB"`),
		edit("element of a table array in an element", "proxies[0].plugins[1].type", "c", `"b"`, `"c"`),
		edit("key of an inline table", "auth.token", "x", `token = ""`, `token = "x"`),
		edit("key of an inline table in an inline table", "proxies[0].health.limits.interval", "20", "interval = 10", "interval = 20"),
		edit("element of an array", "ports[1]", "25570", "25566 ]", "25570 ]"),
		edit("new key of an element", "proxies[0].remotePort", "1", "# java\nhealth = { type = \"tcp\", limits = { interval = 10 } }\n", "# java\nhealth = { type = \"tcp\", limits = { interval = 10 } }\nremotePort = 1\n"),
		edit("new key of the last element", "proxies[1].remotePort", "1", "localPort = 25566\n", "localPort = 25566\nremotePort = 1\n"),
		edit("new key of a nested element", "proxies[0].plugins[0].on", "true", "type = \"a\"\n", "type = \"a\"\non = true\n"),
		edit("new key of an inline table", "auth.scope", "all", `token = "" }`, `token = "", scope = "all" }`),
		edit("new key of a nested inline table", "proxies[0].health.limits.retries", "3", "interval = 10 }", "interval = 10, retries = 3 }"),
		edit("new inline table in an inline table", "auth.oidc.issuer.url", "u", `token = "" }`, `token = "", oidc = { issuer = { url = "u" } } }`),
		edit("new sub-table of the first element", "proxies[0].metadata.region", "eu", "type = \"b\"\n", "type = \"b\"\n\n[proxies.metadata]\nregion = \"eu\"\n"),
		edit("new sub-table of the last element", "proxies[1].transport.useEncryption", "true", "localPort = 25566\n", "localPort = 25566\n\n[proxies.transport]\nuseEncryption = true\n"),
		edit("new sub-table of a nested element", "proxies[0].plugins[0].options.path", "/x", "type = \"a\"\n", "type = \"a\"\n\n[proxies.plugins.options]\npath = \"/x\"\n"),
		edit("new table at the end", "webServer.port", "7500", "level = \"info\"\n", "level = \"info\"\n\n[webServer]\nport = 7500\n"),
		{name: "every kind at once", parser: T, in: "a = [{ x = 1 }, {}]\n[[b]]\n[[b]]\nk = 1\n",
			edits: []Edit{{Key: "b[1].k", Value: "2", Type: TypeAuto}, {Key: "a[1].x", Value: "2", Type: TypeAuto}, {Key: "b[0].t.k", Value: "1", Type: TypeAuto}, {Key: "a[0].y", Value: "3", Type: TypeAuto}, {Key: "b[0].k", Value: "1", Type: TypeAuto}, {Key: "c", Value: "1", Type: TypeAuto}, {Key: "b[0].t.l", Value: "2", Type: TypeAuto}},
			want:  "a = [{ x = 1, y = 3 }, { x = 2 }]\nc = 1\n[[b]]\nk = 1\n\n[b.t]\nk = 1\nl = 2\n[[b]]\nk = 2\n"},
		{name: "missing table array gets its first element", parser: T, in: "a = 1", edits: []Edit{{Key: "s[0].t.k", Value: "1", Type: TypeAuto}, {Key: "s[0].name", Value: "x", Type: TypeAuto}, {Key: "s[0].l[0].k", Value: "2", Type: TypeAuto}}, want: "a = 1\n\n[[s]]\nname = \"x\"\n\n[s.t]\nk = 1\n\n[[s.l]]\nk = 2\n"},
		{name: "missing array gets its first element", parser: T, in: "", edits: []Edit{{Key: "a[0]", Value: "x", Type: TypeAuto}, {Key: "t.b[0][0]", Value: "1", Type: TypeAuto}, {Key: "t.c[0][0].k", Value: "2", Type: TypeAuto}}, want: "a = [\"x\"]\n[t]\nb = [[1]]\nc = [[{ k = 2 }]]\n"},
		{name: "empty inline tables", parser: T, in: "a = {}\nb = { }\n", edits: []Edit{{Key: "a.k", Value: "1", Type: TypeAuto}, {Key: "b.k", Value: "2", Type: TypeAuto}, {Key: "b.l", Value: "3", Type: TypeAuto}}, want: "a = { k = 1 }\nb = { k = 2, l = 3 }\n"},
		{name: "quoted names", parser: T, in: "[[\"a.b\"]]\n\"c[0]\" = { 'd e' = 1 }\n", edits: []Edit{{Key: `a\.b[0].c\[0\].d e`, Value: "2", Type: TypeAuto}, {Key: `a\.b[0].x y.z`, Value: "3", Type: TypeAuto}}, want: "[[\"a.b\"]]\n\"c[0]\" = { 'd e' = 2 }\n\n[\"a.b\".\"x y\"]\nz = 3\n"},
		{name: "dotted key in an inline table", parser: T, in: "a = { b.c = 1 }\n", edits: set1("a.b.c", "2"), want: "a = { b.c = 2 }\n"},
		{name: "sub-table of a table of dotted keys", parser: T, in: "a.b = 1\n", edits: set1("a.c.d", "2"), want: "a.b = 1\n\n[a.c]\nd = 2\n"},
		{name: "table between the sections of an element", parser: T, in: "[[s]]\n[x]\nk = 1\n[s.t]\nk = 1\n[[s]]\n", edits: set1("s[0].u.k", "2"), want: "[[s]]\n[x]\nk = 1\n[s.t]\nk = 1\n\n[s.u]\nk = 2\n[[s]]\n"},
		{name: "condition on an element", parser: T, in: proxyTOML, edits: []Edit{{Key: "proxies[1].name", Value: "a", Type: TypeAuto, When: when("survival")}, {Key: "proxies[1].name", Value: "b", Type: TypeAuto, When: when("creative")}, {Key: "auth.method", Value: "oidc", Type: TypeAuto, When: when("token")}}, want: strings.Replace(at(`"creative"`, `"b"`), `"token", token`, `"oidc", token`, 1)},
		{name: "condition on a missing element", parser: T, in: proxyTOML, edits: []Edit{{Key: "proxies[2].name", Value: "a", Type: TypeAuto, When: when("")}, {Key: "proxies.name", Value: "a", Type: TypeAuto, When: when("")}}, want: proxyTOML},
		{name: "unchanged values", parser: T, in: proxyTOML, edits: []Edit{{Key: "proxies[0].name", Value: "survival", Type: TypeAuto}, {Key: "auth.token", Value: "", Type: TypeAuto}, {Key: "ports[0]", Value: "25565", Type: TypeAuto}}, want: proxyTOML},
		{name: "element that does not exist", parser: T, in: proxyTOML, edits: set1("proxies[2].name", "x"), fails: true},
		{name: "second element of a missing table array", parser: T, in: "", edits: set1("s[1].name", "x"), fails: true},
		{name: "element of an empty array", parser: T, in: "a = []\n", edits: set1("a[0]", "1"), fails: true},
		{name: "table array without an index", parser: T, in: proxyTOML, edits: set1("proxies.name", "x"), fails: true},
		{name: "index on a table", parser: T, in: proxyTOML, edits: set1("log[0].level", "x"), fails: true},
		{name: "index on an inline table", parser: T, in: proxyTOML, edits: set1("auth[0]", "x"), fails: true},
		{name: "index on a value", parser: T, in: proxyTOML, edits: set1("bindPort[0]", "1"), fails: true},
		{name: "element of a table array as a value", parser: T, in: proxyTOML, edits: set1("proxies[0]", "x"), fails: true},
		{name: "inline table as a value", parser: T, in: proxyTOML, edits: set1("auth", "x"), fails: true},
		{name: "new key in a table of dotted keys in an inline table", parser: T, in: "a = { b.c = 1 }\n", edits: set1("a.b.d.e", "2"), fails: true},
		{name: "a value and a table of the same name", parser: T, in: "", edits: []Edit{{Key: "a", Value: "1", Type: TypeAuto}, {Key: "a.b", Value: "2", Type: TypeAuto}}, fails: true},
		{name: "every element", parser: T, in: proxyTOML, edits: set1("proxies[].name", "x"), fails: true},
	})
}

// Task: TASK-0563 AC-01
func TestValidTOMLKeyWithIndex(t *testing.T) {
	for key, want := range map[string]bool{
		"a[0]": true, "a[0].b": true, "a[0][1].b": true, `a\[0\]`: true, "a[b]": true, "a[0]b": true,
		"a[]": false, "a[].b": false, "[0]": false, "[0].a": false, "a[0].*": false, "a[0]..b": false,
	} {
		if got := ValidKey(TOML, key); got != want {
			t.Errorf("ValidKey(TOML, %q) = %v", key, got)
		}
	}
}

// S-07: what the edits of one file create is bounded while it is built, and
// a second start adds nothing.
// Task: TASK-0563 AC-01
func TestCreatedStructureIsBounded(t *testing.T) {
	segments := func(n int) string { return strings.TrimSuffix(strings.Repeat("a.", n), ".") }
	many := func(format, value string) []Edit {
		var edits []Edit
		for i := range 128 {
			edits = append(edits, Edit{Key: fmt.Sprintf(format, i), Value: value, Type: TypeString})
		}
		return edits
	}
	value := strings.Repeat("\"&", 32<<10) // the largest rendered template value
	indented := "<a>\n" + strings.Repeat(" ", MaxFileBytes/2) + "<b/>\n</a>"
	full := "<a>" + strings.Repeat("<b/>", MaxNodes/2-2) + "</a>"
	// The blanks before <p> count for the layout of every element in it.
	var children, parents strings.Builder
	for i := range 128 {
		fmt.Fprintf(&children, "<c%d/>\n", i)
	}
	outer := "<a>\n" + strings.Repeat(" ", MaxFileBytes/2) + "<p>\n" + children.String() + "</p>\n</a>"
	// Each new line has twice the 512 KiB before its parent: the lines of one
	// parent fit into the room that is left, those of a second one do not.
	var pairs []Edit
	for i := range 8 {
		parents.WriteString("\n" + strings.Repeat(" ", MaxFileBytes/16) + fmt.Sprintf("<p%d/>", i))
		for j := range 2 {
			pairs = append(pairs, Edit{Key: fmt.Sprintf("a.p%d.n%d", i, j), Value: "1", Type: TypeString})
		}
	}
	for _, c := range []struct {
		name   string
		parser Parser
		in     string
		edits  []Edit
		key    string // of the refusal; "-" for one without a key, "" for none
	}{
		{"xml path of the largest depth", XML, "", set1(segments(MaxDepth), "1"), ""},
		{"xml indentation of the file", XML, indented, many("a.n%d.x.y", "1"), "a.n0.x.y"},
		{"xml indentation around the parents", XML, outer, many("a.p.c%d.x", "1"), ""},
		{"xml indentation of several parents", XML, "<a>" + parents.String() + "\n</a>", pairs, "a.p1.n0"},
		{"xml nodes", XML, full, many("a.n%d.x.y", "1"), "-"},
		{"xml values", XML, "<a/>", many("a.n%d", value), "a.n42"},
		{"toml path of the largest depth", TOML, "", set1(segments(MaxDepth), "1"), ""},
		{"toml values", TOML, "", many("t[0].n%d[0]", value), "t[0].n85[0]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out []byte
			var err error
			n := allocated(func() { out, err = Apply(context.Background(), c.parser, []byte(c.in), c.edits) })
			if limit := uint64(16 * MaxFileBytes); n > limit {
				t.Errorf("allocated %d MiB, limit %d MiB", n>>20, limit>>20)
			}
			if c.key == "" {
				if err != nil {
					t.Fatal(err)
				}
				again, err := Apply(context.Background(), c.parser, out, c.edits)
				if err != nil || string(again) != string(out) {
					t.Fatalf("the second start changed the file: %v", err)
				}
				return
			}
			var ke *KeyError
			if !errors.Is(err, ErrPatch) || errors.As(err, &ke) != (c.key != "-") || (ke != nil && ke.Key != c.key) {
				t.Fatalf("err = %v, want a refusal of %q", err, c.key)
			}
		})
	}
	if ValidKey(XML, segments(MaxDepth+1)) || ValidKey(TOML, segments(MaxDepth+1)) {
		t.Error("a path over the depth limit is valid")
	}
}

// D46: the re-parse names the first edit it refuses, also when it creates.
// Task: TASK-0563 AC-01
func TestTOMLReparseNamesTheCreatingEdit(t *testing.T) {
	// A table of the file that a header defines twice.
	edits := []Edit{{Key: "x", Value: "1", Type: TypeAuto}, {Key: "t[0].k", Value: "1", Type: TypeAuto}, {Key: "t[0].k.l", Value: "2", Type: TypeAuto}, {Key: "y", Value: "1", Type: TypeAuto}}
	_, err := Apply(context.Background(), TOML, []byte("a = 1\n"), edits)
	var ke *KeyError
	if !errors.Is(err, ErrPatch) || !errors.As(err, &ke) || ke.Key != "t[0].k.l" {
		t.Fatalf("err = %v", err)
	}
}

// The creation stops at the deadline of the file, also between two elements
// that get children.
// Task: TASK-0563 AC-01
func TestXMLCreationStopsAtTheDeadline(t *testing.T) {
	content := []byte("<a><b/><c/></a>")
	root, err := parseXML(context.Background(), content)
	if err != nil {
		t.Fatal(err)
	}
	created := &xmlCreator{root: root}
	for _, name := range []string{"b", "c"} {
		if err := created.add("a."+name+".x", []xmlSegment{{name: "a"}, {name: name}, {name: "x"}}, "", "1"); err != nil {
			t.Fatal(err)
		}
	}
	if s, err := created.splices(&expiringContext{Context: context.Background(), checks: 2}, content, MaxFileBytes); err != nil || len(s) != 2 {
		t.Fatalf("%d splices, %v", len(s), err)
	}
	if _, err := created.splices(&expiringContext{Context: context.Background(), checks: 1}, content, MaxFileBytes); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v after the deadline", err)
	}
}
