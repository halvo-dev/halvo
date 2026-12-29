package format

import (
	"regexp"
	"strconv"
	"strings"
)

// Keys of config edits (rule 4). A key is a dot path in json, yaml, ini, xml
// and toml, and the panel accepts only what the daemon's editors read
// (internal/daemon/egg/configfile): a key that a node refuses would make every
// server of the egg fail.

// MaxEditIndex is the largest array index of an edit key.
const MaxEditIndex = 9999

const keySegmentPattern = `(?:\\[.\\\[\]]|[^.\\])+`

var (
	keySegmentRe = regexp.MustCompile(keySegmentPattern)
	keyRe        = regexp.MustCompile(`^` + keySegmentPattern + `(?:\.` + keySegmentPattern + `)*$`)
	// arraySegmentsRe splits a segment at the array segments it ends in.
	arraySegmentsRe = regexp.MustCompile(`(?s)^((?:\\.|[^\\])*?)((?:\[[0-9]*\])+)$`)
	unescapeINI     = strings.NewReplacer(`\\`, `\`, `\.`, `.`)
	unescapeKey     = strings.NewReplacer(`\\`, `\`, `\.`, `.`, `\[`, `[`, `\]`, `]`)
	xmlNameRe       = regexp.MustCompile(`^[_:a-zA-Z\x{80}-\x{10FFFF}][_:a-zA-Z0-9.\-\x{80}-\x{10FFFF}]*$`)
)

// editKey is a dot path. `.` separates its segments, `\.` is a literal dot and
// `\\` a backslash. A segment may end in array segments, `name[0]`, `name[]`
// or `name[0][1]`, or consist of them; `\[` and `\]` are literal brackets.
// Brackets of any other form (`a[b]`, `a[0]b`) belong to the name.
type editKey []editKeySegment

type editKeySegment struct {
	raw    string   // the name as written, empty for array segments alone
	arrays []string // the indexes, "" for `[]`
}

func (s editKeySegment) name() string { return unescapeKey.Replace(s.raw) }

// parseEditKey reports false for an invalid dot path.
func parseEditKey(key string) (editKey, bool) {
	if !keyRe.MatchString(key) {
		return nil, false
	}
	var out editKey
	depth := 0
	for _, raw := range keySegmentRe.FindAllString(key, -1) {
		s := editKeySegment{raw: raw}
		if m := arraySegmentsRe.FindStringSubmatch(raw); m != nil {
			s.raw = m[1]
			s.arrays = strings.Split(m[2][1:len(m[2])-1], "][")
		}
		for _, index := range s.arrays {
			if n, err := strconv.Atoi(index); index != "" && (err != nil || n > MaxEditIndex) {
				return nil, false
			}
		}
		if s.raw != "" {
			depth++
		}
		depth += len(s.arrays)
		out = append(out, s)
	}
	return out, depth <= MaxEditKeyDepth
}

// ValidDotPath is the key syntax of the json and yaml parsers.
func ValidDotPath(key string) bool {
	_, ok := parseEditKey(key)
	return ok
}

// validYAML rejects a segment "<<": written to YAML it would be a merge key,
// which the daemon's parser refuses.
func (k editKey) validYAML() bool {
	for _, s := range k {
		if s.name() == "<<" {
			return false
		}
	}
	return true
}

// validTOML rejects wildcards and an array without a name.
func (k editKey) validTOML() bool {
	for i, s := range k {
		if s.raw == "*" || i == 0 && s.raw == "" {
			return false
		}
		for _, index := range s.arrays {
			if index == "" {
				return false
			}
		}
	}
	return true
}

// validXML accepts element names or `*`, and `@attribute` as the last of at
// least two segments.
func (k editKey) validXML() bool {
	for i, s := range k {
		if s.arrays != nil {
			return false
		}
		name := s.name()
		if attr, ok := strings.CutPrefix(name, "@"); ok && i > 0 && i == len(k)-1 {
			name = attr
		} else if s.raw == "*" {
			continue
		}
		if !xmlNameRe.MatchString(name) {
			return false
		}
	}
	return true
}

var iniKeyRe = regexp.MustCompile(`^((?:\\[.\\]|[^.\\])+)(?:\.((?:\\[.\\]|[^.\\])+))?$`)

// validINIKey accepts `key`, before the first section, and `section.key`. A
// dot in a name is written `\.`, and brackets are part of it. The names are
// those that the daemon can write into a file and find again.
func validINIKey(key string) bool {
	m := iniKeyRe.FindStringSubmatch(key)
	if m == nil {
		return false
	}
	section, name := m[1], m[2]
	if name == "" {
		section, name = "", m[1]
	}
	blank := func(s string) bool { return strings.Trim(s, " \t") != s }
	return section != "*" && name != "*" && !blank(unescapeINI.Replace(section)) && !blank(unescapeINI.Replace(name)) &&
		!strings.Contains(section, "]") && !strings.Contains(name, "=") && !strings.ContainsAny(name[:1], "[;#")
}

// ArrayKey reports whether a key of parser addresses array elements or
// escapes a bracket, which nodes before NodeLink v1.13 read as another name.
func ArrayKey(parser, key string) bool {
	if parser != "json" && parser != "yaml" && parser != "toml" {
		return false
	}
	if strings.Contains(key, `\[`) || strings.Contains(key, `\]`) {
		return true
	}
	k, _ := parseEditKey(key)
	for _, s := range k {
		if s.arrays != nil {
			return true
		}
	}
	return false
}

// NewerConfigFiles reports whether the config files of d need a node with
// NodeLink v1.13: a file name with placeholders, a regular expression as a
// condition, or a key with array elements.
func (d Definition) NewerConfigFiles() bool {
	for _, f := range d.ConfigFiles {
		if f.PathTemplate {
			return true
		}
		for _, e := range f.Edits {
			if e.WhenCurrentMatches != nil || ArrayKey(f.Parser, e.Key) {
				return true
			}
		}
	}
	return false
}
