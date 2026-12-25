package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// These are contract checks in the Go job (D22), rather than references to
// node:test harness checks that run only in an E2E job.
//
// SPEC-0015 D35 (TASK-0350): they check the threat model structurally. A row
// a spec introduced must exist once with the spec's STRIDE class, a
// countermeasure, a residual and a valid priority, and it must have exactly
// one walk-through row with a status. They no longer compare row bytes or
// hash the earlier rows, so a later decision that amends a row's wording
// does not fail them; tools/attackcheck checks the whole model the same way.

// acTableCells splits one Markdown table row into its trimmed cells, with
// escaped pipes kept inside a cell.
func acTableCells(line string) []string {
	if !strings.HasPrefix(line, "|") || !strings.HasSuffix(strings.TrimSpace(line), "|") {
		return nil
	}
	line = strings.ReplaceAll(strings.TrimSpace(line), `\|`, "\x00")
	parts := strings.Split(line[1:len(line)-1], "|")
	for i, p := range parts {
		parts[i] = strings.ReplaceAll(strings.TrimSpace(p), "\x00", "|")
	}
	return parts
}

// acRows returns the table rows of text whose first cell is id.
func acRows(text, id string) [][]string {
	var out [][]string
	for line := range strings.SplitSeq(text, "\n") {
		if c := acTableCells(line); len(c) > 0 && c[0] == id {
			out = append(out, c)
		}
	}
	return out
}

var acWalkthroughStatuses = map[string]bool{"mitigated": true, "accepted residual": true, "gap": true}

// checkACThreatRows checks the rows a spec's § Threat model delta introduces.
func checkACThreatRows(t *testing.T, spec string, ids ...string) {
	t.Helper()
	text := contractText(t, "specs/"+spec)
	_, delta, ok := strings.Cut(text, "\n### Threat model delta")
	if !ok {
		t.Fatal("missing threat-model delta")
	}
	delta, _, _ = strings.Cut(delta, "\n## ")
	model := contractText(t, "docs/architecture/threat-model.md")
	walkthroughs, err := filepath.Glob("../../docs/security/walkthrough/*.md")
	if err != nil || len(walkthroughs) == 0 {
		t.Fatalf("walk-through files: %v", err)
	}
	for _, id := range ids {
		want := acRows(delta, id)
		if len(want) != 1 {
			t.Errorf("%s: %d rows in the spec's delta, want one", id, len(want))
			continue
		}
		got := acRows(model, id)
		if len(got) != 1 {
			t.Errorf("%s: %d rows in the threat model, want one", id, len(got))
			continue
		}
		row := got[0]
		if len(row) != 7 {
			t.Errorf("%s: %d cells in the threat model, want 7", id, len(row))
			continue
		}
		if len(want[0]) > 1 && row[1] != want[0][1] {
			t.Errorf("%s: STRIDE class %q, the spec's delta says %q", id, row[1], want[0][1])
		}
		if row[4] == "" || row[5] == "" {
			t.Errorf("%s: empty countermeasure or residual", id)
		}
		if !slices.Contains([]string{"h", "m", "l"}, row[6]) {
			t.Errorf("%s: priority %q, want h, m or l", id, row[6])
		}
		statuses := 0
		for _, path := range walkthroughs {
			header := []string(nil)
			for line := range strings.SplitSeq(contractText(t, "docs/security/walkthrough/"+filepath.Base(path)), "\n") {
				c := acTableCells(line)
				if len(c) > 0 && c[0] == "ID" {
					header = c
					continue
				}
				if len(c) == 0 || c[0] != id {
					continue
				}
				col := slices.Index(header, "Status")
				if col < 0 || col >= len(c) || !acWalkthroughStatuses[c[col]] {
					t.Errorf("%s: walk-through row in %s has no valid status", id, filepath.Base(path))
				}
				statuses++
			}
		}
		if statuses != 1 {
			t.Errorf("%s: %d walk-through rows, want one", id, statuses)
		}
	}
}

