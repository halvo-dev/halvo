package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// ACID names one acceptance criterion: "SPEC-0005" and "AC-17".
type ACID struct {
	Spec string
	ID   string
}

func (a ACID) String() string { return a.Spec + " " + a.ID }

// ParseACID reads "SPEC-0005 AC-17".
func ParseACID(s string) (ACID, bool) {
	m := acIDRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return ACID{}, false
	}
	return ACID{Spec: m[1], ID: m[2]}, true
}

var acIDRe = regexp.MustCompile(`^(SPEC-\d{4}) (AC-\d+[a-z]?)$`)

// Part is one class of a (possibly combined) AC class, for example the
// "I" of "U+I, `halvo_root`", with the jobs whose results satisfy it
// (SPEC-0015 D22). Manual parts (M, D) have no jobs.
type Part struct {
	Base string
	// Job reports whether a passing test in the named CI job or D24
	// evidence kind satisfies this part. Nil for M and D.
	Job func(job string) bool
	// JobsText describes the accepted jobs for reports.
	JobsText string
}

// Manual reports whether only a manual entry satisfies the part.
func (p Part) Manual() bool { return p.Job == nil }

// AC is one acceptance criterion of a spec.
type AC struct {
	ID    ACID
	Class string // as written, e.g. "U+I, `halvo_root`"
	Parts []Part
	File  string // repo-relative spec path
	Line  int
}

// HasPart reports whether the AC has a part with the given base class.
func (a AC) HasPart(base string) bool {
	for _, p := range a.Parts {
		if p.Base == base {
			return true
		}
	}
	return false
}

// Job names of .github/workflows/ci.yml and e2e-eggs.yml, and D24 evidence
// kinds (<evidence dir>/<kind>/), per class (SPEC-0015 D22).
var (
	// "go" is the pre-split artifact name. Each producer now has its own ID.
	goJobs      = []string{"go", "go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-attack"}
	intJobs     = append(slices.Clone(goJobs), "restic-shared", "restic-panel", "dbhost")
	rootJobs    = []string{"daemon-root", "restic-daemon-root"}
	webJobs     = []string{"web"}
	onlineJobs  = []string{"e2e-eggs"}
	systemdJobs = []string{"systemd"}
	shellJobs   = []string{"install-scripts"}
	buildJobs   = []string{"release-build", "repro"}
	perfJobs    = []string{"perf-smoke"}
)

func oneOf(jobs []string) (func(string) bool, string) {
	set := map[string]bool{}
	for _, j := range jobs {
		set[j] = true
	}
	return func(j string) bool { return set[j] }, strings.Join(jobs, ", ")
}

// e2eJob is every e2e* job of ci.yml; the online suite (e2e-eggs.yml) only
// counts for `E, online`.
func e2eJob(j string) bool {
	return (j == "e2e" || strings.HasPrefix(j, "e2e-")) && j != "e2e-eggs"
}

func basePart(base string) (Part, bool) {
	var jobs []string
	switch base {
	case "U", "C", "F":
		jobs = goJobs
	case "I":
		jobs = intJobs
	case "I root":
		jobs = rootJobs
	case "W":
		jobs = webJobs
	case "E":
		return Part{Base: base, Job: e2eJob, JobsText: "e2e*"}, true
	case "S":
		jobs = shellJobs
	case "B":
		jobs = buildJobs
	case "P":
		jobs = perfJobs
	case "M", "D":
		return Part{Base: base}, true
	default:
		return Part{}, false
	}
	f, text := oneOf(jobs)
	return Part{Base: base, Job: f, JobsText: text}, true
}

var (
	taskAnnotationRe = regexp.MustCompile(`^TASK-\d{4}( and TASK-\d{4})*$`)
	cpuAnnotationRe  = regexp.MustCompile(`^≥ \d+ CPUs$`)
)

// ParseClass parses an AC class such as "U+I", "E, online" or
// "I root, ≥ 4 CPUs". An annotation after the comma selects the job of the
// part it names and never relaxes the class (D22); an unknown class or
// annotation is an error.
func ParseClass(raw string) ([]Part, error) {
	base, annotation, _ := strings.Cut(raw, ",")
	annotation = strings.Trim(strings.TrimSpace(annotation), "`")
	var parts []Part
	for _, b := range strings.Split(base, "+") {
		p, ok := basePart(strings.TrimSpace(b))
		if !ok {
			return nil, fmt.Errorf("unknown class %q", raw)
		}
		parts = append(parts, p)
	}
	if annotation == "" {
		if strings.Contains(raw, ",") {
			return nil, fmt.Errorf("empty annotation in class %q", raw)
		}
		return parts, nil
	}
	retarget := func(base string, jobs []string) error {
		for i := range parts {
			if parts[i].Base == base {
				parts[i].Job, parts[i].JobsText = oneOf(jobs)
				return nil
			}
		}
		return fmt.Errorf("annotation %q needs a %s part in class %q", annotation, base, raw)
	}
	var err error
	switch {
	case annotation == "online":
		err = retarget("E", onlineJobs)
	case annotation == "systemd container":
		err = retarget("I", systemdJobs)
	case annotation == "halvo_root":
		err = retarget("I", rootJobs)
	case taskAnnotationRe.MatchString(annotation), cpuAnnotationRe.MatchString(annotation):
		// Names the providing task or the hardware; the job is the class's.
	default:
		err = fmt.Errorf("unknown annotation %q in class %q", annotation, raw)
	}
	if err != nil {
		return nil, err
	}
	return parts, nil
}

