package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The tests exercise the tool on the fixture tree in testdata/repo only
// (TASK-0157 review M3): the checks of the real tree run as
// `go run ./tools/docsref check`, so a product change never fails go test
// for a task that cannot edit docs/operator.
const fixtureRoot = "testdata/repo"

// fakeHelp answers like the binaries' help output.
func fakeHelp(_ context.Context, bin string, args ...string) (string, error) {
	switch {
	case bin == "halvo" && len(args) > 0 && args[0] == "help":
		return "usage:\n  halvo migrate [--dev]\n  halvo user create --username N\n", nil
	case bin == "halvo":
		return "Usage of " + args[0] + ":\n  -dev\n", nil
	case len(args) == 0:
		return "usage: halvod run|maintenance [flags]\n", nil
	case args[0] == "maintenance" && len(args) == 2:
		return "usage: halvod maintenance image-prune [--dry-run] | cleanup [flags]\n", nil
	}
	return "invalid halvod flags\n", nil
}

// fakeRender renders a tree's pages with fakeHelp instead of built
// binaries.
func fakeRender(ctx context.Context, root string) (map[string]string, error) {
	s, err := loadSource(root)
	if err != nil {
		return nil, err
	}
	pages, err := staticReferences(s)
	if err != nil {
		return nil, err
	}
	cli, err := cliReference(ctx, s, map[string]string{"halvo": "halvo", "halvod": "halvod"}, fakeHelp)
	if err != nil {
		return nil, err
	}
	pages[OperatorDir+"/reference/cli.md"] = cli
	return pages, nil
}

