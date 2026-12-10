package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/halvo/halvo/tools/internal/notes"
	"go.yaml.in/yaml/v4"
)

var (
	testName         = regexp.MustCompile(`^(?:Test|Fuzz)[A-Za-z0-9_]+$`)
	threatID         = regexp.MustCompile(`^T-[A-Z][0-9]{2}$`)
	testMention      = regexp.MustCompile(`\bTest[A-Za-z0-9_]+\b`)
	codeSpan         = regexp.MustCompile("`([^`]+)`")
	ownedRange       = regexp.MustCompile(`(T-[A-Z])([0-9]{2})(?:–T-[A-Z]([0-9]{2}))?`)
	jsLocation       = regexp.MustCompile(`\b(test/e2e/specs/[A-Za-z0-9_./-]+\.spec\.ts):([0-9]+)`)
	threatPriorities = map[string]bool{"h": true, "m": true, "l": true}
	walkStatuses     = map[string]bool{"mitigated": true, "accepted residual": true, "gap": true}
	jsDeclaration    = regexp.MustCompile("(?m)^[ \\t]*test\\(\\s*(\"(?:\\\\.|[^\"\\\\\\r\\n])*\"|'(?:\\\\.|[^'\\\\\\r\\n])*'|`[^`\\r\\n]*`)")
)

// cells ignores escaped pipes in Markdown code and content. Only a whole
// ID in the first cell defines a threat; all later citations are references.
func cells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") {
		return nil
	}
	line = strings.ReplaceAll(line, `\|`, "PIPE_ESCAPE")
	f := strings.Split(strings.Trim(line, "|"), "|")
	for i := range f {
		f[i] = strings.Trim(strings.ReplaceAll(strings.TrimSpace(f[i]), "PIPE_ESCAPE", "|"), "`*")
	}
	return f
}

func check(ctx context.Context, root, results string, release bool, list listTests) ([]string, error) {
	mapping, err := loadProofMapping(root)
	if err != nil {
		return nil, err
	}
	ts, err := loadTargets(root)
	if err != nil {
		return nil, err
	}
	var findings []string
	type listing struct {
		pkg string
		bc  buildContext
	}
	type listed struct {
		m   map[string]bool
		err error
	}
	cache := map[listing]listed{}
	cached := func(ctx context.Context, root, pkg string, bc buildContext) (map[string]bool, error) {
		if r, ok := cache[listing{pkg, bc}]; ok {
			return r.m, r.err
		}
		m, err := list(ctx, root, pkg, bc)
		cache[listing{pkg, bc}] = listed{m, err}
		return m, err
	}
	if err := validateTargets(ctx, root, ts, cached); err != nil {
		findings = append(findings, err.Error())
	}
	inAttack := map[target]bool{}
	for _, t := range ts {
		inAttack[t] = true
	}
	b, err := read(root, "docs/security/s-rules.md")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		f := cells(line)
		if len(f) == 0 || !strings.HasPrefix(f[0], "S-") {
			continue
		}
		if len(f) != 5 {
			findings = append(findings, "malformed S-rule row: "+line)
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(f[0], "S-"))
		if err != nil || n < 1 || n > 16 || f[0] != fmt.Sprintf("S-%02d", n) {
			findings = append(findings, "unknown S-rule: "+f[0])
			continue
		}
		seen[f[0]] = true
		if f[4] == "" {
			findings = append(findings, f[0]+": missing required evidence description")
		}
		switch f[1] {
		case "go", "fuzz":
			if !strings.HasPrefix(f[2], "./") || !testName.MatchString(f[3]) {
				findings = append(findings, f[0]+": invalid Go evidence")
				continue
			}
			m, err := cached(ctx, root, f[2], buildContext{})
			if err != nil {
				return nil, err
			}
			if !m[f[3]] {
				findings = append(findings, fmt.Sprintf("%s: %s %s missing from go test -list", f[0], f[2], f[3]))
			}
			if f[1] == "go" {
				if err := mapping.require(target{f[2], f[3]}); err != nil {
					findings = append(findings, f[0]+": "+err.Error())
				}
			}
			if f[1] == "fuzz" && (!strings.HasPrefix(f[3], "Fuzz") || !inAttack[target{f[2], f[3]}]) {
				findings = append(findings, f[0]+": fuzz evidence skipped by task attack: "+f[3])
			}
		case "static":
			data, err := read(root, f[2])
			if err != nil {
				findings = append(findings, f[0]+": missing static check: "+f[2])
				continue
			}
			var node yaml.Node
			if err := yaml.Load(data, &node); err != nil {
				return nil, err
			}
			if !yamlCommand(&node, f[3]) {
				findings = append(findings, f[0]+": static check is not wired: "+f[3])
			}
		case "file":
			if _, err := os.Stat(filepath.Join(root, f[2])); err != nil {
				findings = append(findings, f[0]+": missing evidence file: "+f[2])
			}
		default:
			findings = append(findings, f[0]+": unknown evidence kind: "+f[1])
		}
	}
	for i := 1; i <= 16; i++ {
		id := fmt.Sprintf("S-%02d", i)
		if !seen[id] {
			findings = append(findings, "missing S-rule: "+id)
		}
	}
	more, err := s16(root, inAttack)
	if err != nil {
		return nil, err
	}
	findings = append(findings, more...)
	more, err = threats(ctx, root, results, release, cached)
	if err != nil && !errors.Is(err, errNoNotes) {
		return nil, err
	}
	findings = append(findings, more...)
	sort.Strings(findings)
	return findings, err
}

