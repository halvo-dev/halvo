package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/halvo/halvo/tools/internal/notes"
)

// The public check (TASK-0324 AC-04): once the repository is split, every
// file outside the private list is published. No such file may link to a
// private path (a Markdown link, or a path reference in Markdown prose or in
// a code comment) or name an internal host. Functional references in code
// (a tool that resolves a private path through tools/internal/notes) are not
// comments and are not reported.
//
// TASK-0707 AC-01: no public file sends anyone to the repository under the
// owner of the Go module path either. The project lives at
// github.com/halvo-dev/halvo; the module path is only a name, and its web
// address answers 404.

// privatePathsFile is the one list of private paths; scripts/split/export.sh
// reads the same file.
const privatePathsFile = "scripts/split/private-paths.txt"

// publicOverlay holds the slim public replacements of private files (the
// public AGENTS.md): a reference to such a path stays valid after the split.
const publicOverlay = "scripts/split/public"

// internalHostsFile lists the internal hosts, addresses and paths. It is a
// private file, so the public tree does not name them: it is read at the
// root or under the internal notes, and the host check is skipped without
// it.
const internalHostsFile = "scripts/split/internal-hosts.txt"

// hostRule is one literal of the host list. A Markdown-only literal is a
// host name in prose but an ordinary test identifier in code ("halvo-test":
// a user agent, a PostgreSQL password; coordinator decision, 2026-12-01), so
// it must stand alone as a word.
type hostRule struct {
	literal  string
	markdown bool
	word     *regexp.Regexp
}

func loadHosts(root string) ([]hostRule, bool, error) {
	p, ok := notes.Resolve(root, internalHostsFile)
	if !ok {
		return nil, false, nil
	}
	data, err := os.ReadFile(filepath.Join(root, p)) //nolint:gosec // the private host list, resolved by tools/internal/notes
	if err != nil {
		return nil, false, err
	}
	var rules []hostRule
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := hostRule{literal: line}
		if rest, ok := strings.CutPrefix(line, "md:"); ok {
			r = hostRule{literal: rest, markdown: true, word: regexp.MustCompile(`(^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(rest) + `([^A-Za-z0-9_-]|$)`)}
		}
		rules = append(rules, r)
	}
	return rules, true, nil
}

// match reports whether line names the rule's literal, also in its
// regular-expression spelling ("45\\.93..." in a test pattern).
func (r hostRule) match(line string, md bool) bool {
	if r.markdown {
		return md && r.word.MatchString(line)
	}
	return strings.Contains(line, r.literal) || strings.Contains(line, regexp.QuoteMeta(r.literal))
}

var (
	mdLink    = regexp.MustCompile(`\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	mdRefLink = regexp.MustCompile(`^\s*\[[^\]]+\]:\s*<?(\S+?)>?(?:\s|$)`)
	pathToken = regexp.MustCompile(`[A-Za-z0-9_./*-]+`)
	urlScheme = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

// wrongOwner finds an address of the project under the owner of the module
// path: a web, raw or API address, a clone address, a page of the repository
// without a scheme, and a user agent. The bare module path and its packages
// ("<module>/internal/panel") pass.
var wrongOwner = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(?:https?|ssh|git)://(?:[^/\s"'@]+@)?(?:www\.)?github\.com/halvo(?:/[\w./#?=-]*|\b(?:$|[^\w-]))`),
	regexp.MustCompile(`(?i)\bgit@github\.com:halvo/[\w./-]*`),
	regexp.MustCompile(`(?i)\b(?:raw\.githubusercontent\.com|(?:api|uploads)\.github\.com/repos|codeload\.github\.com)/halvo/[\w./-]*`),
	regexp.MustCompile(`(?i)\bgithub\.com/halvo/halvo/(?:actions|blob|commit|compare|discussions|issues|pull|pulls|raw|releases|security|tree|wiki)\b[\w./#-]*`),
	regexp.MustCompile(`(?i)\buser-agent\b.*\bgithub\.com/halvo/[\w./-]*`),
}

// wrongAddress returns the first address of line that names the wrong owner,
// or "".
func wrongAddress(line string) string {
	// Most lines name no such host; the expressions are slow on all of them.
	if !strings.Contains(strings.ToLower(line), "github") {
		return ""
	}
	for _, re := range wrongOwner {
		if m := re.FindString(line); m != "" {
			return m
		}
	}
	return ""
}

// privateList is the parsed private path list: directories end in "/".
type privateList []string

func loadPrivateList(file string) (privateList, error) {
	data, err := os.ReadFile(file) //nolint:gosec // the repository's own list, named by flag
	if err != nil {
		return nil, err
	}
	var list privateList
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "/") || strings.Contains(line, "..") || strings.ContainsAny(line, "*?[\\ ") {
			return nil, fmt.Errorf("%s: %q must be a plain repository-relative path", file, line)
		}
		list = append(list, line)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("%s: no private paths", file)
	}
	return list, nil
}

// match returns the private entry that p (slash-separated, repository
// relative) falls under, or "".
func (l privateList) match(p string) string {
	p = strings.TrimPrefix(path.Clean(p), "./")
	for _, e := range l {
		if strings.HasSuffix(e, "/") {
			d := strings.TrimSuffix(e, "/")
			if p == d || strings.HasPrefix(p, e) {
				return e
			}
			continue
		}
		if p == e {
			return e
		}
	}
	return ""
}

// publicChecker holds the state of one public check.
type publicChecker struct {
	root     string
	private  privateList
	listFile string
	hosts    []hostRule
	overlay  map[string]bool // files of publicOverlay, by their public path
	files    map[string]bool // public files, slash-separated
	dirs     map[string]bool // their parent directories
}

func checkPublic(root string, args []string, stdout io.Writer) ([]string, error) {
	f := flag.NewFlagSet("public", flag.ContinueOnError)
	list := f.String("private", privatePathsFile, "file with the private paths, one per line")
	requireHosts := f.Bool("require-hosts", false, "fail instead of skipping the host check when the private host list is missing (export verification)")
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if f.NArg() != 0 {
		return nil, fmt.Errorf("public: unexpected argument %q", f.Arg(0))
	}
	private, err := loadPrivateList(filepath.Join(root, *list))
	if err != nil {
		return nil, err
	}
	hosts, ok, err := loadHosts(root)
	if err != nil {
		return nil, err
	}
	switch {
	case !ok && *requireHosts:
		return nil, fmt.Errorf("public: -require-hosts: %s not found at the root or under the internal notes ($%s)", internalHostsFile, notes.EnvDir)
	case !ok:
		notes.Skipped(stdout, "repocheck public host check")
	}
	all, err := listFiles(root)
	if err != nil {
		return nil, err
	}
	c := &publicChecker{root: root, private: private, listFile: filepath.ToSlash(*list), hosts: hosts, overlay: map[string]bool{}, files: map[string]bool{}, dirs: map[string]bool{}}
	for _, p := range all {
		if rel, ok := strings.CutPrefix(p, publicOverlay+"/"); ok {
			c.overlay[rel] = true
		}
	}
	for _, p := range all {
		if private.match(p) != "" {
			continue
		}
		c.files[p] = true
		for d := path.Dir(p); d != "." && !c.dirs[d]; d = path.Dir(d) {
			c.dirs[d] = true
		}
	}
	var problems []string
	for _, p := range sortedKeys(c.files) {
		if p == c.listFile {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p))) //nolint:gosec // a listed repository file
		if err != nil {
			if os.IsNotExist(err) {
				continue // deleted in the worktree
			}
			return nil, err
		}
		if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			continue // binary
		}
		problems = append(problems, c.checkFile(p, string(data))...)
	}
	return problems, nil
}

