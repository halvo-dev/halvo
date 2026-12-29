//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrDenied matches an operation on a path the egg's file denylist denies
// (SPEC-0014 D15; file_denied, 403).
var ErrDenied = errors.New("path denied by the file denylist")

// Denylist bounds (SPEC-0014 D15, TASK-0128: ServerSpec.file_denylist holds
// at most 256 patterns of 1–512 bytes). MaxDenylistSegments bounds the
// compiled list's total path segments (globstars included), far above any
// real egg list; a longer list is refused at compile time (S-07).
const (
	MaxDenylistPatterns     = 256
	MaxDenylistPatternBytes = 512
	MaxDenylistSegments     = 4096
)

// Work budgets of one evaluation (S-07). A unit is one state transition or
// one byte step of a segment match (about a nanosecond). 256 distinct
// wildcard patterns on a maximal 8 KiB path cost about 2.2 M units (3 ms);
// an evaluation beyond a budget is denied (fail closed), so even an
// adversarial list costs at most about 10 ms per path under the root gate.
const (
	denyStepBudget = 1 << 20 // one path segment
	denyPathBudget = 1 << 23 // one path from the root
)

// Denylist is a compiled egg file denylist: Halvo's own matcher for the
// gitignore(5) pattern syntax, written from that manual page (no third-party
// code or test vectors). It is immutable and safe for concurrent use.
//
// The semantics are gitignore's, evaluated on the in-root, no-follow path
// relative to the server root (SPEC-0014 D45):
//
//   - A blank pattern and a pattern starting with "#" match nothing; "\#"
//     and "\!" start a pattern with a literal "#" or "!". Trailing spaces
//     are ignored unless escaped with a backslash.
//   - A leading "!" negates: a later matching negation re-includes a path,
//     the last matching pattern wins. A path whose parent directory is
//     denied is denied, and no negation can re-include it.
//   - A trailing "/" matches only directories (and so everything below
//     them).
//   - A pattern with a "/" at its start or in its middle is anchored at the
//     server root; one without matches the name at any depth.
//   - "*" matches anything but "/", "?" one byte but "/", "[...]" one byte
//     of a class ("!" or "^" negates, ranges, "[:alpha:]" and the other
//     POSIX classes, scanned exactly as git's wildmatch does), "\" escapes
//     the next byte. An unterminated class or an unknown POSIX class makes
//     the pattern match nothing, as in git.
//   - "**" as a whole path segment: a leading "**/" matches in every
//     directory, "/**/" matches zero or more directories, a trailing "/**"
//     matches everything inside. Any other "**" is an ordinary "*".
//
// Matching is byte-wise and case-sensitive like git's (core.ignoreCase
// false); fs paths are canonical, so there is no normalization to bypass.
//
// Evaluation is one forward pass over the path segments: every pattern is a
// small automaton over its segments, all patterns advance together one path
// segment at a time, and each distinct pattern segment is matched against a
// path segment at most once per step (segments are interned at compile
// time). A walk carries the automaton state of a directory to its entries
// (denyCursor), so an entry costs one step, not a whole path.
type Denylist struct {
	patterns []denyPattern
	segments []denySegment // interned, distinct
	states   int           // total automaton states (Σ len(segs)+1)
}

type denyPattern struct {
	negate, dirOnly bool
	never           bool    // an unterminated or invalid class: git never matches
	segs            []int32 // segment ids; globstar for "**"
	offset          int     // first state in the evaluation arrays
}

// globstar marks a "**" segment in denyPattern.segs.
const globstar int32 = -1

// denySegment is one distinct "/"-separated pattern segment.
type denySegment struct {
	literal bool   // no wildcard: compare text
	text    string // the unescaped literal
	tokens  []denyToken
}

type denyTokenKind uint8

const (
	tokByte  denyTokenKind = iota
	tokAny                 // ?
	tokStar                // *
	tokClass               // [...]
)

type denyToken struct {
	kind   denyTokenKind
	b      byte
	negate bool
	set    *[256]bool
}

