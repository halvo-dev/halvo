package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// OperatorDir is the operator guide (SPEC-0015 D7).
const OperatorDir = "docs/operator"

// slug is GitHub's heading anchor: lower case, inline formatting and
// punctuation removed (letters, digits, "-" and "_" stay), spaces as "-".
func slug(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(stripInline(heading)) {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

var (
	inlineLink = regexp.MustCompile(`!?\[([^\]]*)\]\(([^)\s]*)(?:\s+"[^"]*")?\)`)
	refDef     = regexp.MustCompile(`^\s{0,3}\[[^\]]+\]:\s*(\S+)`)
	heading    = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
	codeSpan   = regexp.MustCompile("`+[^`]*`+")
	htmlAnchor = regexp.MustCompile(`<a\s+(?:id|name)="([^"]+)"`)
)

// stripInline removes link targets, code backticks and emphasis markers.
func stripInline(s string) string {
	s = inlineLink.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, "`", "")
	return strings.NewReplacer("**", "", "*", "").Replace(s)
}

// mdDoc is a Markdown file's anchors and links outside code.
type mdDoc struct {
	anchors map[string]bool
	links   []mdLink
	lines   []string // the lines outside fenced code blocks, for the hygiene check
	code    []string // fenced code lines
}

type mdLink struct {
	target string
	line   int
}

// parseMarkdown reads headings (with GitHub's -1, -2 suffixes for repeated
// anchors) and link targets, skipping fenced code blocks and code spans.
func parseMarkdown(text string) mdDoc {
	d := mdDoc{anchors: map[string]bool{}}
	count := map[string]int{}
	fence := ""
	for i, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			} else {
				d.code = append(d.code, line)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		d.lines = append(d.lines, line)
		if m := heading.FindStringSubmatch(line); m != nil {
			a := slug(m[2])
			if n := count[a]; n > 0 {
				d.anchors[a+"-"+strconv.Itoa(n)] = true
			} else {
				d.anchors[a] = true
			}
			count[a]++
		}
		for _, m := range htmlAnchor.FindAllStringSubmatch(line, -1) {
			d.anchors[m[1]] = true
		}
		plain := codeSpan.ReplaceAllString(line, "")
		for _, m := range inlineLink.FindAllStringSubmatch(plain, -1) {
			d.links = append(d.links, mdLink{target: m[2], line: i + 1})
		}
		if m := refDef.FindStringSubmatch(plain); m != nil {
			d.links = append(d.links, mdLink{target: m[1], line: i + 1})
		}
	}
	return d
}

// external reports a link that leaves the repository.
func external(target string) bool {
	for _, p := range []string{"http://", "https://", "mailto:", "ftp://"} {
		if strings.HasPrefix(strings.ToLower(target), p) {
			return true
		}
	}
	return false
}

// checkLinks checks every relative link and anchor of the Markdown files
// below dir (slash path relative to root): the target file or directory
// exists inside the repository and a #fragment names a heading of the
// target Markdown file. External links are reported by checkHygiene.
func checkLinks(root, dir string) ([]string, error) {
	fsys, closeRoot, err := repoFS(root)
	if err != nil {
		return nil, err
	}
	defer closeRoot()
	files, err := markdownFiles(fsys, dir)
	if err != nil {
		return nil, err
	}
	docs := map[string]mdDoc{}
	load := func(rel string) (mdDoc, error) {
		if d, ok := docs[rel]; ok {
			return d, nil
		}
		b, err := fs.ReadFile(fsys, rel)
		if err != nil {
			return mdDoc{}, err
		}
		d := parseMarkdown(string(b))
		docs[rel] = d
		return d, nil
	}
	var findings []string
	for _, rel := range files {
		d, err := load(rel)
		if err != nil {
			return nil, err
		}
		for _, l := range d.links {
			if external(l.target) {
				continue
			}
			where := fmt.Sprintf("%s:%d: link %q", rel, l.line, l.target)
			file, frag, _ := strings.Cut(l.target, "#")
			target := rel
			if file != "" {
				if strings.HasPrefix(file, "/") {
					findings = append(findings, where+": absolute path; use a relative link")
					continue
				}
				target = path.Clean(path.Join(path.Dir(rel), file))
				if target == ".." || strings.HasPrefix(target, "../") {
					findings = append(findings, where+": leaves the repository")
					continue
				}
				info, err := fs.Stat(fsys, target)
				if err != nil {
					findings = append(findings, where+": target does not exist")
					continue
				}
				if info.IsDir() {
					if frag != "" {
						findings = append(findings, where+": anchor on a directory")
					}
					continue
				}
			}
			if frag == "" {
				continue
			}
			if !strings.HasSuffix(target, ".md") {
				findings = append(findings, where+": anchor on a non-Markdown file")
				continue
			}
			td, err := load(target)
			if err != nil {
				return nil, err
			}
			if !td.anchors[frag] {
				findings = append(findings, where+": no heading with anchor #"+frag+" in "+target)
			}
		}
	}
	return findings, nil
}