// listFiles returns the tracked and untracked, not ignored files below root.
// Outside a Git work tree it walks the directory instead.
func listFiles(root string) ([]string, error) {
	cmd := exec.CommandContext(context.Background(), "git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard") //nolint:gosec // fixed git verbs; root is the repository directory
	if out, err := cmd.Output(); err == nil {
		var files []string
		seen := map[string]bool{}
		for _, f := range strings.Split(string(out), "\x00") {
			if f != "" && !seen[f] {
				seen[f] = true
				files = append(files, f)
			}
		}
		return files, nil
	}
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (name == ".git" || name == "node_modules" || name == notes.DefaultDir) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	return files, err
}

func (c *publicChecker) checkFile(file, text string) []string {
	var problems []string
	md := strings.HasSuffix(strings.ToLower(file), ".md")
	testdata := strings.HasPrefix(file, "testdata/") || strings.Contains(file, "/testdata/")
	for i, line := range strings.Split(text, "\n") {
		where := fmt.Sprintf("%s:%d", file, i+1)
		for _, h := range c.hosts {
			if h.match(line, md) {
				problems = append(problems, fmt.Sprintf("%s: internal host or path %q in a public file", where, h.literal))
			}
		}
		// Before the fixtures are left out: the test catalog holds copies of
		// the eggs the panel ships.
		if a := wrongAddress(line); a != "" {
			problems = append(problems, fmt.Sprintf("%s: %q is not the repository; the address is https://github.com/halvo-dev/halvo (only the Go module path keeps the old owner)", where, a))
		}
		// Fixtures imitate the private layout on purpose.
		if testdata {
			continue
		}
		if md {
			for _, target := range markdownTargets(line) {
				if e := c.linkTarget(file, target); e != "" {
					problems = append(problems, fmt.Sprintf("%s: link to private path %s (%s)", where, target, e))
				}
			}
			problems = append(problems, c.bareRefs(where, file, line)...)
			continue
		}
		if comment, ok := commentText(line); ok {
			problems = append(problems, c.bareRefs(where, file, comment)...)
		}
	}
	return problems
}

