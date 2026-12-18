package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

const betaVersion = "1.0.0-beta.1"

// useVersion switches a ready fixture to version and writes its release
// notes; a beta's notes link the parity list (docs/release/beta.md).
func (f *fixture) useVersion(version string) {
	f.t.Helper()
	f.c.version = version
	notes := "# Halvo " + version + "\n\nFixture.\n\n## Security\n\nNo external review yet; waiver signed.\n"
	if strings.Contains(version, "-beta.") {
		notes += "\n## Known gaps\n\nSee the [parity list](../../parity/v1-parity-list.md).\n"
	}
	f.write("docs/release/notes/"+version+".md", notes)
}

func (f *fixture) addTask(id, status string, securityCritical bool) {
	f.t.Helper()
	f.write("tasks/"+id+"-fixture.md", fmt.Sprintf("---\nid: %s\ntitle: Fixture work %s\nstatus: %s\narea: panel/fixture\nspec: specs/SPEC-0001-fixture.md\nsecurity_critical: %t\nparity: []\n---\n", id, id, status, securityCritical))
}

func report(f *fixture) (int, string, []criterion) {
	rows := evaluate(f.c, f.run)
	var b bytes.Buffer
	code := printReport(&b, rows)
	return code, b.String(), rows
}

// Only stable, rc.N and beta.N versions have a profile; 1.0.0-beta and
// 1.0.0-beta.01 are refused by the version check (negative case 2).
//
// Task: TASK-0613 AC-01
func TestReleaseProfiles(t *testing.T) {
	for version, want := range map[string]string{
		"1.0.0": profileStable, "1.2.3": profileStable,
		"1.0.0-rc.1": profileRC, "1.0.0-rc.12": profileRC,
		"1.0.0-beta.1": profileBeta, "2.0.0-beta.10": profileBeta,
		"1.0.0-beta": "", "1.0.0-beta.01": "", "1.0.0-beta.0": "", "1.0.0-rc": "", "1.0.0-rc.0": "",
		"1.0.0-alpha.1": "", "1.0.0-beta.1.2": "", "1.0.0-Beta.1": "", "1.0.0-beta.x": "", "v1.0.0-beta.1": "",
	} {
		got, ok := releaseProfile(version)
		if got != want || ok != (want != "") {
			t.Errorf("releaseProfile(%q) = %q, %t; want %q", version, got, ok, want)
		}
	}
	for _, version := range []string{"1.0.0-beta", "1.0.0-beta.01", "1.0.0-alpha.1"} {
		var out bytes.Buffer
		if code := command([]string{"-version", version}, &out, &out); code != 2 || !strings.Contains(out.String(), "X.Y.Z-beta.N") {
			t.Fatalf("-version %s: exit %d, %s", version, code, out.String())
		}
	}
}

// The same fixed inputs with an open parity task: the beta profile passes
// and lists the known gap; an rc and a stable release fail criterion 1.
//
// Task: TASK-0613 AC-01
func TestBetaProfileReportsKnownGapsRCAndStableFail(t *testing.T) {
	for _, tc := range []struct {
		version string
		code    int
		want    string
	}{
		{betaVersion, 0, "PASS (1) Parity and done tasks\n  note: beta profile: 1 known gaps (not failing; list them in the release notes)\n  known gap: panel/fixture: TASK-0002 (ready): Fixture work TASK-0002\n"},
		{"1.0.0-rc.1", 1, "FAIL (1) Parity and done tasks\n  TASK-0002 is ready, requires done for claimed parity (D26)\n"},
		{"1.0.0", 1, "FAIL (1) Parity and done tasks\n  TASK-0002 is ready, requires done for claimed parity (D26)\n"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			f := newFixture(t)
			f.useVersion(tc.version)
			f.addTask("TASK-0002", "ready", false)
			code, out, _ := report(f)
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Fatalf("exit %d, want %d; report:\n%s", code, tc.code, out)
			}
			if tc.code == 1 && !strings.Contains(out, "Verdict: failing criteria: 1\n") {
				t.Fatalf("only criterion 1 may fail:\n%s", out)
			}
		})
	}
}