// fixtureCopy copies the fixture tree into a temporary directory and
// writes its freshly rendered reference pages there.
func fixtureCopy(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	src, err := os.OpenRoot(fixtureRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	err = fs.WalkDir(src.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(src.FS(), p)
		if err != nil {
			return err
		}
		writeFile(t, dst, p, string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	pages, err := fakeRender(context.Background(), dst)
	if err != nil {
		t.Fatal(err)
	}
	for rel, text := range pages {
		writeFile(t, dst, rel, text)
	}
	return dst
}

// writeFile and readFile work below root through an os.Root.
func writeFile(t *testing.T, root, rel, text string) {
	t.Helper()
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if err := r.MkdirAll(path.Dir(rel), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := r.WriteFile(rel, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, root, rel string) string {
	t.Helper()
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	b, err := r.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func runCheck(t *testing.T, root string) []string {
	t.Helper()
	findings, err := check(context.Background(), root, fakeRender)
	if err != nil {
		t.Fatal(err)
	}
	return findings
}

func wantFinding(t *testing.T, findings []string, want string) {
	t.Helper()
	for _, f := range findings {
		if strings.Contains(f, want) {
			return
		}
	}
	t.Errorf("no finding contains %q:\n%s", want, strings.Join(findings, "\n"))
}

// TestCheckCleanFixture: a freshly generated tree has no finding.
func TestCheckCleanFixture(t *testing.T) {
	root := fixtureCopy(t)
	if f := runCheck(t, root); len(f) != 0 {
		t.Fatalf("findings on a clean tree:\n%s", strings.Join(f, "\n"))
	}
}

// TestStaticReferencesRender: the generators read the fixture's constants,
// flag definitions and catalogs.
func TestStaticReferencesRender(t *testing.T) {
	s, err := loadSource(fixtureRoot)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := staticReferences(s)
	if err != nil {
		t.Fatal(err)
	}
	cfg := pages[OperatorDir+"/reference/config.md"]
	for _, want := range []string{
		"## Panel: `/etc/halvo/halvo.env`", "| `HALVO_LISTEN` | `--listen` |", "`HALVO_DATABASE_URL_FILE`", "`HALVO_PUBLIC_URL`",
		"| `HALVO_MAIL_PASSWORD` | `mail.password` | string | – | at most 512 characters; secret: set `HALVO_MAIL_PASSWORD_FILE` instead; root-only in the UI |",
		"| `HALVOD_SERVERS_DIR` | `--servers-dir` | `/var/lib/fixture/servers` | run, doctor |",
		"| `HALVOD_DISK_CHECK_INTERVAL` | `--disk-check-interval` | `1m0s` | run, doctor |",
		"| `HALVOD_STATE_DIR` | `--state-dir` | `/var/lib/fixture` | enroll, run, doctor |",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("config.md lacks %q", want)
		}
	}
	for _, refused := range []string{"`HALVOD_TOKEN`", "`HALVOD_JSON`", "`HALVOD_ENV_FILE`"} {
		if strings.Contains(cfg, refused) {
			t.Errorf("config.md lists %s, a flag without an environment form", refused)
		}
	}
	if !strings.Contains(pages[OperatorDir+"/reference/errors.md"], "| `schema_too_new` | 503 | Database schema is newer than this version |") {
		t.Error("errors.md lacks schema_too_new")
	}
}

// The reference names the format of a structured value, and a number of items
// only where the format has one.
//
// Task: TASK-0543 AC-01
// Task: TASK-0543 AC-03
func TestTASK0543ConfigNamesTheFormat(t *testing.T) {
	s, err := loadSource("../..")
	if err != nil {
		t.Fatal(err)
	}
	table, err := settingsTable(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"| `HALVO_INTEGRATIONS_PASTE_URL` | `integrations.paste.url` | string | – | at most 2048 characters; format `https_url`; root-only in the UI |",
		"| `HALVO_INTEGRATIONS_TELEMETRY_URL` | `integrations.telemetry.url` | string | – | at most 2048 characters; format `https_url`; root-only in the UI |",
		"format `cidr_list` (at most 64 items)",
		"| `HALVO_INTEGRATIONS_TELEMETRY_ENABLED` | `integrations.telemetry.enabled` | bool | `false` | only `false` has an effect: it forces telemetry off, `true` is ignored; root-only in the UI |",
	} {
		if !strings.Contains(table, want) {
			t.Errorf("the table lacks %q", want)
		}
	}
}

// Nothing on a node uploads a bundle: halvod doctor has no flag for it.
//
// Task: TASK-0543 AC-02
func TestHalvodDoctorHasNoUpload(t *testing.T) {
	page, err := os.ReadFile("../../docs/operator/reference/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(page), "\n### halvod doctor\n")
	section, _, _ = strings.Cut(section, "\n### ")
	if !found || strings.Count(section, "\n  -") < 10 {
		t.Fatalf("no flags of halvod doctor in\n%s", section)
	}
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "  -") && regexp.MustCompile(`(?i)upload|paste|share`).MatchString(line) {
			t.Errorf("a flag of halvod doctor: %s", line)
		}
	}
}

// TestCheckFindsMissingLiteral: a new HALVO_* literal fails the coverage
// check (TASK-0157 Goal) until the pages are regenerated.
func TestCheckFindsMissingLiteral(t *testing.T) {
	root := fixtureCopy(t)
	writeFile(t, root, "internal/panel/config/extra.go", "package config\n\n// EnvNew is new.\nconst EnvNew = \"HALVO_NEW_KEY\"\n")
	findings := runCheck(t, root)
	wantFinding(t, findings, "internal/panel/config/extra.go: HALVO_NEW_KEY is missing from docs/operator/reference/config.md")
	wantFinding(t, findings, "docs/operator/reference/config.md: out of date")
}

// TestCheckFindsNewFlagAndCode: a new halvod flag and a new problem code
// fail coverage.
func TestCheckFindsNewFlagAndCode(t *testing.T) {
	root := fixtureCopy(t)
	cfg := readFile(t, root, "internal/daemon/platform/config/config.go")
	writeFile(t, root, "internal/daemon/platform/config/config.go", strings.Replace(cfg,
		`f.StringVar(&c.S, "servers-dir",`, `f.StringVar(&c.S, "macvlan-parent", "", "macvlan parent")
		f.StringVar(&c.S, "servers-dir",`, 1))
	errs := readFile(t, root, "gen/errors/errors.go")
	errs = strings.Replace(errs, `	SchemaTooNew Code = "schema_too_new"`, "	SchemaTooNew Code = \"schema_too_new\"\n	PullDisabled Code = \"pull_disabled\"", 1)
	errs = strings.Replace(errs, "	case SchemaTooNew:", "	case PullDisabled:\n		return Definition{Title: \"Pulling is disabled\", Status: 409}, true\n	case SchemaTooNew:", 1)
	writeFile(t, root, "gen/errors/errors.go", errs)
	findings := runCheck(t, root)
	wantFinding(t, findings, "HALVOD_MACVLAN_PARENT (--macvlan-parent of halvod run) is missing")
	wantFinding(t, findings, "problem code pull_disabled is missing from docs/operator/reference/errors.md")
}

// TestCheckFindsDrift: a hand edit of a generated page is drift.
func TestCheckFindsDrift(t *testing.T) {
	root := fixtureCopy(t)
	cli := readFile(t, root, OperatorDir+"/reference/cli.md")
	writeFile(t, root, OperatorDir+"/reference/cli.md", strings.Replace(cli, "Usage of migrate", "Usage of migrate (edited)", 1))
	wantFinding(t, runCheck(t, root), "docs/operator/reference/cli.md: out of date at line")
}

// TestCheckFindsMissingTopic: every SPEC-0015 D7 page exists and is linked.
func TestCheckFindsMissingTopic(t *testing.T) {
	root := fixtureCopy(t)
	if err := os.Remove(filepath.Join(root, "docs/operator/doctor.md")); err != nil {
		t.Fatal(err)
	}
	index := readFile(t, root, OperatorDir+"/README.md")
	writeFile(t, root, OperatorDir+"/README.md", strings.Replace(index, "- [security](security.md)\n", "", 1))
	findings := runCheck(t, root)
	wantFinding(t, findings, "docs/operator/doctor.md: missing")
	wantFinding(t, findings, "README.md: does not link security.md")
}

// TestCheckFindsBrokenLinkAndHost: link and hygiene findings reach check.
func TestCheckFindsBrokenLinkAndHost(t *testing.T) {
	root := fixtureCopy(t)
	writeFile(t, root, OperatorDir+"/nodes.md", "# nodes\n\nSee [gone](missing.md) and https://halvo.io/.\n")
	findings := runCheck(t, root)
	wantFinding(t, findings, `link "missing.md": target does not exist`)
	wantFinding(t, findings, "URL host halvo.io is not an example host")
}

// The official download host is the only real host the guide may name
// (ADR-0041, TASK-0326); its parent and other subdomains stay refused.
func TestOfficialDownloadHost(t *testing.T) {
	for h, want := range map[string]bool{"get.halvo.dev": true, "GET.halvo.dev": true, "halvo.dev": false, "evil.halvo.dev": false,
		"get.halvo.dev.evil.com": false, "xget.halvo.dev": false, "a.get.halvo.dev": false} {
		if exampleHost(h) != want {
			t.Errorf("exampleHost(%q) = %v", h, !want)
		}
	}
	root := fixtureCopy(t)
	writeFile(t, root, OperatorDir+"/nodes.md", "# nodes\n\ncurl -fsSL https://get.halvo.dev/install.sh and https://evil.halvo.dev/x.\n")
	findings := runCheck(t, root)
	wantFinding(t, findings, "URL host evil.halvo.dev is not an example host")
	for _, f := range findings {
		if strings.Contains(f, "URL host get.halvo.dev") {
			t.Errorf("official host refused: %s", f)
		}
	}
}

func TestHelpLike(t *testing.T) {
	for out, want := range map[string]bool{"Usage of migrate:\n": true, "usage: halvod run\n": true, "invalid halvod flags\n": true,
		"Halvo is removed.\n": false, "": false} {
		if helpLike(out) != want {
			t.Errorf("helpLike(%q) = %v", out, !want)
		}
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Daemon: `/etc/halvo/halvod.env`": "daemon-etchalvohalvodenv",
		"halvo user create":               "halvo-user-create",
		"TLS and domains":                 "tls-and-domains",
		"Restore drills (quarterly)":      "restore-drills-quarterly",
		"`disk_quota`":                    "disk_quota",
		"Ports – panel":                   "ports--panel",
	} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseMarkdown(t *testing.T) {
	d := parseMarkdown("# Title\n\nSee [a](b.md#x) and `[c](d.md)`.\n\n```sh\n[e](f.md)\n# not a heading\n```\n\n## Title\n\n[ref]: g.md\n")
	if !d.anchors["title"] || !d.anchors["title-1"] || d.anchors["not-a-heading"] {
		t.Errorf("anchors = %v", d.anchors)
	}
	var targets []string
	for _, l := range d.links {
		targets = append(targets, l.target)
	}
	if !slices.Equal(targets, []string{"b.md#x", "g.md"}) {
		t.Errorf("links = %v", targets)
	}
}

func TestCheckLinksFindsBrokenTargets(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "docs", "operator")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.md", "# A\n\n[ok](b.md#b-part) [self](#a) [missing](c.md) [anchor](b.md#nope) [out](../../../x.md) [web](https://example.com/)\n")
	write("b.md", "# B\n\n## B part\n")
	findings, err := checkLinks(root, "docs/operator")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(findings, "\n")
	for _, want := range []string{`"c.md": target does not exist`, `"b.md#nope": no heading`, `"../../../x.md": leaves the repository`} {
		if !strings.Contains(joined, want) {
			t.Errorf("findings lack %q:\n%s", want, joined)
		}
	}
	if len(findings) != 3 {
		t.Errorf("want 3 findings, got:\n%s", joined)
	}
}

// A link of the product to the guide on GitHub names a page and a heading of
// this tree.
//
// Task: TASK-0707 AC-02
func TestCheckFindsBrokenProductLink(t *testing.T) {
	const blob = "https://github.com/halvo-dev/halvo/blob/main/"
	root := fixtureCopy(t)
	writeFile(t, root, OperatorDir+"/nodes.md", "# nodes\n\n## Hard quotas\n\n```sh\n# In code\n```\n")
	for name, tc := range map[string]struct{ file, text, want string }{
		"page":              {"web/app/src/a.ts", `const a = "` + blob + `docs/operator/nodes.md";`, ""},
		"heading":           {"web/app/src/a.ts", `const a = "` + blob + `docs/operator/nodes.md#hard-quotas";`, ""},
		"end of a sentence": {"deploy/example/README.md", "See " + blob + "docs/operator/nodes.md#hard-quotas.", ""},
		"Markdown link":     {"deploy/example/README.md", "[nodes](" + blob + "docs/operator/nodes.md), then", ""},
		"directory":         {"cmd/halvo/a.go", `"https://github.com/halvo-dev/halvo/tree/main/docs/operator/"`, ""},
		"other version":     {"cmd/halvo/a.go", `"https://github.com/halvo-dev/halvo/blob/v0.1.0/docs/gone.md"`, ""},
		"missing page":      {"internal/panel/a.go", `"` + blob + `docs/operator/gone.md"`, "internal/panel/a.go:3: link \"" + blob + "docs/operator/gone.md\": target does not exist"},
		"missing heading":   {"web/app/src/a.ts", `"` + blob + `docs/operator/nodes.md#soft-quotas"`, "no heading with anchor #soft-quotas in docs/operator/nodes.md"},
		"comment in code":   {"web/app/e2e/a.spec.ts", `"` + blob + `docs/operator/nodes.md#in-code"`, "no heading with anchor #in-code"},
		"template":          {"web/app/src/a.ts", "`" + blob + "docs/operator/nodes.md#${anchor}`", "no heading with anchor #${anchor}"},
		"heading of a file": {"packaging/a.txt", blob + "go.mod#module", "anchor on a non-Markdown file"},
		"outside":           {"contracts/a.yaml", blob + "../x.md", "no path of the repository"},
	} {
		t.Run(name, func(t *testing.T) {
			writeFile(t, root, tc.file, "\n\n"+tc.text+"\n")
			defer func() {
				if err := os.Remove(filepath.Join(root, filepath.FromSlash(tc.file))); err != nil {
					t.Error(err)
				}
			}()
			findings, err := checkProductLinks(root)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(findings) != 0 {
					t.Errorf("findings: %v", findings)
				}
				return
			}
			if len(findings) != 1 {
				t.Fatalf("want 1 finding, got %v", findings)
			}
			wantFinding(t, findings, tc.want)
		})
	}
	// The command runs the check.
	writeFile(t, root, "web/app/src/a.ts", `"`+blob+`docs/operator/gone.md"`)
	wantFinding(t, runCheck(t, root), "web/app/src/a.ts:1: link")
}

func TestHygieneRefusesRealHosts(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "docs", "operator")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	text := "ok https://panel.example.com:8443/ https://NAME https://203.0.113.7:8443/ ops@example.com https://<download host>/x 172.29.0.1\n" +
		"bad https://halvo.io/ admin@gmail.com 8.8.8.8 halvo_ak_0123456789abcdefghij0123\n"
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	findings, err := checkHygiene(root, "docs/operator")
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 4 {
		t.Fatalf("want 4 findings on line 2, got %d:\n%s", len(findings), strings.Join(findings, "\n"))
	}
	for _, f := range findings {
		if !strings.Contains(f, "a.md:2:") {
			t.Errorf("finding on the wrong line: %s", f)
		}
	}
}

func TestUsageCommands(t *testing.T) {
	usage := "usage:\n  halvo migrate [--dev]\n  halvo user create --username NAME\n  halvo user create --no-password\n" +
		"  halvo recovery init|rotate [--accept-risk]\n  halvo server power --node N (--all | SERVER_ID...) [--dev]\n  halvo --version\n" +
		"Every command but version reads the env file.\n"
	got := usageCommands("halvo", usage)
	want := [][]string{{"migrate"}, {"user", "create"}, {"recovery", "init"}, {"recovery", "rotate"}, {"server", "power"}}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("usageCommands = %v, want %v", got, want)
	}
	got = usageCommands("halvod", "usage: halvod maintenance image-prune [--dry-run] | cleanup [flags]\n")
	want = [][]string{{"maintenance", "image-prune"}, {"maintenance", "cleanup"}}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("usageCommands = %v, want %v", got, want)
	}
}