func markdownTargets(line string) []string {
	var out []string
	for _, m := range mdLink.FindAllStringSubmatch(line, -1) {
		out = append(out, m[1])
	}
	if m := mdRefLink.FindStringSubmatch(line); m != nil {
		out = append(out, m[1])
	}
	return out
}

// linkTarget returns the private entry a Markdown link target resolves to.
func (c *publicChecker) linkTarget(file, target string) string {
	if urlScheme.MatchString(target) || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "//") {
		return ""
	}
	if i := strings.IndexAny(target, "#?"); i >= 0 {
		target = target[:i]
	}
	if target == "" {
		return ""
	}
	var p string
	if strings.HasPrefix(target, "/") {
		p = path.Clean(strings.TrimPrefix(target, "/"))
	} else {
		p = path.Join(path.Dir(file), target)
	}
	return c.privateRef(p)
}

// privateRef returns the private entry p falls under, unless the public
// overlay replaces p.
func (c *publicChecker) privateRef(p string) string {
	e := c.private.match(p)
	if e == "" {
		return ""
	}
	if c.overlay[path.Clean(p)] {
		return ""
	}
	return e
}

// bareRefs reports path tokens in prose that name a private path.
func (c *publicChecker) bareRefs(where, file, text string) []string {
	var problems []string
	for _, loc := range pathToken.FindAllStringIndex(text, -1) {
		tok := text[loc[0]:loc[1]]
		// A token continuing a URL or a longer path is not repository-relative.
		if loc[0] > 0 && strings.ContainsRune(":/@~$", rune(text[loc[0]-1])) {
			continue
		}
		tok = strings.TrimRight(strings.TrimPrefix(tok, "./"), ".")
		if tok == "" || strings.HasPrefix(tok, "/") || strings.HasPrefix(tok, "../") {
			continue
		}
		e := c.privateRef(tok)
		if e == "" {
			continue
		}
		// Relative to the file's directory or one of its parents it names a
		// public path (test/e2e/README.md names its own spec files relative to test/e2e).
		if c.publicNear(file, tok) {
			continue
		}
		if !c.looksLikePath(tok, e) {
			continue
		}
		problems = append(problems, fmt.Sprintf("%s: reference to private path %s (%s)", where, tok, e))
	}
	return problems
}

// looksLikePath separates path references from prose that merely shares a
// prefix ("frozen tasks/authority", "specs"): a token without a slash counts
// only as a private file name; else the directory entry itself, a directory
// (trailing slash), a name with an extension, or a path that exists
// privately.
func (c *publicChecker) looksLikePath(tok, entry string) bool {
	if !strings.Contains(tok, "/") {
		return tok == entry
	}
	clean := strings.TrimSuffix(tok, "/")
	if tok == entry || strings.HasSuffix(tok, "/") || path.Ext(path.Base(clean)) != "" {
		return true
	}
	_, ok := notes.Resolve(c.root, clean)
	return ok
}

// publicNear reports whether tok, taken relative to the directory of file or
// one of its parents (not the root), names a public file or directory.
func (c *publicChecker) publicNear(file, tok string) bool {
	clean := strings.TrimSuffix(tok, "/")
	for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
		rel := path.Join(dir, clean)
		if c.files[rel] || c.dirs[rel] || hasGlobMatch(c.files, rel) {
			return true
		}
	}
	return false
}

func hasGlobMatch(files map[string]bool, pattern string) bool {
	if !strings.ContainsAny(pattern, "*?[") {
		return false
	}
	for f := range files {
		if ok, _ := path.Match(pattern, f); ok {
			return true
		}
	}
	return false
}

// commentText returns the comment part of a source line, using the comment
// markers of the languages in the repository (Go, TS, shell, YAML, Python,
// SQL, CSS, HTML).
func commentText(line string) (string, bool) {
	t := strings.TrimSpace(line)
	for _, p := range []string{"//", "#", "/*", "*", "<!--", "--", "{/*"} {
		if strings.HasPrefix(t, p) {
			return t, true
		}
	}
	for _, m := range []string{" // ", " # ", "/* ", "<!-- ", " -- "} {
		if i := strings.Index(line, m); i >= 0 {
			return line[i:], true
		}
	}
	return "", false
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