// RC-only rows stay skipped for a beta (as for an rc) and bind a stable
// release.
//
// Task: TASK-0613 AC-01
func TestBetaSkipsRCOnlyRows(t *testing.T) {
	for _, tc := range []struct {
		version string
		failing bool
	}{{betaVersion, false}, {"1.0.0-rc.1", false}, {"1.0.0", true}} {
		f := newFixture(t)
		f.useVersion(tc.version)
		f.replace("docs/release/jonas-release-checklist.md", "| RC-SOAK | item fixture | fixture evidence |\n", "")
		f.replace("docs/release/jonas-release-checklist.md", "| RC-RESULT | confirm fixture | fixture evidence | yes |", "| RC-RESULT | confirm fixture | fixture evidence | |")
		_, out, rows := report(f)
		if got := len(rows[8].problems) > 0; got != tc.failing {
			t.Fatalf("%s: criterion 9 failing = %t, want %t:\n%s", tc.version, got, tc.failing, out)
		}
	}
}

// Under the beta profile a security-critical task in review or in progress
// fails criterion 1; one that is not started is a known gap.
//
// Task: TASK-0613 AC-01
func TestBetaSecurityCriticalTasks(t *testing.T) {
	for _, tc := range []struct {
		status string
		fail   bool
	}{{"review", true}, {"in_progress", true}, {"ready", false}, {"open", false}, {"draft", false}} {
		t.Run(tc.status, func(t *testing.T) {
			f := newFixture(t)
			f.useVersion(betaVersion)
			f.addTask("TASK-0003", tc.status, true)
			_, out, rows := report(f)
			problems := strings.Join(rows[0].problems, "\n")
			if tc.fail {
				want := "TASK-0003 is " + tc.status + ": a security-critical task must be done, or not started, for a beta (D26)"
				if problems != want {
					t.Fatalf("criterion 1 = %q, want %q", problems, want)
				}
				return
			}
			if problems != "" || !strings.Contains(out, "known gap: panel/fixture: TASK-0003 ("+tc.status+"): Fixture work TASK-0003 [security-critical, not started]") {
				t.Fatalf("not-started security-critical task must be a gap:\n%s", out)
			}
		})
	}
	// A non-security task in review is a gap, not a failure.
	f := newFixture(t)
	f.useVersion(betaVersion)
	f.addTask("TASK-0004", "review", false)
	if _, out, rows := report(f); len(rows[0].problems) != 0 || !strings.Contains(out, "known gap: panel/fixture: TASK-0004 (review)") {
		t.Fatalf("review gap:\n%s", out)
	}
}

// The beta profile keeps the inventory integrity of criterion 1 and lists
// an uncovered row as a gap.
//
// Task: TASK-0613 AC-01
func TestBetaParityInventoryStillFails(t *testing.T) {
	f := newFixture(t)
	f.useVersion(betaVersion)
	f.write("docs/parity/v1-parity-list.md", "P-BASE-01\nP-BASE-02\n")
	if _, err := checkParityBeta(f.c.root); err == nil || !strings.Contains(err.Error(), "P-BASE-02: no coverage row") {
		t.Fatalf("missing coverage row: %v", err)
	}
	f = newFixture(t)
	f.replace("tasks/TASK-0001-fixture.md", "status: done", "status: canceled")
	if _, err := checkParityBeta(f.c.root); err == nil || !strings.Contains(err.Error(), "P-BASE-01: no implementing task found") {
		t.Fatalf("claim without a task: %v", err)
	}
	f = newFixture(t)
	f.write("specs/PARITY-COVERAGE.md", "| P-BASE-01 | Domain | claimed | SPEC-0001 |\n| P-BASE-01 | Domain | claimed | SPEC-0001 |\n")
	if _, err := checkParityBeta(f.c.root); err == nil || !strings.Contains(err.Error(), "duplicate coverage row") {
		t.Fatalf("duplicate row: %v", err)
	}
	f = newFixture(t)
	f.replace("specs/PARITY-COVERAGE.md", "claimed", "uncovered")
	notes, err := checkParityBeta(f.c.root)
	if err != nil || !strings.Contains(strings.Join(notes, "\n"), "known gap: parity coverage: P-BASE-01 (uncovered)") {
		t.Fatalf("uncovered row: %v %q", err, notes)
	}
}

// A beta's release notes must link the parity list; an rc's need not.
//
// Task: TASK-0613 AC-02
func TestBetaNotesNeedParityLink(t *testing.T) {
	f := newFixture(t)
	f.useVersion(betaVersion)
	f.replace("docs/release/notes/"+betaVersion+".md", "../../parity/v1-parity-list.md", "../../parity/")
	_, _, rows := report(f)
	if !strings.Contains(strings.Join(rows[8].problems, "\n"), "must link the parity list") {
		t.Fatalf("criterion 9: %v", rows[8].problems)
	}
	f = newFixture(t)
	if _, _, rows := report(f); len(rows[8].problems) != 0 {
		t.Fatalf("rc notes without the link: %v", rows[8].problems)
	}
}

