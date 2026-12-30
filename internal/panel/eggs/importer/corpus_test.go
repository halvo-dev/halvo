package importer_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// Run with HALVO_UPDATE_GOLDEN=1 to rewrite the goldens, the summary and
// the image list; the diff is then reviewed.
var update = os.Getenv("HALVO_UPDATE_GOLDEN") == "1"

const corpusDir = "testdata/corpus"

// steamCMD is the collection of TASK-0567, complete at one commit. It has a
// directory of its own, so that the tests of other packages and the fuzz
// seeds keep to the mixed files beside it.
const steamCMD = "pelican-eggs-games-steamcmd"

// corpusFiles lists the eggs by their path below corpusDir.
func corpusFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, dir := range []string{".", steamCMD} {
		entries, err := os.ReadDir(filepath.Join(corpusDir, dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() || e.Name() == "SOURCES.md" {
				continue
			}
			out = append(out, path.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

// collection is the source a corpus file belongs to: its directory, or the
// part of its name before the first "--".
func collection(file string) string {
	if dir := path.Dir(file); dir != "." {
		return dir
	}
	name, _, _ := strings.Cut(file, "--")
	return name
}

// maxFail is how many eggs of a collection may fail to import: with error
// issues, or refused as a whole. The 16 are eggs with an undeclared or
// misspelled placeholder, an image without a tag or a variable declared twice;
// corpus-summary.json names them. Lower a number when fewer fail.
// Rewriting the goldens does not raise it.
var maxFail = map[string]int{
	steamCMD:                        16,
	"derived":                       0,
	"pelican-eggs-games-standalone": 0,
	"pelican-eggs-generic":          0,
	"pelican-eggs-minecraft":        0,
	"pelican-eggs-voice":            0,
	"pterodactyl-panel":             0,
}

type corpusCount struct{ clean, warn, fail int }

func (c corpusCount) files() int { return c.clean + c.warn + c.fail }

type summaryEntry struct {
	File     string `json:"file"`
	Format   string `json:"format"`
	Encoding string `json:"encoding"`
	Outcome  string `json:"outcome"`          // "clean" (no error issues), "errors" or "rejected" (no import at all)
	Reason   string `json:"reason,omitempty"` // of a rejection
	// Mode is the startup mode if it is shell; the entry of an argv egg has
	// none (D67).
	Mode  string   `json:"startup_mode,omitempty"`
	Codes []string `json:"codes"` // sorted unique severity:code
}

func tryImport(t *testing.T, name string) (importer.Result, error) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(corpusDir, name)) //nolint:gosec // names from the corpus directory listing
	if err != nil {
		t.Fatal(err)
	}
	return importer.Import(data, importer.Options{})
}

func importFile(t *testing.T, name string) importer.Result {
	t.Helper()
	res, err := tryImport(t, name)
	if err != nil {
		t.Fatalf("%s: rejected: %v", name, err)
	}
	return res
}

func writeOrCompare(t *testing.T, path string, got []byte) {
	t.Helper()
	if update {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil { //nolint:gosec // test golden
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path) //nolint:gosec // fixed testdata paths
	if err != nil {
		t.Fatalf("%v (run with HALVO_UPDATE_GOLDEN=1 and review)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the committed version (run with HALVO_UPDATE_GOLDEN=1 and review the diff)", path)
	}
}

// The reviewed goldens: the community Paper, Velocity and Vanilla eggs
// (AC-10, AC-41 imports them online).
var goldens = map[string]string{
	"paper":    "pelican-eggs-minecraft--java--paper--pterodactyl-egg-paper.json",
	"velocity": "pelican-eggs-minecraft--proxy--java--velocity--egg-pterodactyl-velocity.json",
	"vanilla":  "pelican-eggs-minecraft--java--vanilla--pterodactyl-egg-vanilla-minecraft.json",
}

// AC-10: every file's outcome equals the committed summary; ≥ 90 % import
// without error issues; Paper, Velocity and Vanilla import without errors
// and equal their goldens; the corpus composition of § Corpus holds.
// TASK-0567: the eggs that import cleanly, with warnings and not at all are
// counted per collection (corpus-counts.txt), and no collection may have
// more failures than maxFail.
// AC: SPEC-0002 AC-10
// Task: TASK-0567 AC-01
func TestCorpus(t *testing.T) {
	files := corpusFiles(t)
	var summary []summaryEntry
	clean := 0
	counts := map[string]int{}
	collections := map[string]corpusCount{}
	for _, f := range files {
		c := collections[collection(f)]
		res, err := tryImport(t, f)
		if err != nil {
			var se *importer.SourceError
			if !errors.As(err, &se) {
				t.Fatalf("%s: %v", f, err)
			}
			c.fail++
			collections[collection(f)] = c
			summary = append(summary, summaryEntry{File: f, Outcome: "rejected", Reason: se.Detail, Codes: []string{}})
			continue
		}
		e := summaryEntry{File: f, Format: res.Format, Encoding: res.Encoding, Outcome: "clean", Codes: []string{}}
		if res.ErrorCount > 0 {
			e.Outcome = "errors"
		} else {
			clean++
			// S3: an import without error issues passes the validator.
			if res.Definition == nil {
				t.Fatalf("%s: clean import without a definition", f)
			}
			if errs := format.Validate(*res.Definition); len(errs) > 0 {
				t.Errorf("%s: clean import fails validation: %v", f, errs)
			}
		}
		if res.Definition != nil && res.Definition.Shell() {
			e.Mode = format.StartupModeShell
		}
		seen := map[string]bool{}
		for _, i := range res.Issues {
			c := i.Severity + ":" + i.Code
			if !seen[c] {
				e.Codes = append(e.Codes, c)
			}
			seen[c] = true
		}
		sort.Strings(e.Codes)
		summary = append(summary, e)
		switch {
		case res.ErrorCount > 0:
			c.fail++
		case slices.ContainsFunc(e.Codes, func(c string) bool { return strings.HasPrefix(c, "warning:") }):
			c.warn++
		default:
			c.clean++
		}
		collections[collection(f)] = c
		key := res.Format
		if res.Format == importer.FormatPLCNv3 {
			key += "/" + res.Encoding
		}
		counts[key]++
	}
	b, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeOrCompare(t, "testdata/corpus-summary.json", append(b, '\n'))

	table := "# Eggs per collection that import without a warning, with warnings and not at\n" +
		"# all (TASK-0567). TestCorpus writes it; maxFail there limits the last column.\n" +
		"collection\tfiles\tclean\twarn\tfail\n"
	for _, name := range slices.Sorted(maps.Keys(collections)) {
		c := collections[name]
		table += fmt.Sprintf("%s\t%d\t%d\t%d\t%d\n", name, c.files(), c.clean, c.warn, c.fail)
		if limit, ok := maxFail[name]; !ok || c.fail > limit {
			t.Errorf("%s: %d eggs fail to import, want ≤ %d", name, c.fail, limit)
		}
	}
	t.Log("\n" + table)
	writeOrCompare(t, "testdata/corpus-counts.txt", []byte(table))
	if n := collections[steamCMD].files(); n < 238 {
		t.Errorf("the SteamCMD collection has %d eggs, want 238", n)
	}

	if len(files) < 40 {
		t.Errorf("corpus has %d eggs, want ≥ 40", len(files))
	}
	for k, min := range map[string]int{"PTDL_v1": 3, "PTDL_v2": 25, "PLCN_v1": 1, "PLCN_v2": 1, "PLCN_v3/json": 5, "PLCN_v3/yaml": 5} {
		if counts[k] < min {
			t.Errorf("corpus has %d %s eggs, want ≥ %d", counts[k], k, min)
		}
	}
	if pct := 100 * clean / len(files); pct < 90 {
		t.Errorf("%d of %d eggs (%d %%) import without errors, want ≥ 90 %%", clean, len(files), pct)
	}
	for _, kind := range []string{"paper", "velocity", "vanilla", "purpur", "fabric", "forge", "bungeecord", "bedrock"} {
		if !slices.ContainsFunc(files, func(f string) bool { return strings.Contains(strings.ToLower(f), kind) }) {
			t.Errorf("corpus lacks a %s egg", kind)
		}
	}
	for name, file := range goldens {
		res := importFile(t, file)
		if res.ErrorCount > 0 {
			t.Errorf("%s imports with %d errors", name, res.ErrorCount)
			continue
		}
		got, err := format.Canonical(*res.Definition)
		if err != nil {
			t.Fatal(err)
		}
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, got, "", "  "); err != nil {
			t.Fatal(err)
		}
		pretty.WriteByte('\n')
		writeOrCompare(t, "testdata/golden/"+name+".json", pretty.Bytes())
	}
}

// AC: SPEC-0002 AC-10
func TestLegacyPelicanCorpus(t *testing.T) {
	const prefix = "derived--pelican-eggs-minecraft--vanilla--plcn-"
	v1 := importFile(t, prefix+"v1.json")
	v2 := importFile(t, prefix+"v2.yaml")
	for _, res := range []importer.Result{v1, v2} {
		if res.ErrorCount != 0 || deref(res.SourceUUID) != "5da37ef6-58da-4169-90a6-e683e1721247" ||
			!slices.Equal(def(t, res).Tags, []string{"minecraft", "java"}) {
			t.Fatalf("legacy corpus metadata or definition: %+v\n%s", res, dump(res))
		}
	}
	a, err := format.Canonical(def(t, v1))
	if err != nil {
		t.Fatal(err)
	}
	b, err := format.Canonical(def(t, v2))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) || dump(v1) != dump(v2) {
		t.Error("PLCN_v1 JSON and PLCN_v2 YAML fixtures produce different definitions or issues")
	}
}

var (
	rowRe       = regexp.MustCompile("^\\| `([^`]+)` \\| (https://github\\.com/\\S+) \\| `([0-9a-f]{40})` \\| `([^`]+)`.*\\| (MIT|BSD-2-Clause|BSD-3-Clause|Apache-2\\.0|ISC|MPL-2\\.0) \\| (Copyright [^|]+) \\| `(LICENSES/[^`]+)` \\| (–|`LICENSES/[^`]+`) \\|$")
	allowedLics = []string{"MIT", "BSD-2-Clause", "BSD-3-Clause", "Apache-2.0", "ISC", "MPL-2.0"}
)

// AC-10, S4: every corpus file has a SOURCES.md row with repository,
// commit, path, an allowed license and a copyright line; the license text
// (and a listed NOTICE) exists and carries that copyright line; derived
// files name their original.
// AC: SPEC-0002 AC-10
func TestCorpusLicenses(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(corpusDir, "SOURCES.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string][]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		m := rowRe.FindStringSubmatch(line)
		if m == nil {
			t.Errorf("malformed SOURCES.md row: %s", line)
			continue
		}
		rows[m[1]] = m
	}
	for _, f := range corpusFiles(t) {
		m, ok := rows[f]
		if !ok {
			t.Errorf("%s has no SOURCES.md row", f)
			continue
		}
		if strings.Contains(m[2], "pelican-dev/panel") || strings.Contains(m[2], "pelican-dev/pelican") {
			t.Errorf("%s comes from the Pelican panel repository (AGENTS.md §5)", f)
		}
		if !slices.Contains(allowedLics, m[5]) {
			t.Errorf("%s: license %s is not allowed", f, m[5])
		}
		lic, err := os.ReadFile(filepath.Join(corpusDir, m[7]))
		if err != nil {
			t.Errorf("%s: license text %s missing", f, m[7])
			continue
		}
		if !strings.Contains(string(lic), strings.TrimSpace(m[6])) {
			t.Errorf("%s: the license text %s lacks the copyright line %q", f, m[7], m[6])
		}
		if strings.Contains(strings.ToUpper(string(lic)), "CC0") {
			t.Errorf("%s: CC0 is not allowed", f)
		}
		if m[8] != "–" {
			if _, err := os.Stat(filepath.Join(corpusDir, strings.Trim(m[8], "`"))); err != nil {
				t.Errorf("%s: NOTICE %s missing", f, m[8])
			}
		}
		if strings.HasPrefix(f, "derived--") && !strings.Contains(m[0], "derived") {
			t.Errorf("%s is derived but its row does not name its original", f)
		}
		delete(rows, f)
	}
	for f := range rows {
		t.Errorf("SOURCES.md lists %s, which is not in the corpus", f)
	}
}

// defaultPrefixes are the trusted prefixes of D46.
var defaultPrefixes = []string{
	"ghcr.io/pterodactyl/yolks:", "ghcr.io/pterodactyl/installers:",
	"ghcr.io/pterodactyl/games:", "ghcr.io/pterodactyl/steamcmd:",
	"ghcr.io/parkervcp/yolks:", "ghcr.io/parkervcp/installers:",
	"ghcr.io/parkervcp/games:", "ghcr.io/parkervcp/steamcmd:",
	"ghcr.io/ptero-eggs/yolks:", "ghcr.io/ptero-eggs/installers:",
	"ghcr.io/pelican-eggs/yolks:", "ghcr.io/pelican-eggs/installers:",
	"ghcr.io/pelican-eggs/games:", "ghcr.io/pelican-eggs/steamcmd:",
	"docker.io/library/eclipse-temurin:",
}

// normalize applies D46: registry lowercase, docker.io and library/
// explicit, the default port removed.
func normalize(ref string) string {
	name := ref
	if i := strings.IndexByte(name, '@'); i >= 0 {
		name = name[:i]
	}
	parts := strings.Split(name, "/")
	registry := "docker.io"
	if len(parts) > 1 && (strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost") {
		registry = strings.ToLower(parts[0])
		registry = strings.TrimSuffix(registry, ":443")
		parts = parts[1:]
	}
	if registry == "docker.io" && len(parts) == 1 {
		parts = append([]string{"library"}, parts...)
	}
	return registry + "/" + strings.Join(parts, "/")
}

func matchesDefault(ref string) bool {
	n := normalize(ref)
	repo := n
	if i := strings.LastIndexByte(n, ':'); i > strings.LastIndexByte(n, '/') {
		repo = n[:i]
	}
	for _, p := range defaultPrefixes {
		if strings.HasPrefix(repo+":", p) || strings.HasPrefix(repo+"/", p) {
			return true
		}
	}
	return false
}

// AC-10, D46: the list of every image reference of the corpus is committed;
// each matches the default prefixes or is a listed, reviewed exception.
// AC: SPEC-0002 AC-10
func TestCorpusImages(t *testing.T) {
	refs := map[string]bool{}
	for _, f := range corpusFiles(t) {
		res, err := tryImport(t, f)
		if err != nil || res.Definition == nil {
			continue // counted by TestCorpus
		}
		for _, im := range res.Definition.Images {
			refs[im.Ref] = true
		}
		if res.Definition.Install != nil {
			refs[res.Definition.Install.Image] = true
		}
	}
	var lines []string
	for r := range refs {
		status := "default-prefix"
		if !matchesDefault(r) {
			status = "exception"
		}
		lines = append(lines, fmt.Sprintf("%s\t%s", r, status))
	}
	sort.Strings(lines)
	header := "# Every image reference of the compatibility corpus (SPEC-0002 AC-10, D46).\n" +
		"# default-prefix: matches a default --allowed-image-prefix; exception: reviewed,\n" +
		"# not trusted by default (an operator adds a prefix or an exact image).\n"
	writeOrCompare(t, "testdata/corpus-images.txt", []byte(header+strings.Join(lines, "\n")+"\n"))
	if !matchesDefault("ghcr.io/pterodactyl/yolks:java_21") || matchesDefault("ghcr.io/pterodactyl/yolks-evil:x") || !matchesDefault("eclipse-temurin:8-jdk-jammy") ||
		!matchesDefault("ghcr.io/pelican-eggs/yolks@sha256:"+strings.Repeat("a", 64)) {
		t.Error("D46 matching is broken")
	}
}
