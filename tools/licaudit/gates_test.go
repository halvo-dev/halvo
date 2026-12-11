package main

import (
	"context"
	"os"
	"strings"
	"testing"
)

// AC: SPEC-0015 AC-11
func TestSeededReleaseViolations(t *testing.T) {
	if _, err := moduleLicense("testdata/disallowed-module"); err == nil {
		t.Fatal("disallowed module grant accepted")
	}
	for _, gate := range []string{"audit", "sbom"} {
		t.Run(gate, func(t *testing.T) {
			err := run(context.Background(), []string{gate, "-root", "../..", "-inventory", "testdata/disallowed.json", "-out", t.TempDir() + "/sbom.json"})
			if err == nil || !strings.Contains(err.Error(), "GPL-2.0-only") {
				t.Fatalf("expected disallowed license, got %v", err)
			}
		})
	}
	t.Run("repro", func(t *testing.T) {
		err := run(context.Background(), []string{"repro", "-first", "testdata/nonrepro/first", "-second", "testdata/nonrepro/second"})
		if err == nil || !strings.Contains(err.Error(), "non-reproducible") {
			t.Fatalf("expected byte mismatch, got %v", err)
		}
	})
	for name, check := range map[string]func([]byte) error{"go-vuln": checkGoFindings, "npm-vuln": checkNPMFindings} {
		t.Run(name, func(t *testing.T) {
			b, err := readFile("testdata/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			if err := check(b); err == nil {
				t.Fatal("vulnerable fixture accepted")
			}
			for _, invalid := range []string{"", "{", "{}"} {
				if err := check([]byte(invalid)); err == nil {
					t.Errorf("incomplete scanner report %q accepted", invalid)
				}
			}
		})
	}
}

func TestSPDXPolicy(t *testing.T) {
	policy, err := os.ReadFile("../../docs/licenses.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		license, scope, name, version string
		ok                            bool
	}{
		{"MIT", "shipped", "example", "1", true},
		{"(MIT OR GPL-2.0-only)", "shipped", "example", "1", true},
		{"MIT AND GPL-2.0-only", "shipped", "example", "1", false},
		{"MIT OR (", "shipped", "example", "1", false},
		{"MIT WITH unknown", "shipped", "example", "1", false},
		{"NOASSERTION", "shipped", "example", "1", false},
		{"CC0-1.0", "shipped", "example", "1", false},
		{"CC0-1.0", "tooling", "example", "1", true},
		{"OFL-1.1", "shipped", "example", "1", false},
		{"OFL-1.1", "shipped", "@fontsource/fira-code", "5.3.0", true},
		{"Python-2.0", "tooling", "argparse", "2.0.1", true},
		{"Python-2.0", "tooling", "argparse", "2.0.2", false},
		{"LicenseRef-Graph-Only-No-Grant", "graph-only", "github.com/chzyer/logex", "v1.1.10", true},
		{"LicenseRef-Graph-Only-No-Grant", "tooling", "github.com/chzyer/logex", "v1.1.10", false},
		{"LicenseRef-Graph-Only-No-Grant", "shipped", "github.com/chzyer/logex", "v1.1.10", false},
		{"LicenseRef-Graph-Only-No-Grant", "graph-only", "github.com/chzyer/logex", "v1.1.11", false},
		{"LicenseRef-XZ-Public-Domain", "graph-only", "github.com/xi2/xz", "v0.0.0-20171230120015-48954b6210f8", true},
		{"LicenseRef-XZ-Public-Domain", "shipped", "github.com/xi2/xz", "v0.0.0-20171230120015-48954b6210f8", false},
	} {
		t.Run(tc.license+tc.name+tc.scope+tc.version, func(t *testing.T) {
			err := checkLicenses([]component{{tc.name, tc.version, tc.license, tc.scope}}, string(policy))
			if (err == nil) != tc.ok {
				t.Fatalf("allowed=%v, error=%v", tc.ok, err)
			}
		})
	}
}