// Every criterion other than 1 rejects its seeded failure under the beta
// profile exactly as for an rc.
//
// Task: TASK-0613 AC-01
func TestBetaSecurityCriteriaBindAsForRC(t *testing.T) {
	for _, tc := range failingCriteria() {
		if tc.id == 1 {
			continue
		}
		t.Run(fmt.Sprint(tc.id), func(t *testing.T) {
			f := newFixture(t)
			f.useVersion(betaVersion)
			tc.mutate(f)
			code, out, rows := report(f)
			if code != 1 || len(rows[tc.id-1].problems) == 0 {
				t.Fatalf("beta accepted a failing criterion %d:\n%s", tc.id, out)
			}
		})
	}
}

// Negative case 1: the beta profile still fails on a walk-through gap, a
// failing attack corpus, a missing or invalid signature and a secret in
// the artifacts.
//
// Task: TASK-0613 AC-01
func TestBetaNegativeCases(t *testing.T) {
	key := releasetest.NewKey(t)
	other := releasetest.NewKey(t)
	published := func(f *fixture, signer *releasetest.Key, dropSigs bool) {
		h := fakeHost{}
		h.publish(signer, release.ChannelBeta, fixedNow().Add(20*24*time.Hour))
		if dropSigs {
			delete(h, channelBaseURL+"beta.json.sigs")
		}
		f.c.fetch, f.c.keys = h.fetch, []release.PublicKey{key.PublicKey()}
	}
	for _, tc := range []struct {
		name   string
		id     int
		mutate func(*fixture)
		want   string
	}{
		{"walk-through gap", 2, func(f *fixture) { f.replace("docs/security/walkthrough/g1.md", "mitigated", "gap") }, "T-B01: gap or invalid status"},
		{"attack corpus fails", 3, func(f *fixture) { f.fail = "go run ./tools/attackcheck" }, "seeded failing gate"},
		{"beta index signatures missing", 9, func(f *fixture) { published(f, key, true) }, "cannot read the signatures of the published beta channel index"},
		{"beta index signed by another key", 9, func(f *fixture) { published(f, other, false) }, "published beta channel index:"},
		{"RELEASE-KEYS unsigned", 9, func(f *fixture) {
			f.replace("docs/release/jonas-release-checklist.md", "| RELEASE-KEYS | confirm fixture | fixture evidence | yes |", "| RELEASE-KEYS | confirm fixture | fixture evidence | |")
		}, "RELEASE-KEYS: awaiting Jonas"},
		{"secret in an artifact", 14, func(f *fixture) {
			f.write("dist/releases/"+betaVersion+"/halvo_"+betaVersion+"_linux_amd64.tar.gz", string(tarGz(t, "halvo/etc/key.pem", testPEMKey(t))))
		}, "halvo/etc/key.pem contains a PEM PRIVATE KEY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.useVersion(betaVersion)
			code, out, _ := report(f)
			if code != 0 {
				t.Fatalf("ready beta fixture exit %d:\n%s", code, out)
			}
			tc.mutate(f)
			code, out, rows := report(f)
			if code != 1 || !strings.Contains(strings.Join(rows[tc.id-1].problems, "\n"), tc.want) {
				t.Fatalf("criterion %d did not fail with %q:\n%s", tc.id, tc.want, out)
			}
		})
	}
}

// Review finding 1 (TASK-0613 fix round 1): criterion 1 reads task front
// matter with repocheck's grammar, so an inline comment or quotes cannot
// hide security_critical or the status, and the blocker also binds an
// active security-critical task that no claimed parity row links.
//
// Task: TASK-0613 AC-01
func TestBetaSecurityCriticalFrontMatterForms(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"commented security flag", "security_critical: true", "security_critical: true # contracts/"},
		{"quoted security flag", "security_critical: true", `security_critical: "true"`},
		{"quoted status", "status: review", `status: "review"`},
		{"commented status", "status: review", "status: review # waiting for CI"},
		{"single-quoted status", "status: review", "status: 'review'"},
		{"unlinked active task", "SPEC-0001-fixture.md", "SPEC-9999-fixture.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.useVersion(betaVersion)
			f.addTask("TASK-0003", "review", true)
			f.replace("tasks/TASK-0003-fixture.md", tc.from, tc.to)
			notes, err := checkParityBeta(f.c.root)
			if err == nil || !strings.Contains(err.Error(), "TASK-0003 is review: a security-critical task must be done") {
				t.Fatalf("criterion 1 = %v; notes %q", err, notes)
			}
		})
	}
}