// rawSegment is a parsed segment before interning.
type rawSegment struct {
	globstar bool
	tokens   []denyToken
}

// CompileDenylist compiles patterns (each one gitignore line). More than
// MaxDenylistPatterns patterns, a pattern over MaxDenylistPatternBytes bytes,
// a pattern containing NUL or a newline, or more than MaxDenylistSegments
// segments in total is ErrInvalidArgument; an empty list compiles to a list
// that denies nothing.
func CompileDenylist(patterns []string) (*Denylist, error) {
	if len(patterns) > MaxDenylistPatterns {
		return nil, fmt.Errorf("%w: more than %d denylist patterns", ErrInvalidArgument, MaxDenylistPatterns)
	}
	d := &Denylist{}
	ids := map[string]int32{}
	total := 0
	for i, raw := range patterns {
		if len(raw) > MaxDenylistPatternBytes {
			return nil, fmt.Errorf("%w: denylist pattern %d exceeds %d bytes", ErrInvalidArgument, i, MaxDenylistPatternBytes)
		}
		if strings.ContainsAny(raw, "\x00\n\r") {
			return nil, fmt.Errorf("%w: denylist pattern %d contains a control separator", ErrInvalidArgument, i)
		}
		p, segs, ok := parseDenyPattern(raw)
		if !ok {
			continue
		}
		for _, s := range segs {
			if s.globstar {
				// Consecutive globstars collapse: "**/**" is "**" (a
				// trailing pair still needs at least one segment).
				if n := len(p.segs); n > 0 && p.segs[n-1] == globstar {
					continue
				}
				p.segs = append(p.segs, globstar)
				continue
			}
			key := segmentKey(s.tokens)
			id, seen := ids[key]
			if !seen {
				id = int32(len(d.segments)) //nolint:gosec // bounded by MaxDenylistSegments
				ids[key] = id
				d.segments = append(d.segments, newSegment(s.tokens))
			}
			p.segs = append(p.segs, id)
		}
		total += len(p.segs)
		if total > MaxDenylistSegments {
			return nil, fmt.Errorf("%w: the denylist exceeds %d path segments", ErrInvalidArgument, MaxDenylistSegments)
		}
		p.offset = d.states
		d.states += len(p.segs) + 1
		d.patterns = append(d.patterns, p)
	}
	return d, nil
}

// segmentKey is a canonical encoding of a segment's tokens for interning: a
// class is its negation flag and its 256-bit set.
func segmentKey(tokens []denyToken) string {
	var b strings.Builder
	for _, t := range tokens {
		b.WriteByte(byte(t.kind))
		switch t.kind {
		case tokByte:
			b.WriteByte(t.b)
		case tokClass:
			var bits [33]byte
			if t.negate {
				bits[32] = 1
			}
			for i := range 256 {
				if t.set[i] {
					bits[i/8] |= 1 << (i % 8)
				}
			}
			b.Write(bits[:])
		}
	}
	return b.String()
}

// Empty reports whether the list can deny nothing.
func (d *Denylist) Empty() bool { return d == nil || len(d.patterns) == 0 }

// Match reports whether the in-root path name (canonical, relative, "/"
// separated, as fs validates it) is denied; dir tells whether name itself
// is a directory. Every parent of name is a directory: a denied parent
// denies name. "." and "" are never denied. An evaluation beyond its work
// budget is denied.
func (d *Denylist) Match(name string, dir bool) bool {
	if d.Empty() || name == "" || name == "." {
		return false
	}
	c := d.root()
	for {
		seg, rest, more := strings.Cut(name, "/")
		next, denied := c.child(seg, more || dir)
		if denied || !more {
			return denied
		}
		c, name = next, rest
	}
}

// denyCursor is the automaton state after a directory's path; nil for an
// empty list. It is immutable: child returns a new cursor.
type denyCursor struct {
	d     *Denylist
	state []bool
	work  int
}

// root is the cursor of the server root ("." is never denied).
func (d *Denylist) root() *denyCursor {
	if d.Empty() {
		return nil
	}
	c := &denyCursor{d: d, state: make([]bool, d.states)}
	for i := range d.patterns {
		p := &d.patterns[i]
		c.state[p.offset] = true
		closeGlobstars(p, c.state[p.offset:p.offset+len(p.segs)+1])
	}
	return c
}

