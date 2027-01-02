package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/mail"
)

// fixtureConfig is DefaultConfig on a copy of testdata/ok with the
// fixture's two mail templates.
func fixtureConfig(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/ok")); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig(dir)
	cfg.MailTemplateNames = []string{"backup_finished", "test"}
	cfg.NotificationParams = map[string][]string{"backup_failed": {"server_name"}, "update_available": {"version"}}
	cfg.BannerParams = map[string][]string{"maintenance": {}, "node_guard_failed": {"node_name", "node_count"}}
	return cfg
}

func edit(t *testing.T, cfg Config, rel, old, repl string) {
	t.Helper()
	p := filepath.Join(cfg.Root, filepath.FromSlash(rel))
	data, err := os.ReadFile(p) //nolint:gosec // a fixture file under t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	if old == "" {
		data = append(data, repl...)
	} else {
		if !bytes.Contains(data, []byte(old)) {
			t.Fatalf("%s does not contain %q", rel, old)
		}
		data = bytes.Replace(data, []byte(old), []byte(repl), 1)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil { //nolint:gosec // a fixture file under t.TempDir
		t.Fatal(err)
	}
}

func run1(t *testing.T, cfg Config) []string {
	t.Helper()
	findings, err := Check(cfg)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		out = append(out, f.String())
	}
	return out
}

func TestFixturePasses(t *testing.T) {
	if got := run1(t, fixtureConfig(t)); len(got) != 0 {
		t.Fatalf("findings on the clean fixture:\n%s", strings.Join(got, "\n"))
	}
}

const (
	enPO   = "web/app/src/locales/en/messages.po"
	dePO   = "web/app/src/locales/de/messages.po"
	errTS  = "web/app/src/lib/problem-messages.ts"
	ntfTS  = "web/app/src/lib/notification-messages.ts"
	perms  = "contracts/permissions.yaml"
	deTxt  = "internal/panel/i18n/de/mail.txt.tmpl"
	deHTML = "internal/panel/i18n/de/mail.html.tmpl"
	enTxt  = "internal/panel/i18n/en/mail.txt.tmpl"
	allow  = "tools/i18ncheck/allowlist.txt"
)

