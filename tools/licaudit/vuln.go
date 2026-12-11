package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Every reachable Go finding and every high/critical npm advisory blocks.
// The only waiver is a signed row in the "Signed exceptions" table of
// docs/release/vuln-policy.md: it names one advisory, one module at one
// exact version, the scanned module directory and an expiry date, and it
// counts only with "yes", "Jonas" and a valid date (goExceptions).
func vuln(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("vuln", flag.ContinueOnError)
	root := f.String("root", ".", "repository or isolated vulnerable fixture module")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	policy, err := readFile("docs/release/vuln-policy.md")
	if err != nil {
		return err
	}
	if !strings.Contains(string(policy), "## Signed exceptions") {
		return fmt.Errorf("missing vulnerability policy")
	}
	exceptions, err := goExceptions(string(policy))
	if err != nil {
		return err
	}
	if *root != "." {
		// An isolated fixture scan never inherits the repository's waivers.
		exceptions = nil
	}
	today := time.Now().UTC().Format(time.DateOnly)
	for _, dir := range []string{*root, filepath.Join(*root, "tools/release")} {
		if dir != *root {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); os.IsNotExist(err) {
				continue
			}
		}
		// Exact tool version, callgraph mode; no environment option bypasses it.
		b, err := output(ctx, dir, "go", "run", "golang.org/x/vuln/cmd/govulncheck@v1.10.0", "-json", "-db", "https://vuln.go.dev", "./...")
		var exit *exec.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 3) {
			return err
		}
		scope := "."
		if dir != *root {
			scope = "tools/release"
		}
		if err := checkGoFindingsWith(b, scope, exceptions, today); err != nil {
			return err
		}
	}
	b, err := output(ctx, *root, "pnpm", "audit", "--prod", "--json")
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return err
	}
	if err := checkNPMFindings(b); err != nil {
		return err
	}
	fmt.Println("vuln: no reachable Go findings or high/critical production npm advisories")
	return nil
}

// goException waives one reachable advisory for one module version in one
// scanned module until Expires (inclusive, YYYY-MM-DD, UTC).
type goException struct {
	OSV, Module, Version, Scope, Expires string
}

// goExceptions reads the signed rows of the "Signed exceptions" table:
// | Advisory | Module | Version | Scanned module | Expires | Reason | Yes/no | Name | Date |
// A row counts only when Yes/no is "yes", Name is "Jonas" and Date and
// Expires are valid dates. Unsigned rows are ignored; malformed rows fail.
func goExceptions(policy string) ([]goException, error) {
	const header = "| Advisory | Module | Version | Scanned module | Expires | Reason | Yes/no | Name | Date |"
	lines := strings.Split(policy, "\n")
	heading := -1
	fenced := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") || strings.HasPrefix(strings.TrimSpace(line), "~~~") {
			fenced = !fenced
			continue
		}
		if !fenced && strings.TrimRight(line, " \t\r") == "## Signed exceptions" {
			if heading >= 0 {
				return nil, fmt.Errorf("vulnerability policy: duplicate exceptions heading")
			}
			heading = i
		}
	}
	if heading < 0 {
		return nil, fmt.Errorf("missing vulnerability policy")
	}
	// The table is the first table after the heading and before the next
	// heading; only its exact header counts, and it ends at the first line
	// that is not a table row. Pipe rows anywhere else never waive.
	i := heading + 1
	for i < len(lines) && !strings.HasPrefix(lines[i], "|") && !strings.HasPrefix(lines[i], "#") && !strings.HasPrefix(lines[i], "```") {
		i++
	}
	if i >= len(lines) || !strings.HasPrefix(lines[i], "|") {
		return nil, nil
	}
	if strings.TrimRight(lines[i], " \t\r") != header || i+1 >= len(lines) || strings.TrimRight(lines[i+1], " \t\r") != "|---|---|---|---|---|---|---|---|---|" {
		return nil, fmt.Errorf("vulnerability policy: the exceptions table must start with %q", header)
	}
	var out []goException
	for _, line := range lines[i+2:] {
		line = strings.TrimRight(line, " \t\r")
		if !strings.HasPrefix(line, "|") {
			break
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 9 {
			return nil, fmt.Errorf("malformed vulnerability exception row: %s", line)
		}
		for i := range cells {
			c := strings.TrimSpace(cells[i])
			if strings.Count(c, "`") == 2 && strings.HasPrefix(c, "`") && strings.HasSuffix(c, "`") {
				c = c[1 : len(c)-1]
			}
			cells[i] = c
		}
		for _, c := range []string{cells[0], cells[1], cells[2], cells[3], cells[4], cells[6], cells[7], cells[8]} {
			if strings.Contains(c, "`") {
				return nil, fmt.Errorf("malformed vulnerability exception row: %s", line)
			}
		}
		if cells[6] != "yes" || cells[7] != "Jonas" {
			continue
		}
		if _, err := time.Parse(time.DateOnly, cells[8]); err != nil {
			return nil, fmt.Errorf("vulnerability exception %s: invalid signature date", cells[0])
		}
		if _, err := time.Parse(time.DateOnly, cells[4]); err != nil {
			return nil, fmt.Errorf("vulnerability exception %s: invalid expiry", cells[0])
		}
		if cells[0] == "" || cells[1] == "" || cells[2] == "" || (cells[3] != "." && cells[3] != "tools/release") {
			return nil, fmt.Errorf("vulnerability exception %s: incomplete row", cells[0])
		}
		out = append(out, goException{OSV: cells[0], Module: cells[1], Version: cells[2], Scope: cells[3], Expires: cells[4]})
	}
	return out, nil
}