func TestGateEnvironmentCannotSkipChecks(t *testing.T) {
	for key, value := range map[string]string{"GOFLAGS": "-tags=skip", "GOWORK": "/other/workspace", "GOVULNDB": "file:///empty-db", "GOOS": "windows"} {
		t.Setenv(key, value)
	}
	env := map[string]string{}
	for _, entry := range gateEnv() {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	if env["GOFLAGS"] != "-p=2" || env["GOWORK"] != "off" || env["GOVULNDB"] != "https://vuln.go.dev" || env["GOOS"] == "windows" {
		t.Fatal("caller settings were allowed to change the scanner environment")
	}
	if allowedCommand("go", []string{"run", "arbitrary/module@v1.0.0"}) || allowedCommand("go", []string{"mod", "download", "-json", "-skip@v1"}) || allowedCommand("sh", []string{"-c", "true"}) {
		t.Fatal("unapproved subprocess accepted")
	}
}

func TestScannerReports(t *testing.T) {
	if err := checkGoFindings([]byte("{\"config\":{}}\n{\"finding\":{\"osv\":\"unreachable\",\"trace\":[{\"module\":\"example\"}]}}")); err != nil {
		t.Fatal(err)
	}
	if err := checkNPMFindings([]byte(`{"metadata":{"vulnerabilities":{"high":0,"critical":0,"moderate":1}}}`)); err != nil {
		t.Fatal(err)
	}
	if err := compareTrees("testdata/nonrepro/first", "testdata/nonrepro/first"); err != nil {
		t.Fatal(err)
	}
	if err := compareTrees(t.TempDir(), t.TempDir()); err == nil {
		t.Fatal("empty build accepted")
	}
}

// AC: SPEC-0015 AC-11
func TestReleaseScannerReportsFailClosed(t *testing.T) {
	for _, report := range []string{
		`{"metadata":{"vulnerabilities":{}}}`,
		`{"metadata":{"vulnerabilities":{"high":-1,"critical":0}}}`,
		`{"error":{"code":"registry-unavailable"}}`,
	} {
		if err := checkNPMFindings([]byte(report)); err == nil {
			t.Errorf("invalid npm report accepted: %s", report)
		}
	}
	if err := checkGoFindings([]byte(`{"config":{}} {"finding":{}}`)); err == nil {
		t.Fatal("malformed Go finding accepted")
	}
	policy, err := os.ReadFile("../../docs/licenses.md")
	if err != nil {
		t.Fatal(err)
	}
	unsigned := strings.ReplaceAll(string(policy), "2026-11-27 by the coordinator on Jonas's behalf (TASK-0165)", "unapproved")
	if err := checkLicenses([]component{{"github.com/chzyer/logex", "v1.1.10", "LicenseRef-Graph-Only-No-Grant", "graph-only"}}, unsigned); err == nil {
		t.Fatal("graph-only exception without its approved policy row accepted")
	}
}

func TestProductionLicenseCoverageCannotBeFiltered(t *testing.T) {
	if workspacePackage("@halvo/untrusted-registry-package") {
		t.Fatal("unknown scoped registry package exempted from the license audit")
	}
	deps := map[string]string{"react": "19.3.1", "openapi-fetch": "0.17.0", "@halvo/api-client": "workspace:*"}
	items := []component{{"react", "19.3.1", "MIT", "shipped"}, {"openapi-fetch", "0.17.0", "MIT", "shipped"}}
	if err := checkProductionCoverage(items, deps); err != nil {
		t.Fatal(err)
	}
	for _, missing := range [][]component{nil, items[:1], {{"react", "19.3.0", "MIT", "shipped"}, {"openapi-fetch", "0.17.0", "MIT", "shipped"}}} {
		if err := checkProductionCoverage(missing, deps); err == nil {
			t.Fatal("empty, filtered or wrong-version npm report accepted")
		}
	}
}

// A reachable Go finding is waived only by a signed, unexpired row that
// names the same advisory, module, exact version and scanned module.
func TestGoVulnExceptions(t *testing.T) {
	const finding = "{\"config\":{}}\n{\"finding\":{\"osv\":\"GO-2026-7043\",\"trace\":[{\"module\":\"github.com/blakesmith/ar\",\"version\":\"v0.0.0-20190502131153-809d4375e1fb\",\"package\":\"github.com/blakesmith/ar\",\"function\":\"NewWriter\"}]}}"
	const head = "## Signed exceptions\n\n| Advisory | Module | Version | Scanned module | Expires | Reason | Yes/no | Name | Date |\n|---|---|---|---|---|---|---|---|---|\n"
	row := func(osv, module, version, scope, expires, yes, name, date string) string {
		return head + "| " + osv + " | `" + module + "` | `" + version + "` | `" + scope + "` | " + expires + " | reason | " + yes + " | " + name + " | " + date + " |\n"
	}
	const (
		osv = "GO-2026-7043"
		mod = "github.com/blakesmith/ar"
		ver = "v0.0.0-20190502131153-809d4375e1fb"
	)
	for _, tc := range []struct {
		name, policy, scope, today string
		waived                     bool
	}{
		{"signed", row(osv, mod, ver, "tools/release", "2027-01-31", "yes", "Jonas", "2026-12-11"), "tools/release", "2026-12-11", true},
		{"last day", row(osv, mod, ver, "tools/release", "2026-12-11", "yes", "Jonas", "2026-12-11"), "tools/release", "2026-12-11", true},
		{"expired", row(osv, mod, ver, "tools/release", "2026-12-10", "yes", "Jonas", "2026-12-01"), "tools/release", "2026-12-11", false},
		{"unsigned", row(osv, mod, ver, "tools/release", "2027-01-31", "", "", ""), "tools/release", "2026-12-11", false},
		{"declined", row(osv, mod, ver, "tools/release", "2027-01-31", "no", "Jonas", "2026-12-11"), "tools/release", "2026-12-11", false},
		{"other signer", row(osv, mod, ver, "tools/release", "2027-01-31", "yes", "Claude", "2026-12-11"), "tools/release", "2026-12-11", false},
		{"other advisory", row("GO-2026-6905", mod, ver, "tools/release", "2027-01-31", "yes", "Jonas", "2026-12-11"), "tools/release", "2026-12-11", false},
		{"other version", row(osv, mod, "v0.0.0-20200101000000-000000000000", "tools/release", "2027-01-31", "yes", "Jonas", "2026-12-11"), "tools/release", "2026-12-11", false},
		{"other module scanned", row(osv, mod, ver, "tools/release", "2027-01-31", "yes", "Jonas", "2026-12-11"), ".", "2026-12-11", false},
		{"no table", "## Signed exceptions\n\nnone\n", "tools/release", "2026-12-11", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exc, err := goExceptions(tc.policy)
			if err != nil {
				t.Fatal(err)
			}
			err = checkGoFindingsWith([]byte(finding), tc.scope, exc, tc.today)
			if tc.waived && err != nil {
				t.Fatalf("signed exception not applied: %v", err)
			}
			if !tc.waived && err == nil {
				t.Fatal("finding waived without a matching signed exception")
			}
		})
	}
	for _, bad := range []string{
		row(osv, mod, ver, "tools/release", "soon", "yes", "Jonas", "2026-12-11"),
		row(osv, mod, ver, "tools/release", "2027-01-31", "yes", "Jonas", "11.12.2026"),
		row(osv, mod, ver, "web", "2027-01-31", "yes", "Jonas", "2026-12-11"),
		head + "| GO-2026-7043 | yes | Jonas |\n",
	} {
		if _, err := goExceptions(bad); err == nil {
			t.Errorf("malformed signed row accepted:\n%s", bad)
		}
	}
}