// SPEC-0013 AC-05 (D17, D18, D25(18)): each case breaks the clean fixture
// in one way and must produce exactly the expected findings.
// AC: SPEC-0013 AC-05
func TestNegativeCases(t *testing.T) {
	type change struct{ file, old, repl string }
	cases := []struct {
		name    string
		changes []change
		want    []string // substrings, one per expected finding
	}{
		{"error code without a text", []change{{errTS, "  backup_limit_reached: msg`The server has reached its backup limit of {limit}.`,\n", ""}},
			[]string{errTS + ": errors: backup_limit_reached has no text in messages"}},
		{"new contract error code", []change{{"contracts/errors.yaml", "", "  - code: macvlan_unavailable\n    type: urn:halvo:problem:macvlan_unavailable\n    title: Macvlan unavailable\n    status: 409\n"}},
			[]string{"errors: macvlan_unavailable has no text in messages"}},
		{"empty German translation", []change{{dePO, `msgstr "Der Server hat sein Backup-Limit von {limit} erreicht."`, `msgstr ""`}},
			[]string{dePO + ":11: errors: backup_limit_reached has no de translation"}},
		{"text missing from the German catalog", []change{{dePO, `msgid "The {kind} was not found."`, `msgid "The {kind} was not found!"`}},
			[]string{dePO + ": errors: not_found: \"The {kind} was not found.\" is not in the de catalog"}},
		{"text missing from the English catalog", []change{{enPO, `msgid "The {kind} was not found."`, `msgid "The {kind} was not found!"`}},
			[]string{enPO + ": errors: not_found: \"The {kind} was not found.\" is not in the en catalog"}},
		{"German placeholder differs", []change{{dePO, `msgstr "{kind} wurde nicht gefunden."`, `msgstr "{type} wurde nicht gefunden."`}},
			[]string{"errors: not_found: the de translation uses [type], the source [kind]"}},
		{"malformed German message", []change{{dePO, `msgstr "{kind} wurde nicht gefunden."`, `msgstr "{kind wurde nicht gefunden."`}},
			[]string{"errors: not_found: malformed de translation"}},
		{"unknown error code", []change{{errTS, "  // A comment line inside the map.\n", "  gone_code: msg`Gone.`,\n"}},
			[]string{errTS + ":7: errors: gone_code is not a errors value of the contract"}},
		{"duplicate key", []change{{errTS, "  // A comment line inside the map.\n", "  not_found: msg`The ${kind} was not found.`,\n"}},
			[]string{errTS + ":7: errors: not_found is listed twice"}},
		{"unparseable entry", []change{{errTS, "  // A comment line inside the map.\n", "  not_found: t(\"x\"),\n"}},
			[]string{errTS + ": errors: cannot read the errors catalog messages"}},
		{"missing catalog file", []change{{errTS, "const messages:", "const others:"}},
			[]string{"no object messages"}},
		{"notification kind without a text", []change{{ntfTS, "  update_available: msg`Halvo {version} is available.`,\n", ""}},
			[]string{ntfTS + ": notifications: update_available has no text in notificationMessages"}},
		{"notification placeholder outside params", []change{{ntfTS, "msg`The backup of {server_name} failed.`", "msg`The backup of {serverName} failed.`"},
			{enPO, `"The backup of {server_name} failed."`, `"The backup of {serverName} failed."`}, {enPO, `"The backup of {server_name} failed."`, `"The backup of {serverName} failed."`}, {dePO, `msgid "The backup of {server_name} failed."`, `msgid "The backup of {serverName} failed."`},
			{dePO, `msgstr "Das Backup von {server_name} ist fehlgeschlagen."`, `msgstr "Das Backup von {serverName} ist fehlgeschlagen."`}},
			[]string{ntfTS + ":4: notifications: backup_failed uses the placeholder {serverName}, which is not one of its params [server_name]"}},
		{"banner kind without a text", []change{{ntfTS, "  maintenance: msg`The panel is in maintenance mode.`,\n", ""}},
			[]string{"banners: maintenance has no text in systemBannerMessages"}},
		{"nested placeholder dropped in German", []change{{dePO, "{Der Netzwerkschutz ist auf {node_name} ausgefallen.}", "{Der Netzwerkschutz ist ausgefallen.}"}},
			[]string{"banners: node_guard_failed: the de translation uses [node_count node_count #], the source [node_count node_count # node_name]"}},
		{"number of a plural dropped in German", []change{{dePO, "auf # Knoten ausgefallen", "auf Knoten ausgefallen"}},
			[]string{"banners: node_guard_failed: the de translation uses [node_count node_name], the source [node_count node_count # node_name]"}},
		{"permission without German", []change{{perms, "    description_de: Serverkonsole lesen.\n", ""}},
			[]string{perms + ": permissions: server.console.read has no description_de"}},
		{"permission with du", []change{{perms, "Ihre Dateien ändern.", "Deine Dateien ändern."}},
			[]string{perms + ": permissions: server.files.update: description_de addresses the reader with \"Deine\""}},
		{"German catalog with du", []change{{dePO, "Bitte melden Sie sich später an.", "Bitte melde dich später an."}},
			[]string{dePO + ":23: sie: "}},
		{"German mail with du", []change{{deTxt, "Guten Tag,\n\n", "Hallo, hast du Zeit?\n\n"}},
			[]string{deTxt + ":3: sie: addresses the reader with \"du\""}},
		{"mail template part missing", []change{{deTxt, `{{define "test.subject"}}Test-E-Mail{{end}}`, ""}},
			[]string{deTxt + ": mail-templates: template test.subject is missing in de", `define "test.subject" (txt) is missing in de`}},
		{"required template missing everywhere", []change{{deHTML, "{{define \"test.html\"}}{{template \"head\" .}}<p>{{.PanelHost}}</p>{{end}}\n", ""},
			{"internal/panel/i18n/en/mail.html.tmpl", "{{define \"test.html\"}}{{template \"head\" .}}<p>{{.PanelHost}}</p>{{end}}\n", ""}},
			[]string{deHTML + ": mail-templates: template test.html is missing in de", "en/mail.html.tmpl: mail-templates: template test.html is missing in en"}},
		{"mail placeholder differs", []change{{deTxt, "{{if .Succeeded}}{{.BackupName}}", "{{if .Succeeded}}{{.ServerName}}"}},
			[]string{`mail-templates: define "backup_finished.text" uses [.Link .Purpose .ServerName .Succeeded eq()] in de but [.BackupName .Link .Purpose .Succeeded eq()] in en`}},
		{"mail button dropped", []change{{deHTML, `{{template "button" (button .Link "Open")}}`, `<a href="{{.Link}}">Öffnen</a>`}},
			[]string{`define "backup_finished.html" uses`}},
		{"mail template does not parse", []change{{enTxt, "{{.Link}}\n{{end}}", "{{.Link}\n{{end}}"}},
			[]string{"cannot read the txt templates of en"}},
		{"decimal unit in the catalog", []change{{dePO, "Ein langer Text", "Ein 5 MB langer Text"}},
			[]string{dePO + ":35: units: unit \"MB\" in catalog text"}},
		{"binary unit in the catalog", []change{{dePO, "Ein langer Text", "Ein 5 MiB langer Text"}},
			[]string{dePO + ":35: units: unit \"MiB\" in catalog text"}},
		{"unit in an English msgstr only", []change{{enPO, "msgstr \"\"\n\"A long \"", "msgstr \"\"\n\"A 2 GiB long \""}},
			[]string{enPO + ":35: units: unit \"GiB\" in catalog text \"A 2 GiB long text"}},
		{"decimal unit in a mail template", []change{{deTxt, "{{.Link}}\n", "{{.Link}} (2 GB)\n"}},
			[]string{deTxt + ":6: units: unit \"GB\" in mail template line"}},
		{"decimal unit in a Go literal", []change{{"cmd/halvo/main.go", "\t_ = \"kB\"\n", "\t_ = \"kB\"\n\tfmt.Printf(\"%dMB free\\n\", 5)\n"}},
			[]string{"cmd/halvo/main.go:12: units: unit \"MB\" in Go string literal \"%dMB free\\n\""}},
		{"binary unit in a Go literal", []change{{"cmd/halvo/main.go", "\t_ = \"kB\"\n", "\t_ = \"kB\"\n\tfmt.Printf(\"%d MiB free\\n\", 5)\n"}},
			[]string{"cmd/halvo/main.go:12: units: unit \"MiB\" in Go string literal"}},
		{"decimal unit in a TypeScript literal", []change{{"web/app/src/lib/sizes.tsx", "title={`${mib}`}", "title={`${mib} MB`}"}},
			[]string{"web/app/src/lib/sizes.tsx:10: units: unit \"MB\" in TypeScript string literal or JSX text \"${…} MB\""}},
		{"binary unit in JSX text", []change{{"web/app/src/lib/sizes.tsx", "<span>{size} free</span>", "<span>{size} MiB free</span>"}},
			[]string{"web/app/src/lib/sizes.tsx:12: units: unit \"MiB\" in TypeScript string literal or JSX text \"MiB free\""}},
		{"unit after a regex that follows return", []change{{"web/app/src/lib/sizes.tsx", `? "plain" : "x"`, `? "5 MB" : "x"`}},
			[]string{"web/app/src/lib/sizes.tsx:6: units: unit \"MB\" in TypeScript string literal or JSX text \"5 MB\""}},
		{"stale allowlist entry", []change{{allow, "", "*: 10 TB\n"}},
			[]string{allow + ":7: units: allowlist entry \"*: 10 TB\" matches nothing; remove it"}},
		{"allowlisted literal changed", []change{{"cmd/halvo/main.go", "_ = \"kB\"", "_ = \"KB\""}},
			[]string{"cmd/halvo/main.go:11: units: unit \"KB\"", allow + ":6: units: allowlist entry \"cmd/halvo/main.go: kB\" matches nothing"}},
		{"permission without English", []change{{perms, "    description_en: Read the server console.\n", ""}},
			[]string{perms + ": permissions: server.console.read has no description_en"}},
		{"German HTML mail with du", []change{{deHTML, "<p dir=\"ltr\">Guten Tag,", "<p dir=\"ltr\">Hast du Zeit,"}},
			[]string{deHTML + ":3: sie: addresses the reader with \"du\""}},
		{"notification catalog file missing", []change{{ntfTS, "export const notificationMessages = {", "export const notifications = {"}, {ntfTS, "export const systemBannerMessages = {", "export const banners = {"}},
			[]string{"notifications: cannot read the notifications catalog notificationMessages", "banners: cannot read the banners catalog systemBannerMessages"}},
		{"define only in English", []change{{enTxt, "", "{{define \"extra\"}}x{{end}}\n"}},
			[]string{deTxt + ": mail-templates: define \"extra\" (txt) is missing in de"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := fixtureConfig(t)
			for _, ch := range c.changes {
				edit(t, cfg, ch.file, ch.old, ch.repl)
			}
			got := run1(t, cfg)
			if len(got) != len(c.want) {
				t.Fatalf("got %d findings, want %d:\n%s", len(got), len(c.want), strings.Join(got, "\n"))
			}
			for _, w := range c.want {
				if !slices.ContainsFunc(got, func(g string) bool { return strings.Contains(g, w) }) {
					t.Errorf("no finding contains %q:\n%s", w, strings.Join(got, "\n"))
				}
			}
		})
	}
}

