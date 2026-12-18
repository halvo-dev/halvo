package main

// The task front matter parser of tools/repocheck (frontmatter.go), copied
// verbatim below the import block: repocheck is a command, so it cannot be
// imported. TestTaskFrontMatterCopyMatchesRepocheck keeps the two copies
// identical, so criterion 1 reads status, security_critical and parity with
// exactly the grammar repocheck validates (inline comments, quotes, lists).

import (
	"bufio"
	"errors"
	"fmt"
	"strings"
)

// frontMatter holds the parsed YAML front matter of a task or spec file.
// Values are either a string or a []string.
type frontMatter map[string]any

// parseFrontMatter parses the small YAML subset used in task and spec files:
// "key: value", "key: [a, b]" and "key:" followed by "  - item" lines.
// Comments start with " #" or at the beginning of a line.
func parseFrontMatter(content string) (frontMatter, error) {
	sc := bufio.NewScanner(strings.NewReader(content))
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "---" {
		return nil, errors.New("file does not start with a front matter block (---)")
	}
	fm := frontMatter{}
	var listKey string
	line := 1
	for sc.Scan() {
		line++
		raw := sc.Text()
		if strings.TrimSpace(raw) == "---" {
			return fm, nil
		}
		text := stripComment(raw)
		if strings.TrimSpace(text) == "" {
			continue
		}
		trimmed := strings.TrimSpace(text)
		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			if listKey == "" {
				return nil, fmt.Errorf("line %d: list item without a key", line)
			}
			item := unquote(strings.TrimSpace(strings.TrimPrefix(trimmed, "-")))
			fm[listKey] = append(fm[listKey].([]string), item)
			continue
		}
		key, value, ok := strings.Cut(text, ":")
		if !ok || strings.HasPrefix(text, " ") {
			return nil, fmt.Errorf("line %d: expected \"key: value\"", line)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if _, dup := fm[key]; dup {
			return nil, fmt.Errorf("line %d: duplicate key %q", line, key)
		}
		switch {
		case value == "":
			fm[key] = []string{}
			listKey = key
		case strings.HasPrefix(value, "["):
			if !strings.HasSuffix(value, "]") {
				return nil, fmt.Errorf("line %d: unterminated list for %q", line, key)
			}
			fm[key] = splitInlineList(value[1 : len(value)-1])
			listKey = ""
		default:
			fm[key] = unquote(value)
			listKey = ""
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("front matter block is not closed (---)")
}

func stripComment(s string) string {
	inQuote := rune(0)
	for i, r := range s {
		switch {
		case inQuote != 0:
			if r == inQuote {
				inQuote = 0
			}
		case r == '"' || r == '\'':
			inQuote = r
		case r == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return s[:i]
		}
	}
	return s
}

func splitInlineList(s string) []string {
	out := []string{}
	for _, part := range strings.Split(s, ",") {
		part = unquote(strings.TrimSpace(part))
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

// str returns a string value or "" if the key is missing or a list.
func (fm frontMatter) str(key string) string {
	v, _ := fm[key].(string)
	return v
}

// list returns a list value; a missing key yields nil.
func (fm frontMatter) list(key string) []string {
	v, _ := fm[key].([]string)
	return v
}