// A task file whose front matter cannot be parsed, or that lacks id, status
// or a true/false security_critical, fails criterion 1 in every profile.
//
// Task: TASK-0613 AC-01
func TestUnparsableTaskFrontMatterFails(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{"no front matter", "# TASK-0009\n", "does not start with a front matter block"},
		{"unclosed", "---\nid: TASK-0009\nstatus: review\n", "is not closed"},
		{"duplicate key", "---\nid: TASK-0009\nstatus: done\nstatus: review\nsecurity_critical: true\n---\n", "duplicate key"},
		{"no status", "---\nid: TASK-0009\nsecurity_critical: true\n---\n", "no status"},
		{"no id", "---\nstatus: review\nsecurity_critical: true\n---\n", "no id"},
		{"flag missing", "---\nid: TASK-0009\nstatus: review\n---\n", "security_critical must be true or false"},
		{"flag not boolean", "---\nid: TASK-0009\nstatus: review\nsecurity_critical: yes\n---\n", "security_critical must be true or false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, version := range []string{betaVersion, "1.0.0-rc.1"} {
				f := newFixture(t)
				f.useVersion(version)
				f.write("tasks/TASK-0009-fixture.md", tc.text)
				_, _, rows := report(f)
				got := strings.Join(rows[0].problems, "\n")
				if !strings.Contains(got, "TASK-0009-fixture.md: task front matter cannot be parsed") || !strings.Contains(got, tc.want) {
					t.Fatalf("%s: criterion 1 = %q, want %q", version, got, tc.want)
				}
			}
		})
	}
}

// The copy of repocheck's front matter parser stays identical to the
// original, so criterion 1 and repocheck read task files the same way.
//
// Task: TASK-0613 AC-01
func TestTaskFrontMatterCopyMatchesRepocheck(t *testing.T) {
	body := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path) //nolint:gosec // test: the two parser files of this repository
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		i := strings.Index(text, "// frontMatter holds")
		if i < 0 {
			t.Fatalf("%s: parser not found", path)
		}
		return text[i:]
	}
	if body("taskfrontmatter.go") != body("../repocheck/frontmatter.go") {
		t.Fatal("tools/releasecheck/taskfrontmatter.go differs from tools/repocheck/frontmatter.go; copy the parser again")
	}
}

// Review finding 4: a mention, a link in an HTML comment or code, or an
// external URL is no link to the parity list; relative and repo-absolute
// Markdown links and reference links are.
//
// Task: TASK-0613 AC-02
func TestBetaNotesParityLinkForms(t *testing.T) {
	for _, tc := range []struct {
		text string
		ok   bool
	}{
		{"The parity list lives at docs/parity/v1-parity-list.md.", false},
		{"<!-- [parity](../../parity/v1-parity-list.md) -->", false},
		{"[parity](https://example.invalid/parity/v1-parity-list.md)", false},
		{"[parity](//example.invalid/docs/parity/v1-parity-list.md)", false},
		{"`[parity](../../parity/v1-parity-list.md)`", false},
		{"```\n[parity](../../parity/v1-parity-list.md)\n```", false},
		{"[parity](../parity/v1-parity-list.md)", false},
		{"[parity](../../parity/v1-parity-list.md)", true},
		{"[parity](../../parity/v1-parity-list.md#a-panel \"Parity\")", true},
		{"[parity](/docs/parity/v1-parity-list.md)", true},
		{"[parity][list]\n\n[list]: ../../parity/v1-parity-list.md", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			f := newFixture(t)
			f.useVersion(betaVersion)
			f.write("docs/release/notes/"+betaVersion+".md", "# Halvo "+betaVersion+"\n\n## Security\n\nSecurity fixture.\n\n## Known gaps\n\n"+tc.text+"\n")
			err := checkBetaNotes(f.c.root, betaVersion)
			if (err == nil) != tc.ok {
				t.Fatalf("checkBetaNotes = %v, want ok=%t", err, tc.ok)
			}
		})
	}
}