// A source that cannot be read at all is an error (exit 2), not a finding.
func TestUnreadableSources(t *testing.T) {
	for _, rel := range []string{enPO, "contracts/errors.yaml", "contracts/openapi/panel.yaml", perms, allow} {
		cfg := fixtureConfig(t)
		if err := os.Remove(filepath.Join(cfg.Root, rel)); err != nil {
			t.Fatal(err)
		}
		if _, err := Check(cfg); err == nil {
			t.Errorf("%s missing: no error", rel)
		}
	}
	cfg := fixtureConfig(t)
	edit(t, cfg, dePO, `msgid "The {kind} was not found."`, `msgfoo "x"`)
	if _, err := Check(cfg); err == nil || !strings.Contains(err.Error(), "unknown keyword") {
		t.Fatalf("malformed PO: %v", err)
	}
}

func TestCLI(t *testing.T) {
	cfg := fixtureConfig(t)
	config := func(root string) Config {
		c := cfg
		c.Root = root
		return c
	}
	var out, errOut bytes.Buffer
	if code := cli([]string{"-root", cfg.Root}, &out, &errOut, config); code != 0 || !strings.Contains(out.String(), "complete") {
		t.Fatalf("clean: %d %s %s", code, out.String(), errOut.String())
	}
	edit(t, cfg, dePO, `msgstr "Halvo {version} ist verfügbar."`, `msgstr ""`)
	out.Reset()
	errOut.Reset()
	if code := cli([]string{"-root", cfg.Root}, &out, &errOut, config); code != 1 || !strings.Contains(out.String(), "update_available has no de translation") {
		t.Fatalf("finding: %d %s %s", code, out.String(), errOut.String())
	}
	if code := cli([]string{"-root", t.TempDir()}, &out, &errOut, config); code != 2 {
		t.Fatalf("empty root: %d", code)
	}
	if code := cli([]string{"extra"}, &out, &errOut, config); code != 2 {
		t.Fatalf("usage: %d", code)
	}
}