func checkGoFindings(b []byte) error {
	return checkGoFindingsWith(b, ".", nil, "")
}

func checkGoFindingsWith(b []byte, scope string, exceptions []goException, today string) error {
	d := json.NewDecoder(bytes.NewReader(b))
	configured := false
	for {
		var m struct {
			Config  json.RawMessage `json:"config"`
			Finding *struct {
				OSV   string `json:"osv"`
				Trace []struct {
					Module   string `json:"module"`
					Version  string `json:"version"`
					Function string `json:"function"`
				} `json:"trace"`
			} `json:"finding"`
		}
		if err := d.Decode(&m); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		if len(m.Config) > 0 {
			configured = true
		}
		if m.Finding != nil && (m.Finding.OSV == "" || len(m.Finding.Trace) == 0) {
			return fmt.Errorf("malformed govulncheck finding")
		}
		if m.Finding != nil && len(m.Finding.Trace) > 0 && m.Finding.Trace[0].Function != "" {
			if e, ok := waived(exceptions, scope, m.Finding.OSV, m.Finding.Trace[0].Module, m.Finding.Trace[0].Version, today); ok {
				fmt.Printf("Go advisory %s: reachable in %s, waived by Jonas's signed exception until %s\n", m.Finding.OSV, scope, e.Expires)
				continue
			}
			return fmt.Errorf("reachable vulnerability %s (Jonas's signed exception required)", m.Finding.OSV)
		}
		if m.Finding != nil {
			fmt.Printf("Go advisory %s: module/package finding, no reachable symbol reported\n", m.Finding.OSV)
		}
	}
	if !configured {
		return fmt.Errorf("empty govulncheck report")
	}
	return nil
}

func waived(exceptions []goException, scope, osv, module, version, today string) (goException, bool) {
	for _, e := range exceptions {
		if e.OSV == osv && e.Module == module && e.Version == version && e.Scope == scope && today != "" && today <= e.Expires {
			return e, true
		}
	}
	return goException{}, false
}

func checkNPMFindings(b []byte) error {
	var report struct {
		Error    json.RawMessage `json:"error"`
		Metadata *struct {
			Vulnerabilities map[string]int `json:"vulnerabilities"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(b, &report); err != nil {
		return err
	}
	if len(report.Error) > 0 || report.Metadata == nil || report.Metadata.Vulnerabilities == nil {
		return fmt.Errorf("incomplete npm audit report")
	}
	v := report.Metadata.Vulnerabilities
	for _, severity := range []string{"high", "critical"} {
		count, ok := v[severity]
		if !ok || count < 0 {
			return fmt.Errorf("incomplete npm audit severity %s", severity)
		}
	}
	if v["high"]+v["critical"] > 0 {
		return fmt.Errorf("production npm audit: %d high, %d critical (Jonas's signed exception required)", v["high"], v["critical"])
	}
	fmt.Printf("production npm audit: %d low, %d moderate, no high/critical findings\n", v["low"], v["moderate"])
	return nil
}