// cursorOf returns the cursor of the directory dir (a canonical in-root
// path or "."); its parents are taken as directories.
func (d *Denylist) cursorOf(dir string) *denyCursor {
	c := d.root()
	if c == nil || dir == "." || dir == "" {
		return c
	}
	for _, seg := range strings.Split(dir, "/") {
		if c, _ = c.child(seg, true); c == nil {
			return nil
		}
	}
	return c
}

// child advances the cursor by the entry name (dir: the entry is a
// directory) and reports whether that entry is denied by itself (the
// caller has checked the cursor's own path). An evaluation beyond its
// budget is denied and returns a nil cursor; a nil receiver denies nothing.
func (c *denyCursor) child(name string, dir bool) (*denyCursor, bool) {
	if c == nil {
		return nil, false
	}
	d := c.d
	next := &denyCursor{d: d, state: make([]bool, d.states), work: c.work}
	memo := make([]int8, len(d.segments)) // 0 unknown, 1 match, 2 no match
	step := 0
	for i := range d.patterns {
		p := &d.patterns[i]
		if p.never {
			continue
		}
		m := len(p.segs)
		cur, out := c.state[p.offset:p.offset+m+1], next.state[p.offset:p.offset+m+1]
		for k := range m {
			if !cur[k] {
				continue
			}
			step++
			id := p.segs[k]
			switch {
			case id == globstar:
				out[k] = true // consume one segment, stay
				if k == m-1 {
					out[m] = true // a trailing globstar has matched one or more
				}
			case segmentMatch(d, memo, id, name, &step):
				out[k+1] = true
			}
		}
		closeGlobstars(p, out)
		if step > denyStepBudget {
			return nil, true
		}
	}
	next.work += step
	if next.work > denyPathBudget {
		return nil, true
	}
	return next, next.decide(dir)
}

// sameBelow reports whether the list decides every path below c's directory
// as it does below o's: the patterns that are still being matched are the
// same. It compares states, not results, so it can be false although no path
// is decided differently.
func (c *denyCursor) sameBelow(o *denyCursor) bool {
	for i := range c.d.patterns {
		p := &c.d.patterns[i]
		if p.never {
			continue
		}
		for k := p.offset; k < p.offset+len(p.segs); k++ { // without the accepting state
			if c.state[k] != o.state[k] {
				return false
			}
		}
	}
	return true
}

// decide applies last-match-wins to the patterns in their accepting state.
func (c *denyCursor) decide(dir bool) bool {
	for i := len(c.d.patterns) - 1; i >= 0; i-- {
		p := &c.d.patterns[i]
		if p.never || (p.dirOnly && !dir) {
			continue
		}
		if c.state[p.offset+len(p.segs)] {
			return !p.negate
		}
	}
	return false
}

// closeGlobstars adds the zero-segment transitions of non-trailing
// globstars to s, the pattern's own states.
func closeGlobstars(p *denyPattern, s []bool) {
	for k := 0; k < len(p.segs)-1; k++ {
		if s[k] && p.segs[k] == globstar {
			s[k+1] = true
		}
	}
}

func segmentMatch(d *Denylist, memo []int8, id int32, name string, work *int) bool {
	switch memo[id] {
	case 1:
		return true
	case 2:
		return false
	}
	s := &d.segments[id]
	var ok bool
	if s.literal {
		*work++
		ok = s.text == name
	} else {
		ok = matchTokens(s.tokens, name, work)
	}
	memo[id] = 2
	if ok {
		memo[id] = 1
	}
	return ok
}