// TestFlagWalkFollowsCommandBranches: the walk takes only the branch of the
// evaluated command and both branches of other conditions.
func TestFlagWalkFollowsCommandBranches(t *testing.T) {
	src := `package config
import ("flag"; "time")
const Base = "/var/lib/x"
func newFlagSet(command string) *flag.FlagSet {
	f := flag.NewFlagSet("halvod", flag.ContinueOnError)
	var s string; var b bool; var d time.Duration
	f.StringVar(&s, "state-dir", Base+"/state", "state")
	if command == "enroll" {
		f.StringVar(&s, "panel", "", "panel")
	} else {
		f.DurationVar(&d, "interval", 60*time.Second, "interval")
		if command == "doctor" { f.BoolVar(&b, "json", false, "json") }
		if len(s) > 0 { f.BoolVar(&b, "either", true, "either") }
	}
	return f
}`
	s := &source{fset: token.NewFileSet(), packages: map[string]*goPackage{}}
	af, err := parser.ParseFile(s.fset, "x.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	p := &goPackage{dir: "x", importPath: "m/x", name: "config", consts: map[string]constSpec{}}
	f := &goFile{rel: "x.go", ast: af, pkg: p}
	p.files = []*goFile{f}
	p.consts["Base"] = constSpec{expr: af.Decls[1].(*ast.GenDecl).Specs[0].(*ast.ValueSpec).Values[0], file: f}
	_, fd, _ := funcDecl(p, "newFlagSet")
	names := func(command string) []string {
		var out []flagDef
		s.walkFlags(f, fd.Body.List, condEnv{"command": command}, &out)
		var n []string
		for _, d := range out {
			n = append(n, d.Name+"="+d.Default)
		}
		return n
	}
	if got := names("enroll"); !slices.Equal(got, []string{"state-dir=/var/lib/x/state", "panel="}) {
		t.Errorf("enroll: %v", got)
	}
	if got := names("doctor"); !slices.Equal(got, []string{"state-dir=/var/lib/x/state", "interval=1m0s", "json=false", "either=true"}) {
		t.Errorf("doctor: %v", got)
	}
	if got := names("run"); !slices.Equal(got, []string{"state-dir=/var/lib/x/state", "interval=1m0s", "either=true"}) {
		t.Errorf("run: %v", got)
	}
}

// TestCLIReferenceFromHelpOutput drives cliReference with a fake runner:
// the commands come from the usage text, each gets its -h output.
func TestCLIReferenceFromHelpOutput(t *testing.T) {
	s, err := loadSource(fixtureRoot)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	fake := func(_ context.Context, bin string, args ...string) (string, error) {
		calls = append(calls, bin+" "+strings.Join(args, " "))
		switch {
		case bin == "halvo" && len(args) > 0 && args[0] == "help":
			return "usage:\n  halvo migrate [--dev]\n  halvo user create --username N\n", nil
		case bin == "halvo":
			return "Usage of " + args[0] + ":\n  -dev\n", nil
		case len(args) == 0:
			return "usage: halvod run|maintenance [flags]\n", nil
		case args[0] == "maintenance" && len(args) == 2:
			return "usage: halvod maintenance image-prune [--dry-run] | cleanup [flags]\n", nil
		}
		return "invalid halvod flags\n", nil
	}
	out, err := cliReference(context.Background(), s, map[string]string{"halvo": "halvo", "halvod": "halvod"}, runner(fake))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"### halvo migrate", "### halvo user create", "### halvod run", "### halvod maintenance image-prune",
		"### halvod maintenance cleanup", "| `--dry-run` | bool | `false` |", "| `--servers-dir` | string | `/var/lib/fixture/servers` |"} {
		if !strings.Contains(out, want) {
			t.Errorf("cli.md lacks %q", want)
		}
	}
	if !slices.Contains(calls, "halvo user create -h --env-file=") {
		t.Errorf("calls = %v", calls)
	}
}

