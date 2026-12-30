package export_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/format/formattest"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

const testUUID = "0f5e7c1a-3b52-4c0e-9d55-6a1f0f3b7e21"

var exportedAt = time.Date(2026, 12, 25, 10, 30, 0, 0, time.FixedZone("CET", 3600))

// fixedClock keeps the importer's 2 s deadline (tested in the importer) out
// of these tests: a loaded machine or the race detector must not fail them.
var fixedClock = importer.Options{Now: func() time.Time { return exportedAt }}

func ptr[T any](v T) *T { return &v }

func input(def format.Definition) export.Input {
	return export.Input{Definition: def, UUID: testUUID, UpdateURL: ptr("https://eggs.example.test/egg.json"), ExportedAt: exportedAt}
}

// variant is one way to export an egg.
type variant struct {
	opt      export.Options
	encoding string
}

func (v variant) String() string {
	return fmt.Sprintf("%s/%s/hidden=%v", v.opt.Format, v.encoding, v.opt.IncludeHiddenDefaults)
}

func variants() []variant {
	var out []variant
	for _, hidden := range []bool{false, true} {
		for _, v := range [][2]string{
			{export.FormatHalvo, export.EncodingJSON}, {export.FormatHalvo, export.EncodingYAML},
			{export.FormatPTDLv2, export.EncodingJSON},
			{export.FormatPLCNv3, export.EncodingJSON}, {export.FormatPLCNv3, export.EncodingYAML},
		} {
			out = append(out, variant{export.Options{Format: v[0], IncludeHiddenDefaults: hidden}, v[1]})
		}
	}
	return out
}

// definitions are the eggs every property is checked with: the bundled
// ones, the largest one, the imported community corpus and random valid
// definitions.
func definitions(t *testing.T) map[string]format.Definition {
	t.Helper()
	out := map[string]format.Definition{"test-server": format.TestServer(), "largest": formattest.Largest()}
	for _, name := range defaults.Names {
		def, err := defaults.Definition(name)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = def
	}
	for _, name := range corpusFiles(t) {
		res, err := importer.Import(read(t, corpusDir, name), fixedClock)
		if err != nil || res.Definition == nil || len(format.Validate(*res.Definition)) > 0 {
			continue // cannot be stored, so it cannot be exported
		}
		out[name] = *res.Definition
	}
	if len(out) < 40 {
		t.Fatalf("only %d definitions", len(out))
	}
	valid := 0
	for seed := range uint64(400) {
		if def := randomDefinition(rand.New(rand.NewPCG(seed, 569))); len(format.Validate(def)) == 0 { //nolint:gosec // reproducible test data
			out[fmt.Sprintf("seed-%d", seed)] = def
			valid++
		}
	}
	if valid < 100 {
		t.Fatalf("only %d random definitions are valid", valid)
	}
	valid = 0
	for seed := range uint64(200) {
		if def := randomShellDefinition(rand.New(rand.NewPCG(seed, 564))); len(format.Validate(def)) == 0 { //nolint:gosec // reproducible test data
			out[fmt.Sprintf("shell-seed-%d", seed)] = def
			valid++
		}
	}
	if valid < 50 {
		t.Fatalf("only %d random shell-mode definitions are valid", valid)
	}
	return out
}

func clones(defs map[string]format.Definition) map[string]format.Definition {
	out := make(map[string]format.Definition, len(defs))
	for name, def := range defs {
		out[name] = def.Clone()
	}
	return out
}

// element matches the report pointers that name a list element left out as
// a whole; any other pointer names a value the target cannot hold.
var element = regexp.MustCompile(`^/(startup|startup/\d+/argv|started/(substrings|regexes)|config_files|config_files/\d+/edits|variables/\d+/rules/patterns)/\d+$`)

// comparison checks that back is orig except for exactly the lost pointers.
type comparison struct {
	lost map[string]bool // true once met
	errs []string
}