// productDirs hold the code that links to the guide on GitHub: the panel's
// pages, the programs and what the operator installs.
var productDirs = []string{"cmd", "contracts", "deploy", "internal", "packaging", "web/app"}

// repositoryLink is a link to a file of the repository on its main branch.
// The path and the anchor end where a string, a Markdown link or a sentence
// does; a template ("#${anchor}") stays in and names no heading, so a link
// must be written out to pass.
var repositoryLink = regexp.MustCompile(`https?://github\.com/halvo-dev/halvo/(?:blob|tree)/main/([^\s"'` + "`" + `<>()\[\]\\#?]*)(?:\?[^\s"'` + "`" + `<>()\[\]\\#]*)?(#[^\s"'` + "`" + `<>()\[\]\\]*)?`)

// checkProductLinks checks every link of the product to a file of this
// repository (TASK-0707 AC-02): the file exists and a #fragment names a
// heading of it. It reads the tree only and calls no network.
func checkProductLinks(root string) ([]string, error) {
	fsys, closeRoot, err := repoFS(root)
	if err != nil {
		return nil, err
	}
	defer closeRoot()
	var findings []string
	for _, dir := range productDirs {
		if _, err := fs.Stat(fsys, dir); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if n := d.Name(); n == "node_modules" || n == "dist" || n == "testdata" {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			b, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			for _, m := range repositoryLink.FindAllSubmatchIndex(b, -1) {
				file := string(b[m[2]:m[3]])
				frag := ""
				if m[4] >= 0 {
					frag = string(b[m[4]+1 : m[5]])
				} else {
					file = strings.TrimRight(file, ".,;:")
				}
				frag = strings.TrimRight(frag, ".,;:")
				problem, err := repositoryTarget(fsys, file, frag)
				if err != nil {
					return err
				}
				if problem != "" {
					line := 1 + bytes.Count(b[:m[0]], []byte("\n"))
					findings = append(findings, fmt.Sprintf("%s:%d: link %q: %s", p, line, b[m[0]:m[1]], problem))
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return findings, nil
}

// repositoryTarget says what is wrong with a link to file#frag, or "".
func repositoryTarget(fsys fs.FS, file, frag string) (string, error) {
	file = strings.TrimSuffix(file, "/")
	if file == "" {
		file = "."
	}
	if !fs.ValidPath(file) {
		return "no path of the repository", nil
	}
	info, err := fs.Stat(fsys, file)
	if errors.Is(err, fs.ErrNotExist) {
		return "target does not exist", nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case frag == "":
		return "", nil
	case info.IsDir():
		return "anchor on a directory", nil
	case !strings.HasSuffix(file, ".md"):
		return "anchor on a non-Markdown file", nil
	}
	b, err := fs.ReadFile(fsys, file)
	if err != nil {
		return "", err
	}
	if !parseMarkdown(string(b)).anchors[frag] {
		return "no heading with anchor #" + frag + " in " + file, nil
	}
	return "", nil
}

func markdownFiles(fsys fs.FS, dir string) ([]string, error) {
	var out []string
	err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".md") {
			out = append(out, p)
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

var (
	urlHost    = regexp.MustCompile(`(?i)\b(?:https?|wss?)://(\[[0-9a-f:.]+\]|[a-z0-9.-]+|<[^>]*>)`)
	emailHost  = regexp.MustCompile(`(?i)\b[a-z0-9._%+-]+@([a-z0-9-]+(?:\.[a-z0-9-]+)+)\b`)
	ipv4       = regexp.MustCompile(`\b(\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3})\b`)
	jwtLike    = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.`)
	tokenLike  = regexp.MustCompile(`halvo_[a-z]{2,16}_[0-9a-z]{20,}`)
	privateKey = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)
	// placeholder is an upper-case metavariable such as NAME or PUBLIC_HOST.
	placeholder = regexp.MustCompile(`^[A-Z][A-Z_]*$`)
)

// exampleHost reports a host an example may name: the reserved example
// domains (RFC 2606, RFC 6761) and loopback.
// officialDownloadHost is the one real host the guide may name: the
// installers and updates download from it (ADR-0041). Exactly this name,
// no subdomain or parent domain.
const officialDownloadHost = "get.halvo.dev"

func exampleHost(h string) bool {
	if placeholder.MatchString(h) {
		return true // NAME, HOST: a placeholder, not a host
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	if strings.HasPrefix(h, "<") || h == "localhost" {
		return true
	}
	if h == officialDownloadHost {
		return true // Halvo's own download host (ADR-0041), not an example
	}
	if a, err := netip.ParseAddr(h); err == nil {
		return exampleAddr(a)
	}
	for _, suffix := range []string{"example.com", "example.net", "example.org", ".example", ".invalid", ".test", ".localhost"} {
		if h == suffix || strings.HasSuffix(h, "."+strings.TrimPrefix(suffix, ".")) {
			return true
		}
	}
	return false
}

// documentation, loopback, private and link-local ranges an example may
// use (RFC 5737, RFC 3849, RFC 1918, RFC 4193) and the metadata address
// the guide names.
var examplePrefixes = []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("0.0.0.0/32"),
}

func exampleAddr(a netip.Addr) bool {
	for _, p := range examplePrefixes {
		if p.Contains(a.Unmap()) {
			return true
		}
	}
	return false
}

// checkHygiene refuses real hostnames, public addresses, tokens and keys
// in the hand-written guide (TASK-0157 negative case 1). The generated
// reference pages are code output and are not checked here.
func checkHygiene(root, dir string) ([]string, error) {
	fsys, closeRoot, err := repoFS(root)
	if err != nil {
		return nil, err
	}
	defer closeRoot()
	files, err := markdownFiles(fsys, dir)
	if err != nil {
		return nil, err
	}
	var findings []string
	for _, rel := range files {
		if strings.HasPrefix(rel, dir+"/reference/") {
			continue
		}
		b, err := fs.ReadFile(fsys, rel)
		if err != nil {
			return nil, err
		}
		for i, line := range strings.Split(string(b), "\n") {
			where := fmt.Sprintf("%s:%d", rel, i+1)
			for _, m := range urlHost.FindAllStringSubmatch(line, -1) {
				if !exampleHost(m[1]) {
					findings = append(findings, where+": URL host "+m[1]+" is not an example host (example.com, *.example, *.invalid, documentation addresses)")
				}
			}
			for _, m := range emailHost.FindAllStringSubmatch(line, -1) {
				if !exampleHost(m[1]) {
					findings = append(findings, where+": email domain "+m[1]+" is not an example domain")
				}
			}
			for _, m := range ipv4.FindAllStringSubmatch(line, -1) {
				if a, err := netip.ParseAddr(m[1]); err == nil && !exampleAddr(a) {
					findings = append(findings, where+": address "+m[1]+" is not a documentation, private or loopback address")
				}
			}
			for _, re := range []*regexp.Regexp{jwtLike, tokenLike, privateKey} {
				if re.MatchString(line) {
					findings = append(findings, where+": looks like a token or private key")
				}
			}
		}
	}
	return findings, nil
}
