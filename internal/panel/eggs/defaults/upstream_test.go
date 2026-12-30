package defaults_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// upstreamEggs is what the importer makes of each egg: its name and mode, and
// the warnings an admin would see in the import preview. A key that is missing
// here or renamed fails the test: installs know the eggs by their keys.
var upstreamEggs = []struct {
	key, name string
	shell     bool
	warnings  string
}{
	{"bungeecord", "Bungeecord", false, ""},
	{"forge", "Forge Minecraft", true, "rule_conflict startup_shell_construct"},
	{"sponge", "Sponge (SpongeVanilla)", false, ""},
	{"rust", "Rust", true, "default_invalid rule_untranslatable×4 startup_shell_construct variable_renamed"},
	{"ark", "Ark: Survival Evolved", true, "rule_untranslatable×4 startup_shell_construct"},
	{"csgo", "Counter-Strike: Global Offensive", false, "default_invalid"},
	{"source", "Custom Source Engine Game", false, "default_invalid×3 rule_untranslatable"},
	{"gmod", "Garrys Mod", true, "startup_shell_construct"},
	{"insurgency", "Insurgency", false, ""},
	{"tf2", "Team Fortress 2", false, "default_invalid"},
	{"mumble", "Mumble Server", false, "rule_untranslatable"},
	{"teamspeak3", "Teamspeak3 Server", false, ""},
}

// Every egg goes through the normal importer without an error, and gives a
// definition that the panel stores and reads back unchanged.
//
// Task: TASK-0573 AC-01
func TestUpstreamEggsImport(t *testing.T) {
	list, err := defaults.Upstream()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != len(upstreamEggs) {
		t.Fatalf("%d eggs, want %d", len(list), len(upstreamEggs))
	}
	for i, want := range upstreamEggs {
		t.Run(want.key, func(t *testing.T) {
			if list[i].Key != want.key {
				t.Fatalf("key %q, want %q", list[i].Key, want.key)
			}
			res, err := importer.Import(list[i].Source, importer.Options{Now: time.Now})
			if err != nil {
				t.Fatal(err)
			}
			if res.ErrorCount != 0 || res.Definition == nil || res.Truncated {
				t.Fatalf("the import has %d errors: %+v", res.ErrorCount, res.Issues)
			}
			def := *res.Definition
			if def.Name != want.name || def.Shell() != want.shell {
				t.Errorf("name %q, shell %v", def.Name, def.Shell())
			}
			// Without an update URL the panel contacts nobody about the egg.
			if res.UpdateURL != nil {
				t.Errorf("update URL %s", *res.UpdateURL)
			}
			if got := warnings(res); got != want.warnings {
				t.Errorf("warnings %q, want %q", got, want.warnings)
			}
			canon, err := format.Canonical(def)
			if err != nil {
				t.Fatal(err)
			}
			back, err := format.ParseCanonical(canon)
			if err != nil {
				t.Fatal(err)
			}
			if again, _ := format.Canonical(back); string(again) != string(canon) || len(format.Validate(back)) > 0 {
				t.Error("the stored definition does not read back unchanged")
			}
		})
	}
}

// warnings lists the codes of the warnings in order, each with its number.
func warnings(res importer.Result) string {
	n := map[string]int{}
	for _, i := range res.Issues {
		if i.Severity == importer.SeverityWarning {
			n[i.Code]++
		}
	}
	var out []string
	for code, count := range n {
		if count > 1 {
			code = fmt.Sprintf("%s×%d", code, count)
		}
		out = append(out, code)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

var (
	sourceRow  = regexp.MustCompile("^\\| `([a-z0-9-]+)` \\| ([^|]+) \\| `([^`]+)` \\| `database/Seeders/eggs/[a-z-]+/([^`/]+)` \\| `([0-9a-f]{64})` \\|$")
	changedRow = regexp.MustCompile("^\\| `([a-z0-9-]+)` \\| `([0-9a-f]{64})` \\|$")
)

// changedEggs are the files that differ from their originals: the texts here
// and the texts they replace, as the JSON files have them.
var changedEggs = map[string][]struct{ here, original string }{
	"forge": {{
		here:     `"container": "ghcr.io\/pelican-eggs\/installers:java_8"`,
		original: `"container": "eclipse-temurin:8-jdk-jammy"`,
	}, {
		here: `if ls libraries/net/minecraftforge/forge/*/unix_args.txt > /dev/null 2>&1; then\r\n  unix_args\r\nelse`,
		original: `if [[ $MC_VERSION =~ ^1\\.(17|18|19|20|21|22|23) || $FORGE_VERSION =~ ^1\\.(17|18|19|20|21|22|23) ]]; then\r\n  unix_args\r\n\r\n` +
			`# Check if someone has set MC to latest but overwrote it with older Forge version, otherwise we would have false positives\r\n` +
			`elif [[ $MC_VERSION == \"latest\" && $FORGE_VERSION =~ ^1\\.(17|18|19|20|21|22|23) ]]; then\r\n  unix_args\r\nelse`,
	}},
}

// upstream/SOURCES.md names every file with the hash of its original, the
// commit and the license, whose text ships with the eggs. A changed file has
// its own hash there, and is the original again without its changes.
//
// Task: TASK-0573 AC-01
func TestUpstreamEggs(t *testing.T) {
	page, err := os.ReadFile("upstream/SOURCES.md")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile("(?m)^- Repository: https://github.com/pterodactyl/panel\n- Commit: `[0-9a-f]{40}` \\(v[0-9.]+\\)\n- License: MIT, ").Match(page) {
		t.Error("no repository, commit or license")
	}
	license, err := os.ReadFile("upstream/LICENSE.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"The MIT License (MIT)", "Copyright © Dane Everitt", "The above copyright notice and this permission notice shall be included in all"} {
		if !strings.Contains(string(license), s) {
			t.Errorf("the license text lacks %q", s)
		}
	}
	list, err := defaults.Upstream()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir("upstream")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]bool{}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			files[e.Name()] = true
		}
	}
	var rows [][]string
	changed := map[string]string{}
	for line := range strings.Lines(string(page)) {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		line = strings.TrimSpace(line)
		if m := sourceRow.FindStringSubmatch(line); m != nil {
			rows = append(rows, m)
		} else if m := changedRow.FindStringSubmatch(line); m != nil {
			changed[m[1]] = m[2]
		} else {
			t.Fatalf("malformed row: %s", line)
		}
	}
	if len(changed) != len(changedEggs) {
		t.Errorf("%d changed files, want %d", len(changed), len(changedEggs))
	}
	if len(rows) != len(list) || len(files) != len(list) {
		t.Fatalf("%d rows, %d files, %d eggs", len(rows), len(files), len(list))
	}
	for i, m := range rows {
		src := string(list[i].Source)
		if c, ok := changedEggs[list[i].Key]; ok {
			if changed[list[i].Key] != sha256Hex(src) {
				t.Errorf("the changed egg %s is not the one that the page describes", list[i].Key)
			}
			for _, change := range c {
				if strings.Count(src, change.here) != 1 {
					t.Errorf("the egg %s lacks the change %q", list[i].Key, change.here)
				}
				src = strings.Replace(src, change.here, change.original, 1)
			}
		}
		if m[1] != list[i].Key || m[2] != upstreamEggs[i].name || m[3] != m[4] || !files[m[3]] || m[5] != sha256Hex(src) {
			t.Errorf("row %d does not describe the egg %s: %s", i+1, list[i].Key, m[0])
		}
	}
}