func (c *comparison) compare(orig, back any, at string) {
	if _, lost := c.lost[at]; lost && !element.MatchString(at) {
		c.lost[at] = true
		if reflect.DeepEqual(orig, back) {
			c.errs = append(c.errs, at+" is reported but kept")
		}
		return
	}
	switch o := orig.(type) {
	case map[string]any:
		b, ok := back.(map[string]any)
		if !ok {
			c.errs = append(c.errs, fmt.Sprintf("%s: %v became %v", at, orig, back))
			return
		}
		keys := map[string]bool{}
		for k := range o {
			keys[k] = true
		}
		for k := range b {
			keys[k] = true
		}
		for k := range keys {
			c.compare(o[k], b[k], at+"/"+k)
		}
	case []any:
		b, _ := back.([]any)
		n := 0
		for i, e := range o {
			p := at + "/" + strconv.Itoa(i)
			if _, lost := c.lost[p]; lost {
				c.lost[p] = true
				continue
			}
			var other any
			if n < len(b) {
				other = b[n]
			}
			n++
			c.compare(e, other, p)
		}
		if n != len(b) {
			c.errs = append(c.errs, fmt.Sprintf("%s: %d elements became %d", at, n, len(b)))
		}
	default:
		if !reflect.DeepEqual(orig, back) {
			c.errs = append(c.errs, fmt.Sprintf("%s: %#v became %#v", at, orig, back))
		}
	}
}

