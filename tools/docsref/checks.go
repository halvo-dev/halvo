package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

// guidePages are the pages of SPEC-0015 D7 (and the generated references);
// the index links every one.
var guidePages = []string{
	"install.md", "setup-wizard.md", "tls-and-domains.md", "nodes.md", "mounts-and-macvlan.md",
	"backups.md", "updates.md", "doctor.md", "uninstall.md", "troubleshooting.md", "security.md", "configuration.md",
	"reference/cli.md", "reference/config.md", "reference/errors.md",
}

// checkTopics: every D7 page exists and README.md links it.
func checkTopics(root string) ([]string, error) {
	fsys, closeRoot, err := repoFS(root)
	if err != nil {
		return nil, err
	}
	defer closeRoot()
	index, err := fs.ReadFile(fsys, OperatorDir+"/README.md")
	if err != nil {
		return []string{OperatorDir + "/README.md: missing"}, nil
	}
	var findings []string
	for _, page := range guidePages {
		if _, err := fs.Stat(fsys, OperatorDir+"/"+page); err != nil {
			findings = append(findings, OperatorDir+"/"+page+": missing (SPEC-0015 D7)")
		}
		if !strings.Contains(string(index), "]("+page) {
			findings = append(findings, OperatorDir+"/README.md: does not link "+page)
		}
	}
	return findings, nil
}

// literalPattern finds HALVO_*/HALVOD_* string literals by plain text,
// independently of the go/ast scan of the generator.
var literalPattern = regexp.MustCompile("[\"`](HALVOD?_[A-Z0-9]+(?:_[A-Z0-9]+)*)[\"`]")

// checkCoverage: every HALVO_*/HALVOD_* literal of the non-test code, the
// HALVOD_* form of every halvod flag and every problem code appear in the
// committed reference pages.
func checkCoverage(root string) ([]string, error) {
	fsys, closeRoot, err := repoFS(root)
	if err != nil {
		return nil, err
	}
	defer closeRoot()
	read := func(rel string) string {
		b, _ := fs.ReadFile(fsys, rel)
		return string(b)
	}
	cfg, errs := read(OperatorDir+"/reference/config.md"), read(OperatorDir+"/reference/errors.md")
	var findings []string
	for _, top := range sourceDirs {
		err := fs.WalkDir(fsys, top, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return fs.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			b, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			for _, m := range literalPattern.FindAllStringSubmatch(string(b), -1) {
				if !strings.Contains(cfg, "`"+m[1]+"`") {
					findings = append(findings, fmt.Sprintf("%s: %s is missing from %s/reference/config.md", p, m[1], OperatorDir))
				}
			}
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	s, err := loadSource(root)
	if err != nil {
		return nil, err
	}
	d, err := loadDaemonFlags(s)
	if err != nil {
		return nil, err
	}
	commands, err := s.stringSet(d.pkg, "knownKeys")
	if err != nil {
		return nil, err
	}
	noEnv, err := s.stringSet(d.pkg, "noEnv")
	if err != nil {
		return nil, err
	}
	for _, c := range commands {
		flags, err := d.flags(c, "")
		if err != nil {
			return nil, err
		}
		for _, f := range flags {
			key := daemonEnvKey(f.Name)
			if !slices.Contains(noEnv, f.Name) && !strings.Contains(cfg, "`"+key+"`") && !slices.Contains(findings, key) {
				findings = append(findings, fmt.Sprintf("%s (--%s of halvod %s) is missing from %s/reference/config.md", key, f.Name, c, OperatorDir))
			}
		}
	}
	cases, err := s.describeCases("gen/errors")
	if err != nil {
		return nil, err
	}
	for _, c := range cases {
		if !strings.Contains(errs, "| `"+c.Value+"` |") {
			findings = append(findings, fmt.Sprintf("problem code %s is missing from %s/reference/errors.md", c.Value, OperatorDir))
		}
	}
	return slices.Compact(findings), nil
}

// checkDrift: every committed reference page equals a fresh rendering.
func checkDrift(ctx context.Context, root string, render renderer) ([]string, error) {
	pages, err := render(ctx, root)
	if err != nil {
		return nil, err
	}
	fsys, closeRoot, err := repoFS(root)
	if err != nil {
		return nil, err
	}
	defer closeRoot()
	var findings []string
	for _, rel := range sortedKeys(pages) {
		b, err := fs.ReadFile(fsys, rel)
		switch {
		case err != nil:
			findings = append(findings, rel+": missing; generate it")
		case string(b) != pages[rel]:
			findings = append(findings, rel+": "+firstDifference(string(b), pages[rel]))
		}
	}
	return findings, nil
}

// firstDifference names the first line where the committed page differs.
func firstDifference(committed, fresh string) string {
	a, b := strings.Split(committed, "\n"), strings.Split(fresh, "\n")
	for i := range max(len(a), len(b)) {
		var x, y string
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return fmt.Sprintf("out of date at line %d (committed %q, generated %q)", i+1, clip(x), clip(y))
		}
	}
	return "out of date"
}

func clip(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}