// A node with default settings pulls every image that a bundled egg names, also
// the one of its install script. The prefixes are those of the daemon
// (image.DefaultPrefixes), which the panel does not import.
//
// Task: TASK-0573 AC-01
func TestUpstreamEggImages(t *testing.T) {
	allowed := regexp.MustCompile(`^ghcr\.io/(pterodactyl|parkervcp|pelican-eggs)/(yolks|installers|games):[a-z0-9_]+$`)
	list, err := defaults.Upstream()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range list {
		res, err := importer.Import(b.Source, importer.Options{Now: time.Now})
		if err != nil {
			t.Fatal(err)
		}
		images := []string{res.Definition.Install.Image}
		for _, i := range res.Definition.Images {
			images = append(images, i.Ref)
		}
		for _, i := range images {
			if !allowed.MatchString(i) {
				t.Errorf("%s: a node refuses %q", b.Key, i)
			}
		}
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// The install script of the Forge egg starts Forge from what its installer
// made, whatever the version is called: from unix_args.txt, or from the jar of
// the versions before 1.17. The end of the script runs here, with an installer
// that only leaves the files behind.
//
// Task: TASK-0573
func TestForgeInstallScript(t *testing.T) {
	list, err := defaults.Upstream()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(b defaults.Bundled) bool { return b.Key == "forge" })
	res, err := importer.Import(list[i].Source, importer.Options{Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	_, end, ok := strings.Cut(res.Definition.Install.Script, "#Checking if downloaded jars exist\n")
	if !ok {
		t.Fatal("the script has another end")
	}
	const args = "libraries/net/minecraftforge/forge/%s/unix_args.txt"
	for _, tc := range []struct{ name, minecraft, forge, installed, jar string }{
		{"a year as the version", "26.4.1", "68.0.2", fmt.Sprintf(args, "26.4.1-68.0.2"), "forge-26.4.1-68.0.2.jar"},
		{"a version of later", "31.2", "99.0.1", fmt.Sprintf(args, "31.2-99.0.1"), "forge-31.2-99.0.1.jar"},
		{"1.21.11", "1.21.11", "61.2.6", fmt.Sprintf(args, "1.21.11-61.2.6"), "forge-1.21.11-61.2.6.jar"},
		{"only the Forge version is set", "latest", "1.20.1-47.4.32", fmt.Sprintf(args, "1.20.1-47.4.32"), "forge-1.20.1-47.4.32*.jar"},
		{"before 1.17", "1.16.5", "36.2.34", "forge-1.16.5-36.2.34.jar", "forge-1.16.5-36.2.34.jar"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			// The server had another version before.
			for _, f := range []string{"installer.jar", fmt.Sprintf(args, "1.18-38.0.17")} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, f), []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-c", `java() { mkdir -p "$(dirname "$INSTALLED")" && echo new > "$INSTALLED"; }`+"\n"+end) //nolint:gosec // the script of the egg
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "INSTALLED="+tc.installed, "MC_VERSION="+tc.minecraft, "FORGE_VERSION="+tc.forge, "FORGE_JAR="+tc.jar, "SERVER_JARFILE=server.jar")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			start, other := "unix_args.txt", "server.jar"
			if tc.installed == tc.jar {
				start, other = other, start
			}
			if got, err := os.ReadFile(filepath.Join(dir, start)); err != nil || string(got) != "new\n" { //nolint:gosec // the test's own directory
				t.Errorf("%s: %q %v", start, got, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, other)); !os.IsNotExist(err) {
				t.Errorf("there is a %s, too: %v", other, err)
			}
		})
	}
}
