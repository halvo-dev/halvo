package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type quarantine struct {
	Kind         string `json:"kind"`
	File         string `json:"file"`
	Test         string `json:"test"`
	Reason       string `json:"reason"`
	Owner        string `json:"owner_task"`
	Date         string `json:"date"`
	Expires      string `json:"expires"`
	ApprovedBy   string `json:"approved_by"`
	FollowUpTask string `json:"follow_up_task"`
}

var securityComment = regexp.MustCompile(`(?i)\bS-[0-9]{2}\b|\bT-[A-Z]+[0-9]{2}\b|\bG[0-9]-GAP\b|\bSecurity\b`)

func loadQuarantine() ([]quarantine, error) {
	data, err := os.ReadFile("tools/ci/quarantine.json")
	if err != nil {
		return nil, err
	}
	var entries []quarantine
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if err := d.Decode(&entries); err != nil {
		return nil, err
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("quarantine must contain exactly one JSON array")
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if err := validateQuarantine(e); err != nil {
			return nil, err
		}
		key := e.Kind + ":" + e.File + ":" + e.Test
		if seen[key] {
			return nil, fmt.Errorf("duplicate quarantine: %s", key)
		}
		seen[key] = true
	}
	return entries, nil
}

func validateQuarantine(e quarantine) error {
	return validateQuarantineAt(e, time.Now())
}

func validateQuarantineAt(e quarantine, now time.Time) error {
	if e.ApprovedBy != "coordinator" || !regexp.MustCompile(`^TASK-[0-9]{4}$`).MatchString(e.FollowUpTask) {
		return fmt.Errorf("quarantine requires coordinator approval and follow-up task: %s", e.Test)
	}
	if e.Reason == "" || !regexp.MustCompile(`^TASK-[0-9]{4}$`).MatchString(e.Owner) {
		return fmt.Errorf("quarantine requires reason and owner task: %s", e.Test)
	}
	if _, err := time.Parse("2006-01-02", e.Date); err != nil {
		return fmt.Errorf("quarantine date: %w", err)
	}
	if _, err := time.Parse(time.DateOnly, e.Expires); err != nil {
		return fmt.Errorf("quarantine expiry: %w", err)
	}
	if e.Expires < e.Date {
		return fmt.Errorf("quarantine expiry precedes date: %s", e.Test)
	}
	// Expiry includes the entire named UTC day, regardless of runner timezone.
	if e.Expires < now.UTC().Format(time.DateOnly) {
		return fmt.Errorf("quarantine expired on %s: %s; resolve %s", e.Expires, e.Test, e.FollowUpTask)
	}
	if !filepath.IsLocal(e.File) || strings.Contains(e.File, "\\") || filepath.ToSlash(filepath.Clean(e.File)) != e.File {
		return fmt.Errorf("invalid quarantine file: %s", e.File)
	}
	// S-16 paths and attack/fuzz suites cannot be quarantined, even when a
	// manifest entry omits its security classification.
	largePayload := e.Kind == "go" && e.File == "internal/panel/servers/holds_test.go" && e.Test == "TestHelloLargePayload"
	for _, prefix := range []string{"internal/daemon/fs/", "internal/daemon/sftp/", "internal/daemon/archive/", "internal/daemon/egg/template/", "internal/daemon/runtime/", "internal/panel/httpapi/", "internal/panel/nodelink/", "internal/panel/auth/", "internal/panel/authz/", "internal/shared/tokens/", "internal/shared/safehttp/", "internal/shared/clientip/", "internal/shared/release/", "internal/daemon/selfupdate/", "internal/panel/platform/updates/", "deploy/install/", "tools/gen/", "gen/", "contracts/", "test/attack/"} {
		if strings.HasPrefix(e.File, prefix) {
			return fmt.Errorf("security test cannot be quarantined: %s", e.Test)
		}
	}
	if strings.HasPrefix(e.File, "internal/panel/servers/") && !largePayload {
		return fmt.Errorf("security package cannot be quarantined: %s", e.Test)
	}
	if strings.HasPrefix(e.Test, "TestAttack") || strings.HasPrefix(e.Test, "Fuzz") || strings.HasPrefix(e.Test, "Example") {
		return fmt.Errorf("security/corpus test cannot be quarantined: %s", e.Test)
	}
	switch e.Kind {
	case "go":
		f, err := parser.ParseFile(token.NewFileSet(), e.File, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		for _, group := range f.Comments {
			for _, c := range group.List {
				if strings.HasPrefix(c.Text, "//go:build") || strings.HasPrefix(c.Text, "// +build") {
					return fmt.Errorf("tagged test cannot be quarantined: %s", e.Test)
				}
			}
		}
		if !largePayload {
			if err := rejectSecurityPackage(filepath.Dir(e.File)); err != nil {
				return err
			}
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != e.Test {
				continue
			}
			// Check comments throughout the function, not only its doc block.
			start := fn.Pos()
			if fn.Doc != nil {
				start = fn.Doc.Pos()
			}
			for _, c := range f.Comments {
				if c.Pos() >= start && c.End() <= fn.End() && securityComment.MatchString(c.Text()) {
					return fmt.Errorf("security test cannot be quarantined: %s", e.Test)
				}
			}
			if !strings.HasPrefix(e.Test, "Test") {
				break
			}
			return nil
		}
	case "node":
		// Node quarantine is intentionally limited to the reviewed runner clock
		// timing harness; it cannot grow to product authentication/attack flows.
		if e.File != "test/e2e/harness/ci-runner.test.ts" || e.Test != "bounds attempts to three per rolling monotonic hour, including failed clock checks and starts" {
			return fmt.Errorf("node quarantine not approved: %s", e.Test)
		}
		data, err := os.ReadFile(e.File)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), `it("`+e.Test+`"`) {
			return nil
		}
	default:
		return fmt.Errorf("unknown quarantine kind: %s", e.Kind)
	}
	return fmt.Errorf("quarantine test not found: %s", e.Test)
}

// Whole-package comments matter: a test without a local marker may still
// implement a security assertion documented in a sibling file. Only the
// coordinator's split transport-success test is exempt from that package scan;
// its own function is still checked above.
func rejectSecurityPackage(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	files, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = files.Close() }()
	entries, err := files.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		data, err := root.ReadFile(entry.Name())
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), entry.Name(), data, parser.ParseComments)
		if err != nil {
			return err
		}
		for _, c := range file.Comments {
			if securityComment.MatchString(c.Text()) {
				return fmt.Errorf("security-marked file/package cannot be quarantined: %s", filepath.Join(dir, entry.Name()))
			}
		}
	}
	return nil
}

func skipPattern(entries []quarantine, kind string) string {
	var names []string
	for _, e := range entries {
		if e.Kind == kind {
			names = append(names, regexp.QuoteMeta(e.Test))
		}
	}
	slices.Sort(names)
	if len(names) == 0 {
		return "a^"
	}
	return "^(" + strings.Join(names, "|") + ")$"
}