// matchTokens is a byte-wise glob match of one segment with single-star
// backtracking; every byte step counts as work.
func matchTokens(tokens []denyToken, name string, work *int) bool {
	t, b := 0, 0
	starT, starB := -1, 0
	for b < len(name) {
		*work++
		if t < len(tokens) {
			tok := &tokens[t]
			switch tok.kind {
			case tokStar:
				starT, starB = t, b
				t++
				continue
			case tokAny:
				t++
				b++
				continue
			case tokByte:
				if tok.b == name[b] {
					t++
					b++
					continue
				}
			case tokClass:
				if tok.set[name[b]] != tok.negate {
					t++
					b++
					continue
				}
			}
		}
		if starT < 0 {
			return false
		}
		starB++
		t, b = starT+1, starB
	}
	for t < len(tokens) && tokens[t].kind == tokStar {
		t++
	}
	return t == len(tokens)
}

// parseDenyPattern parses one gitignore line into its flags and raw
// segments; ok is false for a line that matches nothing (blank, comment, a
// bare "!" or "/").
func parseDenyPattern(raw string) (denyPattern, []rawSegment, bool) {
	var p denyPattern
	s := trimTrailingSpaces(raw)
	if s == "" || s[0] == '#' {
		return p, nil, false
	}
	if s[0] == '!' {
		p.negate = true
		s = s[1:]
	}
	if strings.HasSuffix(s, "/") && !escapedAt(s, len(s)-1) {
		p.dirOnly = true
		s = s[:len(s)-1]
	}
	if s == "" {
		return p, nil, false
	}
	// Anchored when a separator remains (at the start or in the middle).
	anchored := strings.Contains(s, "/")
	s = strings.TrimPrefix(s, "/")
	if s == "" {
		return p, nil, false
	}
	tokens, never := tokenize(s)
	p.never = never
	var parts [][]denyToken
	start := 0
	for i := range tokens {
		// An escaped "\/" separates too: git compares it with the '/'
		// between two path segments.
		if tokens[i].kind == tokByte && tokens[i].b == '/' {
			parts = append(parts, tokens[start:i])
			start = i + 1
		}
	}
	parts = append(parts, tokens[start:])
	var segs []rawSegment
	if !anchored {
		segs = append(segs, rawSegment{globstar: true})
	}
	for _, part := range parts {
		if anchored && len(part) == 2 && part[0].kind == tokStar && part[1].kind == tokStar {
			segs = append(segs, rawSegment{globstar: true})
			continue
		}
		segs = append(segs, rawSegment{tokens: part})
	}
	return p, segs, true
}

func newSegment(tokens []denyToken) denySegment {
	var text strings.Builder
	for _, t := range tokens {
		if t.kind != tokByte {
			return denySegment{tokens: tokens}
		}
		text.WriteByte(t.b)
	}
	return denySegment{literal: true, text: text.String()}
}

// tokenize turns a pattern into tokens. never reports an unterminated or
// invalid class: git's wildmatch then never matches the pattern.
func tokenize(s string) (tokens []denyToken, never bool) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			if i+1 < len(s) {
				i++
				tokens = append(tokens, denyToken{kind: tokByte, b: s[i]})
			} else {
				// A trailing lone backslash: git's wildmatch never matches.
				never = true
			}
		case '?':
			tokens = append(tokens, denyToken{kind: tokAny})
		case '*':
			tokens = append(tokens, denyToken{kind: tokStar})
		case '[':
			tok, end, ok := parseClass(s, i)
			if !ok {
				return tokens, true
			}
			tokens = append(tokens, tok)
			i = end
		default:
			tokens = append(tokens, denyToken{kind: tokByte, b: c})
		}
	}
	return tokens, never
}