// AC: SPEC-0004 AC-46
func TestResourcesThreatModelDelta(t *testing.T) {
	checkACThreatRows(t, "SPEC-0004-resources-performance.md", "T-D08", "T-D09", "T-L06")
}

// AC: SPEC-0005 AC-41
func TestCoreOperationsThreatModelDelta(t *testing.T) {
	// SPEC-0005 also reassessed the T-C06 residual; the decision stays in
	// the spec and the row keeps a residual.
	if !regexp.MustCompile(`T-C06 residual becomes: "[^"]+"`).MatchString(contractText(t, "specs/SPEC-0005-core-operations.md")) {
		t.Fatal("missing T-C06 residual decision")
	}
	if rows := acRows(contractText(t, "docs/architecture/threat-model.md"), "T-C06"); len(rows) != 1 || len(rows[0]) != 7 || rows[0][5] == "" {
		t.Fatal("T-C06 missing, duplicated or without a residual")
	}
	checkACThreatRows(t, "SPEC-0005-core-operations.md", "T-B14", "T-B15", "T-C10")
}

// AC: SPEC-0006 AC-37
func TestBackupsThreatModelDelta(t *testing.T) {
	checkACThreatRows(t, "SPEC-0006-backups.md", "T-K06", "T-K07", "T-C11")
}

// AC: SPEC-0007 AC-18
func TestSchedulesThreatModelDelta(t *testing.T) {
	checkACThreatRows(t, "SPEC-0007-schedules-databases.md", "T-S01", "T-S02")
}

// AC: SPEC-0009 AC-17
func TestAccountThreatModelDelta(t *testing.T) {
	checkACThreatRows(t, "SPEC-0009-auth-account.md", "T-A01", "T-A02", "T-A03")
}

// AC: SPEC-0010 AC-08
func TestAdminThreatModelDelta(t *testing.T) {
	checkACThreatRows(t, "SPEC-0010-admin.md", "T-A04", "T-A05")
}

func acYAML(t *testing.T, path string, keys ...string) *yaml.Node {
	t.Helper()
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(contractText(t, path)), &document); err != nil {
		t.Fatal(err)
	}
	n := document.Content[0]
	for _, key := range keys {
		n = lookup(n, key)
		if n == nil {
			t.Fatalf("%s has no %s", path, strings.Join(keys, "."))
		}
	}
	return n
}

// AC: SPEC-0002 AC-44
// AC: SPEC-0004 AC-45
// AC: SPEC-0005 AC-40
func TestRootCIMatrixKeepsBothIsolationModes(t *testing.T) {
	job := acYAML(t, ".github/workflows/ci.yml", "jobs", "daemon-root")
	matrix := lookup(lookup(lookup(job, "strategy"), "matrix"), "include")
	if matrix != nil && matrix.Kind == yaml.ScalarNode && strings.Contains(matrix.Value, "needs.changes.outputs.root_matrix") {
		// TASK-0349: the CI planner supplies the legs; its first assignment
		// is the full matrix that non-draft runs use.
		_, rest, ok := strings.Cut(contractText(t, "tools/release/ci-plan.sh"), "\nroot_matrix='")
		full, _, ok2 := strings.Cut(rest, "'")
		if !ok || !ok2 {
			t.Fatal("ci-plan.sh has no full root_matrix")
		}
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(full), &doc); err != nil {
			t.Fatal(err)
		}
		matrix = doc.Content[0]
	}
	if matrix == nil || len(matrix.Content) != 2 {
		t.Fatal("root CI needs both userns/proxy combinations")
	}
	var pairs []string
	for _, leg := range matrix.Content {
		userns, proxy := lookup(leg, "userns"), lookup(leg, "userland_proxy")
		if userns == nil || proxy == nil {
			t.Fatal("missing isolation mode")
		}
		pairs = append(pairs, userns.Value+"/"+proxy.Value)
	}
	slices.Sort(pairs)
	if !slices.Equal(pairs, []string{"off/on", "on/off"}) {
		t.Fatalf("isolation matrix = %v", pairs)
	}
	steps := lookup(job, "steps")
	if steps == nil {
		t.Fatal("missing root steps")
	}
	testStep, filesystems := false, false
	for _, step := range steps.Content {
		run := lookup(step, "run")
		if run == nil {
			continue
		}
		if run.Value == "task test:daemon-root" {
			env := lookup(step, "env")
			if env != nil {
				value := lookup(env, "HALVO_EXPECT_USERLAND_PROXY")
				testStep = value != nil && value.Value == "${{ matrix.userland_proxy }}"
			}
		}
		filesystems = filesystems || (strings.Contains(run.Value, "e2fsprogs") && strings.Contains(run.Value, "xfsprogs"))
	}
	if !testStep || !filesystems {
		t.Fatal("root CI lost its effective-proxy assertion or filesystem requirements")
	}
}

