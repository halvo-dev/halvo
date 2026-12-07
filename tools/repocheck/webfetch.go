package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// webSrc is the SPA source tree the webfetch check scans.
const webSrc = "web/app/src"

// transportPattern is one way of making an HTTP request outside the
// generated client (AGENTS.md §8; parity D3-01).
type transportPattern struct {
	name string
	re   *regexp.Regexp
}

var transportPatterns = []transportPattern{
	// A bare fetch( call; fetch as a property, a parameter or a key
	// ({ fetch }, fetch?: ...) is not a call.
	{"fetch()", regexp.MustCompile(`(?:^|[^\w$.#])fetch\s*\(`)},
	{"global fetch", regexp.MustCompile(`\b(?:globalThis|window|self)\s*(?:\?\.|\.)\s*fetch\b|\[\s*["'` + "`" + `]fetch["'` + "`" + `]\s*\]`)},
	{"XMLHttpRequest", regexp.MustCompile(`\bXMLHttpRequest\b`)},
}

// transportAllowed are the only files that may use a pattern: the one
// wrapper that hands globalThis.fetch to the generated panel client, and the
// XHR upload adapter that is the generated daemon client's fetch option.
// node-trust.ts holds the node reachability probe (TASK-0215, audit J-03):
// one no-cors GET with credentials omitted whose opaque response is never
// read; only whether it settles matters. No data travels over it.
var transportAllowed = map[string]map[string]bool{
	"web/app/src/lib/api.ts":                  {"global fetch": true},
	"web/app/src/features/files/xhr-fetch.ts": {"XMLHttpRequest": true},
	"web/app/src/lib/node-trust.ts":           {"fetch()": true},
}

// transportMaxUses caps how often an allowed pattern may occur in its file,
// so the probe's allowance cannot grow into a second data path.
var transportMaxUses = map[string]int{
	"web/app/src/lib/node-trust.ts fetch()": 1,
}

// isWebSource reports whether rel (slash-separated, relative to the repo
// root) is shipped SPA code: .ts/.tsx under web/app/src, without tests,
// test helpers and generated files.
func isWebSource(rel string) bool {
	if !strings.HasSuffix(rel, ".ts") && !strings.HasSuffix(rel, ".tsx") {
		return false
	}
	base := filepath.Base(rel)
	switch {
	case strings.HasSuffix(base, ".d.ts"),
		strings.Contains(base, ".test."), strings.Contains(base, ".spec."),
		strings.HasSuffix(base, ".gen.ts"),
		strings.HasPrefix(rel, webSrc+"/test/"):
		return false
	}
	return true
}

// checkWebFetch reports every use of fetch or XMLHttpRequest in the SPA
// sources under root outside transportAllowed (parity D3-01: data only
// through the generated client; Biome has no rule for this).
func checkWebFetch(root string) ([]string, error) {
	dir := filepath.Join(root, filepath.FromSlash(webSrc))
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	var problems []string
	seen := map[string]bool{}
	uses := map[string]int{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !isWebSource(rel) {
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // a file under the repository's web sources
		if err != nil {
			return err
		}
		for i, line := range strings.Split(stripJSComments(string(data)), "\n") {
			for _, p := range transportPatterns {
				if p.re.MatchString(line) && !transportAllowed[rel][p.name] {
					problems = append(problems, fmt.Sprintf("%s:%d: %s outside the generated API client (AGENTS.md §8; use src/lib/api.ts)", rel, i+1, p.name))
				}
				if p.re.MatchString(line) {
					key := rel + " " + p.name
					seen[key] = true
					uses[key] += len(p.re.FindAllStringIndex(line, -1))
					if limit, ok := transportMaxUses[key]; ok && uses[key] > limit {
						problems = append(problems, fmt.Sprintf("%s:%d: %s used more than %d time(s) in this file", rel, i+1, p.name, limit))
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// A stale allowance would silently allow a later, different use.
	for file, names := range transportAllowed {
		for name := range names {
			if !seen[file+" "+name] {
				problems = append(problems, fmt.Sprintf("%s: allowed %s is no longer used; remove it from transportAllowed", file, name))
			}
		}
	}
	sort.Strings(problems)
	return problems, nil
}

// stripJSComments blanks // and /* */ comments of TypeScript source,
// keeping line breaks (so line numbers stay) and string and template
// literal contents (a "//" in a URL is not a comment).
func stripJSComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	const (
		code = iota
		line
		block
		str
	)
	state, quote := code, byte(0)
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch state {
		case code:
			switch {
			case c == '/' && i+1 < len(src) && src[i+1] == '/':
				state = line
				i++
				continue
			case c == '/' && i+1 < len(src) && src[i+1] == '*':
				state = block
				i++
				continue
			case c == '"' || c == '\'' || c == '`':
				state, quote = str, c
			}
			b.WriteByte(c)
		case line:
			if c == '\n' {
				state = code
				b.WriteByte(c)
			}
		case block:
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				state = code
				i++
			} else if c == '\n' {
				b.WriteByte(c)
			}
		case str:
			b.WriteByte(c)
			if c == '\\' && i+1 < len(src) {
				i++
				b.WriteByte(src[i])
			} else if c == quote || (c == '\n' && quote != '`') {
				state = code
			}
		}
	}
	return b.String()
}