// posixClasses are the character classes git's wildmatch accepts.
var posixClasses = map[string]func(byte) bool{
	"alnum":  func(c byte) bool { return isAlpha(c) || isDigit(c) },
	"alpha":  isAlpha,
	"blank":  func(c byte) bool { return c == ' ' || c == '\t' },
	"cntrl":  func(c byte) bool { return c < 0x20 || c == 0x7f },
	"digit":  isDigit,
	"graph":  func(c byte) bool { return c > 0x20 && c < 0x7f },
	"lower":  func(c byte) bool { return c >= 'a' && c <= 'z' },
	"print":  func(c byte) bool { return c >= 0x20 && c < 0x7f },
	"punct":  func(c byte) bool { return c > 0x20 && c < 0x7f && !isAlpha(c) && !isDigit(c) },
	"space":  func(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') },
	"upper":  func(c byte) bool { return c >= 'A' && c <= 'Z' },
	"xdigit": func(c byte) bool { return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') },
}

func isAlpha(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// parseClass parses the class starting at s[start] == '[' exactly as git's
// wildmatch scans it; end is the index of its closing ']'. ok is false
// where wildmatch aborts (the pattern then never matches): the pattern ends
// inside the class, after a lone backslash, or "[:" opens a class name
// whose first following ']' is preceded by ':' but names no known class.
// "[:" whose first following ']' is not preceded by ':' is a literal '['.
// A '/' never matches: a class matches one byte of a segment.
func parseClass(s string, start int) (tok denyToken, end int, ok bool) {
	set := new([256]bool)
	tok = denyToken{kind: tokClass, set: set}
	i := start + 1
	if i < len(s) && (s[i] == '!' || s[i] == '^') {
		tok.negate = true
		i++
	}
	prev := -1 // git's prev_ch: the previous byte, -1 after a range or class
	for first := true; ; first = false {
		if i >= len(s) {
			return tok, 0, false
		}
		c := s[i]
		if c == ']' && !first {
			set['/'] = tok.negate // '/' never matches, negated or not
			return tok, i, true
		}
		cur := int(c)
		switch {
		case c == '\\':
			i++
			if i >= len(s) {
				return tok, 0, false
			}
			set[s[i]] = true
			cur = int(s[i])
		case c == '-' && prev >= 0 && i+1 < len(s) && s[i+1] != ']':
			i++
			hi := s[i]
			if hi == '\\' {
				i++
				if i >= len(s) {
					return tok, 0, false
				}
				hi = s[i]
			}
			for b := prev; b <= int(hi); b++ {
				set[b] = true
			}
			cur = -1
		case c == '[' && i+1 < len(s) && s[i+1] == ':':
			j := i + 2
			for j < len(s) && s[j] != ']' {
				j++
			}
			if j >= len(s) {
				return tok, 0, false
			}
			if j-(i+2)-1 < 0 || s[j-1] != ':' {
				set['['] = true // no ":]": a literal '[', the scan goes on at ':'
				break
			}
			class, known := posixClasses[s[i+2:j-1]]
			if !known {
				return tok, 0, false
			}
			for b := range 256 {
				if class(byte(b)) {
					set[b] = true
				}
			}
			i, cur = j, -1
		default:
			set[c] = true
		}
		prev = cur
		i++
	}
}

// trimTrailingSpaces removes trailing spaces that are not escaped.
func trimTrailingSpaces(s string) string {
	for len(s) > 0 && s[len(s)-1] == ' ' && !escapedAt(s, len(s)-1) {
		s = s[:len(s)-1]
	}
	return s
}

// escapedAt reports whether s[i] is preceded by an odd number of
// backslashes.
func escapedAt(s string, i int) bool {
	n := 0
	for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
		n++
	}
	return n%2 == 1
}

type denylistBypassKey struct{}

// BypassDenylist returns a context whose fs operations skip the denylist.
// Callers: the File API, only for a request whose verified data-path token
// carries dlb: true (SPEC-0014 D36), and daemon-internal writers that are
// not tenant operations (installer output, egg config patches; D15: server
// installers are not restricted). Never SFTP (EnforceDenylist) and never
// any other tenant signal.
func BypassDenylist(ctx context.Context) context.Context {
	return context.WithValue(ctx, denylistBypassKey{}, true)
}

// EnforceDenylist returns a context that enforces the denylist even if ctx
// carried a bypass; SFTP sessions run on it (D15: never in SFTP).
func EnforceDenylist(ctx context.Context) context.Context {
	return context.WithValue(ctx, denylistBypassKey{}, false)
}

// DenylistBypassed reports whether ctx bypasses the denylist.
func DenylistBypassed(ctx context.Context) bool {
	v, _ := ctx.Value(denylistBypassKey{}).(bool)
	return v
}
