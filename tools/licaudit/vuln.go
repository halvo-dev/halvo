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
)

// The empty exception list is intentional. Until Jonas adds a signed entry,
// every reachable Go finding and every high/critical npm advisory blocks.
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
		if err := checkGoFindings(b); err != nil {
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

func checkGoFindings(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	configured := false
	for {
		var m struct {
			Config  json.RawMessage `json:"config"`
			Finding *struct {
				OSV   string `json:"osv"`
				Trace []struct {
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