func TestICUArgs(t *testing.T) {
	cases := map[string][]string{
		"plain":       {},
		"{a} and {b}": {"a", "b"},
		"{0} of {1}":  {"0", "1"},
		"{n, number}": {"n"},
		"{n, plural, one {# item} other {# items of {owner}}}": {"n", "n #", "owner"},
		"{n, plural, one {an item} other {{n} items}}":         {"n", "n #"},
		"{n, plural, one {# item} other {items}}":              {"n"},
		"{kind, select, file {a {name}} other {b}}":            {"kind", "name"},
		"it''s {x}":                 {"x"},
		"quoted '{literal}' {real}": {"real"},
		"node's {name}":             {"name"},
	}
	for msg, want := range cases {
		got, err := icuArgs(msg)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("icuArgs(%q) = %v, %v; want %v", msg, got, err, want)
		}
	}
	for _, bad := range []string{"{unclosed", "extra }", "{n, plural, one}", "{n, plural, one {x}", "{a b}", "{}"} {
		if _, err := icuArgs(bad); err == nil {
			t.Errorf("icuArgs(%q): no error", bad)
		}
	}
}

func TestLinguiID(t *testing.T) {
	cases := map[string]string{
		"plain":                              "plain",
		"The ${name} of ${obj.prop}":         "The {name} of {0}",
		"${a.b} ${c} ${d()}":                 "{0} {c} {1}",
		"a \\` tick and \\\\ slash \\$":      "a ` tick and \\ slash $",
		"{count, plural, one {#} other {#}}": "{count, plural, one {#} other {#}}",
	}
	for raw, want := range cases {
		if got, err := linguiID(raw); err != nil || got != want {
			t.Errorf("linguiID(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
}

func TestTSLiterals(t *testing.T) {
	src := "// a 'comment' \"here\"\n" +
		"const a = 'single \\' quote';\n" +
		"/* block \"x\" */ const b = \"double\";\n" +
		"const re = /\"not a string\"/g, c = x / 2 / \"y\";\n" +
		"const d = `tpl ${\"inner\"} ${`nested ${'deep'}`} end`;\n" +
		"const e = <a href=\"h\">x</a>;\n" +
		"function f(a) { return /'/.test(a) ? 'after' : typeof /\"/; }\n" +
		"const g = a < b ? 'lt' : 'ge', h = <Trans>Some\n   text {n} more <b>bold</b></Trans>;\n" +
		"const i = cond && <Frag><>frag</><br /></Frag>;\n"
	var got []string
	for _, l := range tsLiterals(src, true) {
		got = append(got, l.Text)
	}
	want := []string{"single ' quote", "double", "y", "inner", "deep", "nested ${…}", "tpl ${…} ${…} end", "h", "x", "after",
		"lt", "ge", "Some text", "more", "bold", "frag"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	// A .ts file has no JSX: a < is a comparison.
	got = got[:0]
	for _, l := range tsLiterals("const x = a <b> c; const y = 'z';\n", false) {
		got = append(got, l.Text)
	}
	if !slices.Equal(got, []string{"z"}) {
		t.Fatalf(".ts: %q", got)
	}
}

func TestGlobMatch(t *testing.T) {
	for _, c := range []struct {
		glob, name string
		want       bool
	}{
		{"*", "a/b/c.go", true},
		{"internal/shared/units/**", "internal/shared/units/units.go", true},
		{"internal/shared/units/**", "internal/shared/unitsx/units.go", false},
		{"web/app/src/lib/format.ts", "web/app/src/lib/format.ts", true},
		{"web/**/format.ts", "web/app/src/lib/format.ts", true},
		{"web/*/format.ts", "web/app/src/lib/format.ts", false},
	} {
		if got := globMatch(c.glob, c.name); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v", c.glob, c.name, got)
		}
	}
}

// AC-04 (SPEC-0013 D30(5)): the tool's template list is the mail module's,
// so it covers the M5 templates (email_mfa_code … email_change_notice) and
// SPEC-0011's transfer_finished.
// AC: SPEC-0013 AC-04
func TestMailTemplateListMatchesTheMailModule(t *testing.T) {
	if !slices.Equal(DefaultConfig(".").MailTemplateNames, mail.Templates) {
		t.Fatalf("the default template list is not mail.Templates")
	}
	for _, name := range []string{"email_mfa_code", "recovery_code_used", "passkey_suspect", "factor_added", "factor_removed", "email_change_confirm", "email_change_notice", "transfer_finished"} {
		if !slices.Contains(MailTemplates, name) {
			t.Errorf("%s is not covered", name)
		}
	}
	cfg := DefaultConfig(".")
	if !slices.Equal(slices.Concat(cfg.Locales, cfg.Community), i18n.Locales) {
		t.Fatalf("locales differ from the panel's: %v and %v", cfg.Locales, cfg.Community)
	}
}

// A community-reviewed locale may lack texts; what it has must fit English.
//
// Task: TASK-0602 AC-01, AC-03
func TestCommunityLocales(t *testing.T) {
	const (
		ptTxt = "internal/panel/i18n/pt_BR/mail.txt.tmpl"
		ptPO  = "web/app/src/locales/pt_BR/messages.po"
	)
	for name, c := range map[string]struct {
		file, text string
		want       []string
	}{
		"empty catalog":        {ptPO, "msgid \"\"\nmsgstr \"\"\n\"Language: pt_BR\\n\"\n", nil},
		"one template":         {ptTxt, "{{define \"test.text\"}}Teste de {{.PanelHost}}{{end}}\n", nil},
		"other placeholder":    {ptTxt, "{{define \"test.text\"}}Teste de {{.Link}}{{end}}\n", []string{ptTxt + ":1: mail-templates: define \"test.text\" uses [.Link] in pt-BR but [.PanelHost] in en"}},
		"template of the past": {ptTxt, "{{define \"gone.subject\"}}x{{end}}\n", []string{ptTxt + ":1: mail-templates: define \"gone.subject\" (txt) no longer exists in en"}},
		"broken template":      {ptTxt, "{{define \"test.text\"}}", []string{ptTxt + ": mail-templates: cannot read the txt templates of pt-BR"}},
		"unit in a catalog":    {ptPO, "msgid \"At most {n}\"\nmsgstr \"No máximo {n} MiB\"\n", []string{ptPO + ":1: units: unit \"MiB\""}},
		"units of a choice":    {ptPO, "msgid \"Decimal (MB, GB)\"\nmsgstr \"Decimais (MB, GB)\"\n", nil},
		"other units":          {ptPO, "msgid \"Decimal (MB, GB)\"\nmsgstr \"Decimais (MB, TB)\"\n", []string{ptPO + ":1: units: unit \"MB\""}},
		"unit in a mail":       {ptTxt, "{{define \"test.text\"}}{{.PanelHost}}: 5 MiB{{end}}\n", []string{ptTxt + ":1: units: unit \"MiB\""}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := fixtureConfig(t)
			p := filepath.Join(cfg.Root, filepath.FromSlash(c.file))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(c.text), 0o600); err != nil {
				t.Fatal(err)
			}
			got := run1(t, cfg)
			if len(got) != len(c.want) {
				t.Fatalf("findings %q, want %q", got, c.want)
			}
			for i, want := range c.want {
				if !strings.Contains(got[i], want) {
					t.Errorf("finding %q, want %q", got[i], want)
				}
			}
		})
	}
}

// The repository itself: the checks this task owns (mail templates,
// permissions, Sie, the Go-side units) are clean. The keyed catalogs of
// error codes, notification and banner kinds and the SPA's unit literals
// are TASK-0125's (SPEC-0013 D26) and TASK-0126 wires the whole check into
// task lint.
func TestRepository(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Stat(os.DirFS(root), "contracts/errors.yaml"); err != nil {
		t.Skip("not in the repository")
	}
	findings, err := Check(DefaultConfig(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		switch {
		case f.Check == "errors", f.Check == "notifications", f.Check == "banners",
			// SPEC-0014 D40: the SPA's unit literals are TASK-0125's (it
			// runs stacked on this branch); the Go side is clean.
			f.Check == "units" && strings.HasPrefix(f.File, "web/app/src/"):
			t.Logf("open for TASK-0125: %s", f)
		default:
			t.Errorf("%s", f)
		}
	}
}