func tree(t *testing.T, def format.Definition) any {
	t.Helper()
	b, err := format.Canonical(def)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func issues(res importer.Result) string {
	var b strings.Builder
	for _, i := range res.Issues {
		if i.Severity == importer.SeverityInfo {
			continue
		}
		src, tgt := "", ""
		if i.SourcePointer != nil {
			src = *i.SourcePointer
		}
		if i.TargetPointer != nil {
			tgt = *i.TargetPointer
		}
		fmt.Fprintf(&b, "\n  %s %s %s -> %s: %s", i.Severity, i.Code, src, tgt, i.Detail)
	}
	return b.String()
}

// Exporting and importing gives the same egg except for exactly the fields
// of the report, in every format and encoding. The native format loses at
// most the blanked hidden defaults.
//
// Task: TASK-0569 AC-01
// AC: SPEC-0013 AC-09
func TestExportRoundTrip(t *testing.T) {
	defs := definitions(t)
	for _, v := range variants() {
		t.Run(v.String(), func(t *testing.T) {
			defs := clones(defs) // before Parallel: rendering a definition normalizes it in place
			t.Parallel()
			lossless, failed := 0, 0
			for name, def := range defs {
				report := export.ReportOf(input(def), v.opt)
				if len(report.Lossy) == 0 {
					lossless++
				}
				if errs := roundTrip(t, def, v, report); len(errs) > 0 {
					failed++
					if failed <= 5 {
						t.Errorf("%s:\n %s", name, strings.Join(errs, "\n "))
					}
				}
			}
			t.Logf("%d eggs, %d lossless, %d failed", len(defs), lossless, failed)
			if v.opt.Format == export.FormatHalvo && v.opt.IncludeHiddenDefaults && lossless != len(defs) {
				t.Errorf("the native export lost something in %d eggs", len(defs)-lossless)
			}
		})
	}
}

func roundTrip(t *testing.T, def format.Definition, v variant, report export.Report) []string {
	t.Helper()
	data, err := export.File(input(def), v.opt, v.encoding)
	if err != nil {
		return []string{err.Error()}
	}
	res, err := importer.Import(data, fixedClock)
	if err != nil {
		return []string{err.Error()}
	}
	if res.Definition == nil {
		return []string{"no definition" + issues(res)}
	}
	c := &comparison{lost: map[string]bool{}}
	for _, l := range report.Lossy {
		c.lost[l.Pointer] = false
		switch {
		case (l.Code == export.CodeHiddenDefaultBlanked) != strings.HasSuffix(l.Pointer, "/default"):
			c.errs = append(c.errs, fmt.Sprintf("wrong code %v", l))
		case v.opt.Format == export.FormatHalvo && l.Code != export.CodeHiddenDefaultBlanked:
			c.errs = append(c.errs, fmt.Sprintf("the native format loses %v", l))
		}
	}
	want := def.Clone()
	for i := range want.Startup {
		// The one line of a shell-mode command is changed, never left out.
		p := fmt.Sprintf("/startup/%d/argv", i)
		if _, lost := c.lost[p+"/0"]; lost && want.Shell() {
			delete(c.lost, p+"/0")
			c.lost[p] = false
		}
	}
	if _, lost := c.lost["/startup_mode"]; lost && want.Shell() {
		// The file holds the same line; without a shell it is these words.
		for i, cmd := range want.Startup {
			if argv, err := importer.Tokenize(cmd.Argv[0]); err == nil {
				want.Startup[i].Argv = argv
			}
		}
	}
	c.compare(tree(t, want), tree(t, *res.Definition), "")
	for p, met := range c.lost {
		if !met {
			c.errs = append(c.errs, p+" is reported but not a field of the egg")
		}
	}
	if len(report.Lossy) == 0 && (res.ErrorCount > 0 || len(format.Validate(*res.Definition)) > 0) {
		c.errs = append(c.errs, "a lossless file does not import cleanly"+issues(res))
	}
	if res.SourceUUID == nil || *res.SourceUUID != testUUID {
		c.errs = append(c.errs, "the UUID is lost")
	}
	if res.UpdateURL == nil || *res.UpdateURL != "https://eggs.example.test/egg.json" {
		c.errs = append(c.errs, "the update URL is lost")
	}
	if len(c.errs) > 0 {
		c.errs = append(c.errs, fmt.Sprintf("report %v; issues%s", report.Lossy, issues(res)))
	}
	return c.errs
}

// Every export is valid for the upstream panel (fixtures) and for the
// frozen contract schema, and says so in its own marker.
//
// Task: TASK-0569 AC-01
// AC: SPEC-0013 AC-09
func TestExportedFiles(t *testing.T) {
	contract := decode(t, read(t, "../../../../contracts/openapi/panel.yaml"))
	ref := func(name string) any { return map[string]any{"$ref": "#/components/schemas/" + name} }
	contracts := map[string]any{export.FormatHalvo: ref("EggExportFile"),
		export.FormatPTDLv2: ref("EggExportPtdlV2File"), export.FormatPLCNv3: ref("EggExportPlcnV3File")}
	upstream := map[string]any{
		export.FormatPTDLv2: decode(t, read(t, "testdata", "ptdl_v2.schema.json")),
		export.FormatPLCNv3: decode(t, read(t, "testdata", "plcn_v3.schema.json")),
	}
	defs := definitions(t)
	for _, v := range variants() {
		t.Run(v.String(), func(t *testing.T) {
			defs := clones(defs) // before Parallel: rendering a definition normalizes it in place
			t.Parallel()
			failed := 0
			for name, def := range defs {
				in := input(def)
				in.Icon = ptr("data:image/png;base64,iVBORw0KGgo=")
				data, err := export.File(in, v.opt, v.encoding)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				doc := decode(t, data)
				errs := violations(t, contract, contracts[v.opt.Format], doc)
				if s, ok := upstream[v.opt.Format]; ok {
					errs = append(errs, violations(t, s, s, doc)...)
				}
				if v.encoding == export.EncodingYAML && json.Valid(data) {
					errs = append(errs, "the YAML export is JSON")
				}
				m, _ := doc.(map[string]any)
				if vars, _ := m["variables"].([]any); v.opt.Format == export.FormatPTDLv2 {
					for i, e := range vars {
						o, _ := e.(map[string]any)
						if _, has := o["sort"]; has {
							errs = append(errs, fmt.Sprintf("variable %d has a sort member", i))
						}
					}
				}
				if m["exported_at"] != "2026-12-25T09:30:00Z" {
					errs = append(errs, fmt.Sprintf("exported_at %v", m["exported_at"]))
				}
				if len(errs) > 0 && failed < 5 {
					failed++
					t.Errorf("%s: %v", name, errs)
				}
			}
		})
	}
}

// gen makes random definitions that use every feature of the format, with
// texts that are hostile to quoting. Not all of them are valid.
type gen struct{ *rand.Rand }

func (g gen) chance(percent int) bool { return g.IntN(100) < percent }

func pick[T any](g gen, list ...T) T { return list[g.IntN(len(list))] }

func (g gen) join(sep string, maxParts int, parts ...string) string {
	out := make([]string, 1+g.IntN(maxParts))
	for i := range out {
		out[i] = pick(g, parts...)
	}
	return strings.Join(out, sep)
}

func (g gen) word() string {
	return g.join("", 4, "a", "Zz", "0", "42", ".", "/", "-", "_", " ", "  ", "'", `"`, `\`, "$", "$HOME", "`", "#", ";", "&", "|", "<", ">",
		"(", ")", "[", "]", "{", "}", "*", "?", "~", "!", "%", "=", ":", ",", "@", "+", "ü", "日本", "🎮", "null", "true", "yes", "^C")
}

func (g gen) lines() string {
	return g.join(pick(g, "\n", "\n\n", "\n  ", " \n", "\n\t"), 5, "#!/bin/bash", "echo 'it''s [x'", `printf "%s\n" "$X"`, "if [[ -f a ]]; then", "- a: |", "}", "ü",
		"key: value # no", "\t", "a", "", "{{SERVER_PORT}}", "\u00a0", "\u2028", "%YAML", "---", "...")
}

func (g gen) placeholder(env []string) string {
	keys := []string{"server.id", "server.memory_mib", "server.heap_mib", "server.bridge_host", "server.cpu_percent", "server.disk_mib",
		"server.container_port", "server.ip", "server.primary_ip", "server.primary_port", "node.gateway_ipv4"}
	common := []string{"server.heap_mib", "server.container_port", "server.ip"}
	for _, e := range env {
		common = append(common, "var."+e)
	}
	if g.chance(15) {
		return "{{" + pick(g, keys...) + "}}"
	}
	return "{{" + pick(g, common...) + "}}"
}

func (g gen) template(env []string) string {
	var b strings.Builder
	for range 1 + g.IntN(3) {
		if g.chance(35) {
			b.WriteString(g.placeholder(env))
		} else {
			b.WriteString(g.word())
		}
	}
	return b.String()
}

func (g gen) variable(env string, i int) format.Variable {
	v := format.Variable{EnvName: env, Name: fmt.Sprintf("%s %d", g.word(), i), Description: pick(g, "", g.word(), g.lines()),
		UserAccess: pick(g, "hidden", "read", "write", "write")}
	r := format.Rules{Type: pick(g, "string", "string", "integer", "boolean", "enum"), Required: g.chance(50), Patterns: []string{}, Values: []string{}}
	switch r.Type {
	case "string":
		v.Default = pick(g, "", "abc", g.word())
		if g.chance(30) {
			r.MinLength = ptr(int64(g.IntN(2)))
		}
		if g.chance(30) {
			r.MaxLength = ptr(int64(4 + g.IntN(60)))
		}
		for range g.IntN(3) {
			r.Patterns = append(r.Patterns, pick(g, `^.*$`, `^[a-z]*$`, `^(a|abc|)$`, `^[^/]*$`, `[/~#%@!;\x60]?`, `^\S*$`, `^\p{L}*$`, `^[ü]*`, `(?i)^ABC$`, `^a.c$`, `\z`, `^[a-zA-Z0-9]*$`,
				`^\w*$`, `^\w*.*$`, `^\w*.?$`, `^[[:alpha:]]*$`, `^a{,3}|$`))
		}
		if g.chance(20) {
			named, _ := importer.TranslateRules([]string{pick(g, "numeric", "alpha", "alpha_dash", "url", "email", "ipv4", "lowercase")}, "")
			r.Patterns = append(named.Patterns, r.Patterns...)
			v.Default = pick(g, "", "12", "abc", "https://example.test", "a@example.test", "127.0.0.1")
		}
	case "integer":
		v.Default = pick(g, "0", "20", "-5")
		if g.chance(40) {
			r.Minimum = ptr(int64(g.IntN(3) - 5))
		}
		if g.chance(40) {
			r.Maximum = ptr(int64(20 + g.IntN(1000)))
		}
	case "boolean":
		pair := pick(g, [2]string{"1", "0"}, [2]string{"true", "false"}, [2]string{"0", "1"}, [2]string{"yes", "no"})
		r.TrueValue, r.FalseValue = &pair[0], &pair[1]
		v.Default = pick(g, pair[0], pair[1])
	case "enum":
		r.Values = pick(g, []string{"a", "b"}, []string{"x y", "z"}, []string{"a,b", "c"}, []string{"a|b", "c"}, []string{`q"r`, "s"}, []string{`"a"`, "b"}, []string{"b", ` "a`}, []string{" lead", "0"}, []string{"", "a"})
		v.Default = pick(g, r.Values...)
	}
	if !r.Required && g.chance(20) {
		v.Default = ""
	}
	v.Rules = r
	return v
}

func (g gen) configFile(i int, env []string) format.ConfigFile {
	f := format.ConfigFile{Path: pick(g, "server.properties", "config/paper global.yml", "a.b/c.json", "ü.toml", "[x].ini") + pick(g, "", strconv.Itoa(i)),
		Parser: pick(g, format.Parsers...), Create: g.chance(90), Edits: []format.ConfigEdit{}}
	if g.chance(20) {
		f.Path, f.PathTemplate = pick(g, "worlds/", "")+g.placeholder(env)+f.Path, true
	}
	for range 1 + g.IntN(5) {
		e := format.ConfigEdit{Key: pick(g, "port", "a.b", "a", "x-y", "regex:^a", "a[0]", "a[0].b", "a[1][2]", "a[].b", "listeners.0.host", "a.*.b", "0", `a\.b`), Value: g.template(env),
			Type: pick(g, "auto", "auto", "auto", "string", "integer", "boolean")}
		switch {
		case e.Type == "integer" && g.chance(80):
			e.Value = pick(g, "0", "-1", "25565", "007", "9007199254740991", "9007199254740993")
		case e.Type == "boolean" && g.chance(80):
			e.Value = pick(g, "true", "false", "True")
		case g.chance(15):
			e.Value = pick(g, "true", "12", "null", "", "regex:x", "1.5")
		}
		if g.chance(35) {
			e.WhenCurrentEquals = ptr(pick(g, "", "a", "127.0.0.1", "regex:^x", "0", g.word()))
		} else if g.chance(20) {
			e.WhenCurrentMatches = ptr(pick(g, "^a$", "(a|b)(:[0-9]+)?", "x"))
		}
		f.Edits = append(f.Edits, e)
	}
	return f
}

func randomDefinition(r *rand.Rand) format.Definition {
	g := gen{r}
	// A name of spaces only is kept too, but the importer asks for a better one.
	d := format.Definition{Format: format.FormatV1, Name: pick(g, "Egg", "E"+g.word()), Author: pick(g, "", "a@example.test", g.word()),
		Description: pick(g, "", g.word(), g.lines()), Tags: []string{}, Features: []string{}, DefaultPort: 25565,
		StopTimeoutSeconds: importer.DefaultStopTimeout, StartupTimeoutSeconds: 300, Started: format.Started{Substrings: []string{}, Regexes: []string{}, StripAnsi: g.chance(30)},
		ConfigFiles: []format.ConfigFile{}, Variables: []format.Variable{}, FileDenylist: []string{}}
	if g.chance(30) {
		d.Tags = []string{"minecraft", "a-1"}
	}
	d.Features = append(d.Features, format.Features[:g.IntN(len(format.Features)+1)]...)
	if g.chance(20) {
		d.DefaultPort, d.StopTimeoutSeconds, d.StartupTimeoutSeconds = 19132, 60, 31
	}
	if g.chance(20) {
		d.Runtime = ptr(format.RuntimeJVM)
	}
	for i, ref := range []string{"ghcr.io/a/b:1", "docker.io/x/y@sha256:" + strings.Repeat("0a", 32), "eclipse-temurin:21"}[:1+g.IntN(3)] {
		im := format.Image{Label: pick(g, "Java "+strconv.Itoa(i), g.word(), strconv.Itoa(i)), Ref: ref}
		if d.Runtime != nil {
			im.JavaMajor = ptr(int64(21))
		}
		d.Images = append(d.Images, im)
	}
	env := []string{"SERVER_JARFILE", "_X1", "EXTRA_ARGS", "MOTD"}[:g.IntN(5)]
	for i, name := range env {
		d.Variables = append(d.Variables, g.variable(name, i))
	}
	for i := range 1 + g.IntN(3) {
		c := format.StartupCommand{Label: pick(g, "Default", g.word()), Argv: []string{pick(g, "java", "./srv", "/usr/bin/node")}}
		if i > 0 {
			c.Label += strconv.Itoa(i)
		}
		if d.Runtime != nil {
			c.Argv = append(c.Argv, format.SpliceJVMOpts)
		}
		for range g.IntN(5) {
			c.Argv = append(c.Argv, pick(g, "", "-jar", "--port", g.template(env), g.template(env)))
		}
		if g.chance(3) {
			c.Argv = append(c.Argv, "tab\there")
		}
		d.Startup = append(d.Startup, c)
	}
	switch g.IntN(5) {
	case 0, 1:
		d.Stop = format.Stop{Kind: "signal", Signal: ptr(pick(g, format.StopSignals...))}
	case 2:
		d.Stop = format.Stop{Kind: "native"}
	default:
		d.Stop = format.Stop{Kind: "command", Command: ptr(pick(g, "stop", "end now", g.word(), strings.Repeat("x", 300)))}
	}
	for range g.IntN(3) {
		d.Started.Substrings = append(d.Started.Substrings, pick(g, "Done", ")! For help, type ", g.word(), "a\nb", "regex:^Done$"))
	}
	if len(d.Started.Substrings) == 0 || g.chance(20) {
		d.Started.Regexes = append(d.Started.Regexes, `Done \(\d+`)
	}
	for i := range g.IntN(4) {
		d.ConfigFiles = append(d.ConfigFiles, g.configFile(i, env))
	}
	if g.chance(60) {
		d.Install = &format.Install{Image: "ghcr.io/pterodactyl/installers:debian", Shell: pick(g, format.Shells...),
			Script: pick(g, g.lines(), g.lines(), " ", "\n"), TimeoutSeconds: pick(g, int64(1800), 1800, 900)}
	}
	for range g.IntN(3) {
		d.FileDenylist = append(d.FileDenylist, pick(g, "*.jar", "/secret/**", "!keep", "a b", g.word()))
	}
	return d
}

// randomShellDefinition is a random definition in shell mode, with lines that
// do and that do not need a shell (SPEC-0002 D63).
func randomShellDefinition(r *rand.Rand) format.Definition {
	d := randomDefinition(r)
	g := gen{r}
	d.Runtime, d.StartupMode = nil, ptr(format.StartupModeShell)
	for i := range d.Images {
		d.Images[i].JavaMajor = nil
	}
	var env []string
	for _, v := range d.Variables {
		env = append(env, v.EnvName)
	}
	for i := range d.Startup {
		line := "./srv"
		if g.chance(70) {
			line = pick(g, "[ -f a ] && ./srv", "exec env X=1 ./srv", "if [[ -d .git ]]; then git pull; fi; ./srv", "\t./srv $(cat args) ", "./srv | tee log")
		}
		for range g.IntN(4) {
			line += pick(g, " ", "  ", "\t", ";") + pick(g, "--port", "$HOME", "${MOTD}", "'a b'", "\"it's\"", "`id`", "\\", "ü", g.placeholder(env), g.placeholder(env))
		}
		d.Startup[i].Argv = []string{line}
	}
	if d.Install != nil && g.chance(60) {
		d.Install.Rootfs = ptr(format.RootfsWritable)
	}
	return d
}

func lost(def format.Definition, formatName string) []export.Lossy {
	return export.ReportOf(input(def), export.Options{Format: formatName}).Lossy
}

// The bundled eggs' reports are pinned: this is what an admin loses.
//
// Task: TASK-0569 AC-01
func TestBundledEggReports(t *testing.T) {
	def, err := defaults.Definition("paper.json")
	if err != nil {
		t.Fatal(err)
	}
	if l := lost(def, export.FormatHalvo); len(l) != 0 {
		t.Errorf("halvo: %v", l)
	}
	for _, f := range []string{export.FormatPTDLv2, export.FormatPLCNv3} {
		got := lost(def, f)
		for _, want := range []export.Lossy{{Pointer: "/startup/0/argv/1", Code: export.CodeFieldUnsupported},
			{Pointer: "/runtime", Code: export.CodeFieldUnsupported}, {Pointer: "/images/0/java_major", Code: export.CodeFieldUnsupported}} {
			if !slices.Contains(got, want) {
				t.Errorf("%s lacks %v: %v", f, want, got)
			}
		}
	}
}