// The flag package's "    \t" usage indent is expanded, so the generated
// reference passes git diff --check (re-check finding on cli.md).
func TestFenceExpandsTabs(t *testing.T) {
	got := fence("  -listen string\n    \tdata-path listener\na\tb\n")
	want := "```text\n  -listen string\n        data-path listener\na       b\n```\n\n"
	if got != want {
		t.Fatalf("fence:\n%q\nwant\n%q", got, want)
	}
}

// The settings of an API that does not exist yet have a note, and no other
// setting has it.
//
// Task: TASK-0614 AC-05
func TestTASK0614ConfigNamesWhatHasNoEffect(t *testing.T) {
	s, err := loadSource("../..")
	if err != nil {
		t.Fatal(err)
	}
	table, err := settingsTable(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for line := range strings.SplitSeq(table, "\n") {
		if strings.Contains(line, "; "+noCompatAPI+" |") || strings.Contains(line, "| "+noCompatAPI+" |") {
			_, rest, _ := strings.Cut(line, "| `")
			variable, _, _ := strings.Cut(rest, "`")
			got = append(got, variable)
		}
	}
	if want := []string{"HALVO_COMPAT_CORS_ORIGINS", "HALVO_COMPAT_ENABLED", "HALVO_COMPAT_WEBSOCKET_ENABLED"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}