// AC: SPEC-0006 AC-36
func TestBackupCIKeepsEveryResticEvidenceClass(t *testing.T) {
	// The external-state policy is emitted by the same builder as execution,
	// so moving instrumentation or shell flags does not lose evidence classes.
	cmd := exec.CommandContext(t.Context(), "go", "run", "./tools/ci/testselect", "wiring")
	cmd.Dir = "../.."
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		TaggedFlags []string `json:"tagged_flags"`
	}
	if err := json.Unmarshal(data, &policy); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(policy.TaggedFlags, "-count=1") {
		t.Fatal("external-state tagged suites must bypass the result cache")
	}
	// TASK-0626: the packages with halvo_restic files, not their whole trees.
	// TestResticJobsCoverTaggedPackages (tools/ci) keeps the lists complete.
	for job, suite := range map[string]struct {
		scope []string
		tags  string
		root  bool
	}{
		"restic-shared":      {[]string{"./internal/shared/restic"}, "halvo_restic", false},
		"restic-panel":       {[]string{"./internal/panel/backups"}, "halvo_restic", false},
		"restic-daemon-root": {[]string{"./internal/daemon/archive", "./internal/daemon/backup", "./internal/daemon/transfer"}, "halvo_root,halvo_restic", true},
	} {
		steps := acYAML(t, ".github/workflows/ci.yml", "jobs", job, "steps")
		fetched, tested := false, false
		for _, step := range steps.Content {
			if run := lookup(step, "run"); run != nil {
				words := strings.Fields(run.Value)
				if slices.Equal(words, []string{"go", "run", "./tools/binaries", "fetch"}) {
					fetched = true
				}
				if i := slices.Index(words, "--"); i < 0 || !slices.Equal(words[i+1:], suite.scope) {
					continue
				}
				if !fetched {
					t.Errorf("%s runs before verified binaries are fetched", job)
				}
				if !slices.Contains(words, "./tools/ci/testselect") || !slices.Contains(words, "go") {
					t.Errorf("%s does not use the Go execution planner", job)
				}
				tags := ""
				for i, word := range words {
					if word == "-tags" && i+1 < len(words) {
						tags = words[i+1]
					} else if strings.HasPrefix(word, "-tags=") {
						tags = strings.TrimPrefix(word, "-tags=")
					}
				}
				got, want := strings.Split(tags, ","), strings.Split(suite.tags, ",")
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("%s tags %v, want %v", job, got, want)
				}
				if slices.Contains(words, "sudo") != suite.root {
					t.Errorf("%s root execution changed", job)
				}
				tested = true
			}
		}
		if !fetched || !tested {
			t.Errorf("%s lost verified pins or its tagged suite", job)
		}
	}
	vars := acYAML(t, "Taskfile.yml", "tasks", "attack", "vars", "FUZZ_LOCATED")
	var targets []string
	for _, target := range vars.Content {
		targets = append(targets, target.Value)
	}
	for _, target := range []string{"FuzzRecoveryFile", "FuzzResticJSON", "FuzzExtractStream"} {
		if !slices.Contains(targets, target) {
			t.Errorf("attack omits %s", target)
		}
	}
	services := acYAML(t, "deploy/dev/backups.compose.yaml", "services")
	if services.Kind != yaml.MappingNode || len(services.Content) == 0 {
		t.Fatal("development backup gateways missing")
	}
}