// errNoNotes reports public mode: the internal notes (SPEC-0015's D25
// ownership table, the release evidence) are absent. check returns it with
// the findings of every other check.
var errNoNotes = errors.New("internal notes not present")

// readFile reads a resolved private path, which may lie outside root
// ($HALVO_INTERNAL_DIR); read keeps every other read inside root.
func readFile(root, rel string) ([]byte, error) {
	return os.ReadFile(filepath.Join(root, rel)) //nolint:gosec // a private path resolved by tools/internal/notes
}

func yamlCommand(n *yaml.Node, value string) bool {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value != "cmds" {
				continue
			}
			for _, command := range n.Content[i+1].Content {
				if command.Kind == yaml.ScalarNode && command.Value == value {
					return true
				}
				if command.Kind == yaml.MappingNode {
					for j := 0; j+1 < len(command.Content); j += 2 {
						if command.Content[j].Value == "cmd" && command.Content[j+1].Value == value {
							return true
						}
					}
				}
			}
		}
	}
	for _, child := range n.Content {
		if yamlCommand(child, value) {
			return true
		}
	}
	return false
}

func s16(root string, attack map[target]bool) ([]string, error) {
	b, err := read(root, "AGENTS.md")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "**Security-critical paths**") {
			for _, match := range codeSpan.FindAllStringSubmatch(line, -1) {
				p := strings.TrimSuffix(match[1], "/")
				if strings.HasPrefix(p, "internal/") || p == "tools/gen" {
					paths = append(paths, p)
				}
			}
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("AGENTS.md: missing S-16 source paths")
	}
	helpers, err := testOnlyHelpers(root)
	if err != nil {
		return nil, err
	}
	var findings []string
	for _, p := range paths {
		packages := map[string]bool{}
		err := filepath.WalkDir(filepath.Join(root, p), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
				rel, err := filepath.Rel(root, filepath.Dir(path))
				if err != nil {
					return err
				}
				packages["./"+filepath.ToSlash(rel)] = true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		for pkg := range packages {
			if helpers[pkg] {
				continue
			}
			found := false
			for t := range attack {
				if t.Package == pkg {
					found = true
				}
			}
			if !found {
				findings = append(findings, "S-16 package has no fuzz target in task attack: "+pkg)
			}
		}
	}
	// Generated code and contracts have no hand-written fuzzers: both
	// schema/catalog fuzzers in tools/gen are mandatory proxies (D5).
	for _, name := range []string{"FuzzCatalogs", "FuzzWSSchema"} {
		if !attack[target{"./tools/gen", name}] {
			findings = append(findings, "S-16 contracts/gen proxy missing: "+name)
		}
	}
	return findings, nil
}

func ownership(spec string) (map[string][]string, error) {
	owners := map[string][]string{}
	for _, line := range strings.Split(spec, "\n") {
		f := cells(line)
		if len(f) < 2 || f[0] != "D25" {
			continue
		}
		for _, part := range strings.Split(f[1], "• ") {
			m := codeSpan.FindStringSubmatch(part)
			if len(m) == 0 || !strings.HasSuffix(m[1], ".md") {
				continue
			}
			for _, r := range ownedRange.FindAllStringSubmatch(part, -1) {
				lo, _ := strconv.Atoi(r[2])
				hi := lo
				if r[3] != "" {
					hi, _ = strconv.Atoi(r[3])
				}
				if hi < lo {
					return nil, fmt.Errorf("D25 reversed range: %s", r[0])
				}
				for i := lo; i <= hi; i++ {
					id := fmt.Sprintf("%s%02d", r[1], i)
					owners[id] = append(owners[id], m[1])
				}
			}
		}
	}
	if len(owners) == 0 {
		return nil, fmt.Errorf("SPEC-0015 D25 ownership table is empty")
	}
	return owners, nil
}