var (
	specFileRe = regexp.MustCompile(`^(SPEC-\d{4})-.*\.md$`)
	// Every **AC-NN[a-z]? (class)** token, also several per paragraph (D22).
	acTokenRe = regexp.MustCompile(`\*\*(AC-\d+[a-z]?) \(([^)]*)\)\*\*`)
)

// LoadSpecs reads every SPEC-*.md of the specs directory and returns its ACs: every token
// inside the "## Acceptance criteria" section. Problems (unknown class,
// duplicate ID, a spec without the section) are returned separately.
func LoadSpecs(root, dir string) ([]AC, []string, error) {
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return nil, nil, fmt.Errorf("read specs: %w", err)
	}
	var acs []AC
	var problems []string
	for _, e := range entries {
		m := specFileRe.FindStringSubmatch(e.Name())
		if m == nil || e.IsDir() {
			continue
		}
		rel := filepath.ToSlash(filepath.Join(dir, e.Name()))
		data, err := os.ReadFile(filepath.Join(root, rel)) //nolint:gosec // a spec of the repository
		if err != nil {
			return nil, nil, fmt.Errorf("read spec: %w", err)
		}
		got, probs := parseSpec(m[1], rel, string(data))
		acs = append(acs, got...)
		problems = append(problems, probs...)
	}
	sort.SliceStable(acs, func(i, j int) bool { return acLess(acs[i].ID, acs[j].ID) })
	return acs, problems, nil
}

func parseSpec(spec, rel, text string) ([]AC, []string) {
	var acs []AC
	var problems []string
	seen := map[string]int{}
	in, found := false, false
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "## ") {
			in = strings.TrimSpace(line) == "## Acceptance criteria"
			found = found || in
			continue
		}
		if !in {
			continue
		}
		for _, m := range acTokenRe.FindAllStringSubmatch(line, -1) {
			id := ACID{Spec: spec, ID: m[1]}
			where := fmt.Sprintf("%s:%d", rel, i+1)
			if prev, dup := seen[m[1]]; dup {
				problems = append(problems, fmt.Sprintf("%s: duplicate %s (first at line %d)", where, id, prev))
				continue
			}
			seen[m[1]] = i + 1
			parts, err := ParseClass(m[2])
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %s: %v", where, id, err))
				continue
			}
			acs = append(acs, AC{ID: id, Class: m[2], Parts: parts, File: rel, Line: i + 1})
		}
	}
	if !found {
		problems = append(problems, fmt.Sprintf("%s: no \"## Acceptance criteria\" section", rel))
	}
	return acs, problems
}

// acLess orders by spec, then by AC number, then by suffix.
func acLess(a, b ACID) bool {
	if a.Spec != b.Spec {
		return a.Spec < b.Spec
	}
	na, sa := splitACNum(a.ID)
	nb, sb := splitACNum(b.ID)
	if na != nb {
		return na < nb
	}
	return sa < sb
}

func splitACNum(id string) (int, string) {
	n, i := 0, len("AC-")
	for ; i < len(id) && id[i] >= '0' && id[i] <= '9'; i++ {
		n = n*10 + int(id[i]-'0')
	}
	return n, id[i:]
}

// RunByCI reports whether a CI job runs a test file and records its results
// (SPEC-0015 D15: a test that no job runs does not count). Go tests always
// run in some Go job (build tags decide which; results mode checks the
// job). JS and bats tests run only where a Taskfile command runs them
// through `accheck run`: Vitest under web/app/src (web), the Playwright
// specs and harness tests under test/e2e (e2e*), the installer's bats tests
// (install-scripts). Everything else, e.g. the web/app/e2e mock specs, is
// run by no CI job.
func RunByCI(d *TestDecl) bool {
	switch d.Kind {
	case "go":
		return true
	case "js":
		return strings.HasPrefix(d.File, "web/app/src/") ||
			strings.HasPrefix(d.File, "test/e2e/specs/") ||
			strings.HasPrefix(d.File, "test/e2e/harness/")
	case "bats":
		return strings.HasPrefix(d.File, "deploy/install/test/")
	}
	return false
}
