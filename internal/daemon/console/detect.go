package console

import (
	"regexp"
	"strings"
)

// ansi matches CSI sequences, OSC sequences (BEL or ST terminated) and
// two-byte escapes.
var ansi = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[@-Z\\-_]`)

// StripANSI removes terminal escape sequences from a line.
func StripANSI(line string) string { return ansi.ReplaceAllString(line, "") }

// Detector is the started detection of an egg (SPEC-0002 § Behavior 7): a
// line, with ANSI escapes removed first if StripANSI, that contains any
// substring or matches any RE2 regex.
type Detector struct {
	substrings []string
	regexes    []*regexp.Regexp
	stripANSI  bool
}

// NewDetector compiles the regexes (RE2, linear time).
func NewDetector(substrings, regexes []string, stripANSI bool) (*Detector, error) {
	d := &Detector{substrings: append([]string{}, substrings...), stripANSI: stripANSI}
	for _, r := range regexes {
		re, err := regexp.Compile(r)
		if err != nil {
			return nil, err
		}
		d.regexes = append(d.regexes, re)
	}
	return d, nil
}

// Match reports whether the line marks the server as started.
func (d *Detector) Match(line string) bool {
	if d == nil {
		return false
	}
	if d.stripANSI {
		line = StripANSI(line)
	}
	for _, s := range d.substrings {
		if strings.Contains(line, s) {
			return true
		}
	}
	for _, re := range d.regexes {
		if re.MatchString(line) {
			return true
		}
	}
	return false
}