func threats(ctx context.Context, root, results string, release bool, list listTests) ([]string, error) {
	spec, ok := notes.Resolve(root, "specs/SPEC-0015-hardening-release.md")
	if !ok {
		if notes.Public(root) {
			return nil, errNoNotes
		}
		return nil, fmt.Errorf("internal notes not present and no %s: attackcheck threat ownership (SPEC-0015 D25, D28) cannot run; clone halvo-internal into ./%s or set %s", notes.PublicMarker, notes.DefaultDir, notes.EnvDir)
	}
	b, err := readFile(root, spec)
	if err != nil {
		return nil, err
	}
	owners, err := ownership(string(b))
	if err != nil {
		return nil, err
	}
	waivers, err := d28Waivers(root)
	if err != nil {
		return nil, err
	}
	b, err = read(root, "docs/architecture/threat-model.md")
	if err != nil {
		return nil, err
	}
	priorities := map[string]string{}
	var findings []string
	for _, line := range strings.Split(string(b), "\n") {
		f := cells(line)
		if len(f) < 2 || !threatID.MatchString(f[0]) {
			continue
		}
		if _, ok := priorities[f[0]]; ok {
			findings = append(findings, "duplicate threat-model row: "+f[0])
		}
		priorities[f[0]] = f[len(f)-1]
		// SPEC-0015 D35 (TASK-0350): the structural check that replaced the
		// threat-row byte and hash pins. Every row has the seven columns of
		// § 4 with a countermeasure, a residual and a valid priority.
		if len(f) != 7 || f[4] == "" || f[5] == "" {
			findings = append(findings, f[0]+": threat-model row needs ID, STRIDE, threat, evidence, countermeasure, residual and priority")
		}
		if !threatPriorities[f[len(f)-1]] {
			findings = append(findings, fmt.Sprintf("%s: threat-model priority %q, want h, m or l", f[0], f[len(f)-1]))
		}
	}
	if len(priorities) == 0 {
		return nil, fmt.Errorf("threat model has no threat rows")
	}
	for id := range priorities {
		if len(owners[id]) != 1 {
			findings = append(findings, fmt.Sprintf("%s has %d D25 owners, want one", id, len(owners[id])))
		}
	}
	for id := range owners {
		if _, ok := priorities[id]; !ok {
			findings = append(findings, "unknown D25 threat: "+id)
		}
	}
	decls, declFiles, err := testDeclarations(root)
	if err != nil {
		return nil, err
	}
	passed, err := ciResults(ctx, root, results)
	if err != nil {
		return nil, err
	}
	mapping, err := loadProofMapping(root)
	if err != nil {
		return nil, err
	}
	walks, err := filepath.Glob(filepath.Join(root, "docs/security/walkthrough/*.md"))
	if err != nil {
		return nil, err
	}
	seen := map[string]int{}
	for _, path := range walks {
		b, err := read(filepath.Dir(path), filepath.Base(path))
		if err != nil {
			return nil, err
		}
		proofColumn, statusColumn := -1, -1
		for _, line := range strings.Split(string(b), "\n") {
			f := cells(line)
			if len(f) > 0 && f[0] == "ID" {
				proofColumn, statusColumn = -1, -1
				for i, header := range f {
					if strings.HasPrefix(header, "Proving test") {
						proofColumn = i
					}
					if header == "Status" {
						statusColumn = i
					}
				}
				continue
			}
			if len(f) == 0 || !threatID.MatchString(f[0]) {
				continue
			}
			id := f[0]
			seen[id]++
			if _, ok := priorities[id]; !ok {
				findings = append(findings, "unknown walk-through threat: "+id)
				continue
			}
			if len(owners[id]) != 1 || owners[id][0] != filepath.Base(path) {
				findings = append(findings, id+": wrong walk-through owner: "+filepath.Base(path))
			}
			// SPEC-0015 D3, D12, D35: every walk-through row carries a status;
			// a release candidate has no gap row left.
			if statusColumn < 0 || len(f) <= statusColumn || !walkStatuses[f[statusColumn]] {
				findings = append(findings, id+": walk-through row has no status (mitigated, accepted residual or gap)")
				continue
			}
			if release && f[statusColumn] == "gap" {
				findings = append(findings, id+": gap row blocks a release candidate (D12)")
			}
			if priorities[id] != "h" {
				continue
			}
			if proofColumn < 0 || statusColumn < 0 || len(f) <= proofColumn || len(f) <= statusColumn {
				findings = append(findings, id+": malformed priority-h walk-through row")
				continue
			}
			status := f[statusColumn]
			if status == "accepted residual" {
				if !waivers[id] {
					findings = append(findings, id+": D28 requires mitigated, found accepted residual ("+d28WaiverPrefix+id+" waiver missing or unsigned in Jonas's release checklist)")
				}
				continue
			}
			if status != "mitigated" {
				findings = append(findings, id+": D28 requires mitigated, found "+status)
				continue
			}
			proof := f[proofColumn]
			// jobs binds a proof listed only in CI builds to the jobs whose
			// build registers it; nil accepts any blocking job's result.
			type proving struct {
				target
				jobs map[string]bool
			}
			var proofs []proving
			var listErrors []string
			for _, location := range jsLocation.FindAllStringSubmatch(proof, -1) {
				data, err := read(root, location[1])
				if err != nil {
					continue
				}
				line, _ := strconv.Atoi(location[2])
				for _, match := range jsDeclaration.FindAllSubmatchIndex(data, -1) {
					if strings.Count(string(data[:match[0]]), "\n")+1 != line {
						continue
					}
					title, err := literalTitle(string(data[match[2]:match[3]]))
					if err == nil {
						proofs = append(proofs, proving{target: target{location[1] + ":" + strconv.Itoa(line), title}})
					}
				}
			}
			for _, name := range testMention.FindAllString(proof, -1) {
				for _, t := range decls[name] {
					if !strings.Contains(proof, strings.TrimPrefix(t.Package, "./")+"/") {
						continue
					}
					// A package the host cannot build (Linux-only) may still
					// be listed in a CI build below.
					m, err := list(ctx, root, t.Package, buildContext{})
					if err != nil {
						listErrors = append(listErrors, firstLine(err))
					} else if m[t.Name] {
						proofs = append(proofs, proving{target: t})
						continue
					}
					// D28 proof is a CI run: a test that builds only on the
					// Linux runners or with a job's tags counts through the
					// blocking runs whose every possible build registers it
					// (TASK-0474). A failed listing is reported with the row.
					jobs := map[string]bool{}
					for _, run := range mapping.ciRuns(t) {
						all := true
						for _, bc := range run.variants {
							m, err := list(ctx, root, t.Package, bc)
							if err != nil {
								listErrors = append(listErrors, firstLine(err))
							}
							if err != nil || !m[t.Name] {
								all = false
								break
							}
						}
						if all {
							jobs[run.job] = true
						}
					}
					if len(jobs) > 0 {
						proofs = append(proofs, proving{t, jobs})
					}
				}
			}
			if len(proofs) == 0 {
				finding := id + ": no executable proving test with a package path or E2E declaration location in the proof cell"
				if len(listErrors) > 0 {
					slices.Sort(listErrors)
					finding += " (listing failed: " + strings.Join(slices.Compact(listErrors), "; ") + ")"
				}
				findings = append(findings, finding)
				continue
			}
			mapped := false
			for _, p := range proofs {
				mapped = mapped || mapping.mapped(p.target)
			}
			if !mapped {
				findings = append(findings, id+": no blocking CI job runs proving test")
			}
			if release {
				ok := false
				var ambiguous []string
				for _, p := range proofs {
					// A result cannot be tied to one of several declarations
					// of the same package and name (TASK-0474).
					if files := declFiles[p.target]; len(files) > 1 {
						ambiguous = append(ambiguous, fmt.Sprintf("%s %s declared in %s", p.Package, p.Name, strings.Join(files, ", ")))
						continue
					}
					for job := range passed[p.target] {
						ok = ok || p.jobs == nil || p.jobs[job]
					}
				}
				if !ok {
					finding := id + ": no passing CI proving test for the candidate commit (D28; local/manual evidence does not count)"
					if len(ambiguous) > 0 {
						finding += " (ambiguous, not credited: " + strings.Join(ambiguous, "; ") + ")"
					}
					findings = append(findings, finding)
				}
			}
		}
	}
	for id := range priorities {
		if seen[id] != 1 {
			findings = append(findings, fmt.Sprintf("%s has %d walk-through rows, want one", id, seen[id]))
		}
	}
	return findings, nil
}

func firstLine(err error) string {
	line, _, _ := strings.Cut(strings.TrimSpace(err.Error()), "\n")
	return line
}

func literalTitle(literal string) (string, error) {
	if len(literal) < 2 {
		return "", fmt.Errorf("empty test title literal")
	}
	quote := literal[0]
	s := literal[1 : len(literal)-1]
	if quote == '`' {
		if strings.Contains(s, "${") {
			return "", fmt.Errorf("dynamic test title")
		}
		return s, nil
	}
	var result strings.Builder
	for s != "" {
		r, _, tail, err := strconv.UnquoteChar(s, quote)
		if err != nil {
			return "", err
		}
		result.WriteRune(r)
		s = tail
	}
	return result.String(), nil
}
