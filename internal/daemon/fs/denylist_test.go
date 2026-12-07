//go:build linux || darwin

package fs

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The vectors below are Halvo's own (TASK-0130 AC-3): written from the
// rules of the gitignore(5) manual page, not taken from git's test suite.
// Each names the rule it exercises.
var denylistVectors = []struct {
	rule     string
	patterns []string
	path     string
	dir      bool
	want     bool
}{
	{"blank line matches nothing", []string{""}, "a", false, false},
	{"comment matches nothing", []string{"#a"}, "#a", false, false},
	{"escaped hash is literal", []string{`\#a`}, "#a", false, true},
	{"trailing spaces ignored", []string{"a  "}, "a", false, true},
	{"escaped trailing space kept", []string{`a\ `}, "a ", false, true},
	{"escaped trailing space not stripped", []string{`a\ `}, "a", false, false},
	{"unanchored name at root", []string{"secret.yml"}, "secret.yml", false, true},
	{"unanchored name at depth", []string{"secret.yml"}, "config/deep/secret.yml", false, true},
	{"unanchored is not a substring", []string{"secret.yml"}, "config/my-secret.yml", false, false},
	{"leading slash anchors", []string{"/secret.yml"}, "secret.yml", false, true},
	{"leading slash anchors not at depth", []string{"/secret.yml"}, "config/secret.yml", false, false},
	{"middle slash anchors", []string{"config/secret.yml"}, "config/secret.yml", false, true},
	{"middle slash anchors not at depth", []string{"config/secret.yml"}, "a/config/secret.yml", false, false},
	{"trailing slash matches directory", []string{"logs/"}, "logs", true, true},
	{"trailing slash not a file", []string{"logs/"}, "logs", false, false},
	{"trailing slash denies the subtree", []string{"logs/"}, "logs/latest.log", false, true},
	{"trailing slash unanchored at depth", []string{"logs/"}, "a/logs/x", false, true},
	{"trailing slash with anchor", []string{"a/logs/"}, "b/a/logs/x", false, false},
	{"directory name denies the subtree", []string{"plugins"}, "plugins/x.jar", false, true},
	{"star within a segment", []string{"*.jar"}, "plugins/x.jar", false, true},
	{"star never crosses a slash", []string{"plugins/*.jar"}, "plugins/sub/x.jar", false, false},
	{"star matches the empty string", []string{"a*"}, "a", false, true},
	{"question mark one byte", []string{"a?c"}, "abc", false, true},
	{"question mark not zero bytes", []string{"a?c"}, "ac", false, false},
	{"question mark is byte-wise", []string{"a?c"}, "aéc", false, false},
	{"two question marks match a two-byte rune", []string{"a??c"}, "aéc", false, true},
	{"class", []string{"[ab].txt"}, "b.txt", false, true},
	{"class miss", []string{"[ab].txt"}, "c.txt", false, false},
	{"negated class with bang", []string{"[!ab].txt"}, "c.txt", false, true},
	{"negated class with caret", []string{"[^ab].txt"}, "a.txt", false, false},
	{"range", []string{"log[0-9]"}, "log7", false, true},
	{"range miss", []string{"log[0-9]"}, "logx", false, false},
	{"closing bracket first is literal", []string{"[]a]"}, "]", false, true},
	{"posix class", []string{"[[:digit:]]x"}, "5x", false, true},
	{"posix class miss", []string{"[[:digit:]]x"}, "ax", false, false},
	{"unknown posix class never matches", []string{"[[:nope:]]"}, "n", false, false},
	{"unterminated class never matches", []string{"[ab"}, "[ab", false, false},
	// git scans "[:" to the first ']' (review L1): without ':' before it the
	// '[' is literal and the class goes on.
	{"open bracket colon without a class name is literal", []string{"[[:x]"}, "x", false, true},
	{"open bracket colon literal colon", []string{"[[:x]"}, ":", false, true},
	{"open bracket colon literal bracket", []string{"[[:x]"}, "[", false, true},
	{"open bracket colon closing at once", []string{"[[:]"}, ":", false, true},
	{"open bracket colon closing at once miss", []string{"[[:]"}, "a", false, false},
	{"class ends at the first bracket after open colon", []string{"[[:x][[:alpha:]-z]"}, "1/[a/1", false, true},
	{"dash after a class is literal", []string{"[[:digit:]-z]"}, "-", false, true},
	{"dash after a class is not a range", []string{"[[:digit:]-z]"}, "m", false, false},
	{"empty class name never matches", []string{"[[::]]"}, ":", false, false},
	{"escaped closing bracket in a class", []string{`[\]a]`}, "]", false, true},
	{"negated closing bracket", []string{"[!]]"}, "]", false, false},
	{"trailing dash in a class", []string{"[a-]"}, "-", false, true},
	{"reversed range matches nothing", []string{"[z-a]"}, "m", false, false},
	{"escaped bracket is literal", []string{`\[ab`}, "[ab", false, true},
	{"escaped star is literal", []string{`a\*`}, "a*", false, true},
	{"escaped star is not a wildcard", []string{`a\*`}, "ab", false, false},
	{"leading globstar any depth", []string{"**/secret"}, "a/b/secret", false, true},
	{"leading globstar zero depth", []string{"**/secret"}, "secret", false, true},
	{"middle globstar zero dirs", []string{"a/**/b"}, "a/b", false, true},
	{"middle globstar many dirs", []string{"a/**/b"}, "a/x/y/b", false, true},
	{"middle globstar anchored", []string{"a/**/b"}, "z/a/x/b", false, false},
	{"trailing globstar inside", []string{"a/**"}, "a/x/y", false, true},
	{"trailing globstar not the directory itself", []string{"a/**"}, "a", true, false},
	{"globstar inside a segment is a star", []string{"a**b"}, "axyb", false, true},
	{"globstar inside a segment never crosses", []string{"a**b"}, "ax/yb", false, false},
	// TASK-0226: "Other consecutive asterisks are considered regular
	// asterisks" (gitignore(5)), also before a slash; git 2.43 and 2.47 strip the
	// literal prefix "a" and then treats the rest as a leading "**/".
	{"prefixed globstar before a slash is a star", []string{"a**/*/"}, "ab", true, false},
	{"prefixed globstar before a slash needs its segment", []string{"/a**/*b"}, "a b/-", false, false},
	{"prefixed globstar before a slash matches one segment", []string{"a**/*/"}, "ab/c", true, true},
	{"lone globstar matches everything", []string{"**"}, "any/where", false, true},
	{"negation re-includes", []string{"*.yml", "!keep.yml"}, "keep.yml", false, false},
	{"last match wins", []string{"!keep.yml", "*.yml"}, "keep.yml", false, true},
	{"escaped bang is literal", []string{`\!x`}, "!x", false, true},
	{"negation cannot re-include below a denied parent", []string{"config/", "!config/ok.yml"}, "config/ok.yml", false, true},
	{"negating the parent re-includes it", []string{"config/", "!config/"}, "config/ok.yml", false, false},
	{"globstar content with negation", []string{"data/**", "!data/keep"}, "data/keep", false, false},
	{"globstar content keeps the rest", []string{"data/**", "!data/keep"}, "data/other", false, true},
	{"case-sensitive", []string{"Secret"}, "secret", false, false},
	{"bare bang matches nothing", []string{"!"}, "!", false, false},
	{"bare slash matches nothing", []string{"/"}, "a", true, false},
	{"root is never denied", []string{"**"}, ".", true, false},
	{"double trailing slash matches nothing", []string{"a//"}, "a", true, false},
	{"empty middle segment matches nothing", []string{"a//b"}, "a/b", false, false},
	{"escaped slash separates", []string{`a\/b`}, "a/b", false, true},
}

func TestDenylistVectors(t *testing.T) {
	for _, v := range denylistVectors {
		t.Run(v.rule, func(t *testing.T) {
			d, err := CompileDenylist(v.patterns)
			if err != nil {
				t.Fatal(err)
			}
			if got := d.Match(v.path, v.dir); got != v.want {
				t.Fatalf("Match(%q, dir=%v) with %q = %v, want %v", v.path, v.dir, v.patterns, got, v.want)
			}
			if got := referenceMatch(v.patterns, v.path, v.dir); referenceDomain(v.patterns) && asciiName(v.path) && got != v.want {
				t.Fatalf("the reference disagrees with the vector: %v", got)
			}
		})
	}
}

func TestDenylistCompileBounds(t *testing.T) {
	if _, err := CompileDenylist(make([]string, MaxDenylistPatterns)); err != nil {
		t.Fatal(err)
	}
	for name, patterns := range map[string][]string{
		"too many": make([]string, MaxDenylistPatterns+1),
		"too long": {strings.Repeat("a", MaxDenylistPatternBytes+1)},
		"nul":      {"a\x00b"},
		"newline":  {"a\nb"},
		"carriage": {"a\rb"},
	} {
		if _, err := CompileDenylist(patterns); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if d, err := CompileDenylist([]string{strings.Repeat("*", MaxDenylistPatternBytes)}); err != nil || !d.Match("x", false) {
		t.Fatal("a pattern of exactly the maximum length", err)
	}
	for _, patterns := range [][]string{nil, {}, {"", "# comment", "   "}} {
		d, err := CompileDenylist(patterns)
		if err != nil || !d.Empty() || d.Match("a", false) {
			t.Fatal(patterns, err)
		}
	}
	var none *Denylist
	if !none.Empty() || none.Match("a", false) {
		t.Fatal("a nil list denies nothing")
	}
}

// workOf evaluates name like Match and returns the work units spent and
// whether a budget denied it (a nil cursor).
func workOf(d *Denylist, name string, dir bool) (work int, denied, overBudget bool) {
	c := d.root()
	segs := strings.Split(name, "/")
	for i, s := range segs {
		next, den := c.child(s, i < len(segs)-1 || dir)
		if next == nil {
			return 0, den, true
		}
		if den {
			return next.work, true, false
		}
		c = next
	}
	return c.work, false, false
}

func deepPath(segments, bytes int) string {
	seg := strings.Repeat("a", bytes)
	return strings.TrimSuffix(strings.Repeat(seg+"/", segments), "/")
}

// TestDenylistWorstCase bounds the matcher (S-07, review M1): the largest
// plausible lists stay far below the work budget on the longest paths, and
// adversarial lists within the compile limits end within the budget (denied,
// fail closed) instead of burning CPU under the root gate.
func TestDenylistWorstCase(t *testing.T) {
	gen := func(n int, f func(i int) string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = f(i)
		}
		return out
	}
	paths := []string{
		deepPath(64, 63),  // the fs path bound: 4095 bytes, depth 64
		deepPath(128, 63), // the CheckDenied bound: 8191 bytes, depth 128
		deepPath(16, 255), // the longest components
	}
	// Plausible lists: never denied by the budget, at most a few M units.
	for name, list := range map[string][]string{
		"unanchored extensions": gen(256, func(i int) string { return fmt.Sprintf("*.ext%03d", i) }),
		"anchored wildcards":    gen(256, func(i int) string { return fmt.Sprintf("config/plugin%03d/*.yml", i) }),
		"two-star names":        gen(256, func(i int) string { return fmt.Sprintf("*sec%03d*key*", i) }),
		"globstar suffixes":     gen(256, func(i int) string { return fmt.Sprintf("**/cache%03d/**", i) }),
	} {
		d, err := CompileDenylist(list)
		if err != nil {
			t.Fatal(name, err)
		}
		for _, p := range paths {
			work, denied, over := workOf(d, p, false)
			if over || denied || work > denyPathBudget/2 {
				t.Fatalf("%s at %d bytes: work %d, denied %v, over budget %v", name, len(p), work, denied, over)
			}
		}
	}
	// Adversarial lists within the compile limits (16 segments × 256).
	adversarial := map[string][]string{
		"long tails":  gen(256, func(i int) string { return fmt.Sprintf("**/*%sb%03d", strings.Repeat("a", 200), i) }),
		"star chains": gen(256, func(i int) string { return "**/" + strings.Repeat("*a", 250) + fmt.Sprintf("%c", 'b'+i%20) }),
		"globstar grid": gen(256, func(i int) string {
			return strings.TrimSuffix(strings.Repeat(fmt.Sprintf("**/*a%02d*/", i%100), 8), "/")
		}),
	}
	for name, list := range adversarial {
		d, err := CompileDenylist(list)
		if err != nil {
			t.Fatal(name, err)
		}
		for _, p := range paths {
			start := time.Now()
			d.Match(p, false)
			elapsed := time.Since(start)
			work, _, over := workOf(d, p, false)
			if !over && work > denyPathBudget {
				t.Fatalf("%s: work %d beyond the budget without a denial", name, work)
			}
			// About 10 ms on a developer machine; the bound leaves room for
			// the race detector and a loaded CI host.
			if elapsed > 250*time.Millisecond {
				t.Fatalf("%s at %d bytes: one Match took %v", name, len(p), elapsed)
			}
		}
	}
	// A list beyond the segment limit is refused at compile time.
	tooMany := gen(256, func(i int) string { return strings.Repeat(fmt.Sprintf("**/a%d/", i), 9) })
	if _, err := CompileDenylist(tooMany); !errors.Is(err, ErrInvalidArgument) {
		t.Fatal("a list beyond MaxDenylistSegments compiled:", err)
	}
	// Consecutive globstars collapse and still match like one.
	d, err := CompileDenylist([]string{strings.Repeat("**/", 100) + "x", "a/" + strings.Repeat("**/", 100) + "**"})
	if err != nil || !d.Match("p/q/x", false) || !d.Match("x", false) || !d.Match("a/b", false) || d.Match("a", true) {
		t.Fatal("collapsed globstars", err)
	}
}

// TestDenylistBudgetFailsClosed: an evaluation beyond its budget denies.
func TestDenylistBudgetFailsClosed(t *testing.T) {
	list := make([]string, 256)
	for i := range list {
		// A single star before a long tail that fails at its last byte
		// backtracks over every start position of a long name.
		list[i] = fmt.Sprintf("**/*%sb%03d", strings.Repeat("a", 200), i)
	}
	d, err := CompileDenylist(list)
	if err != nil {
		t.Fatal(err)
	}
	p := deepPath(16, 255)
	if _, _, over := workOf(d, p, false); !over {
		t.Fatal("the adversarial list stayed within the budget")
	}
	if !d.Match(p, false) {
		t.Fatal("an evaluation beyond the budget was allowed")
	}
}

// TestDenylistGenerated compares the matcher with the independent
// regexp-based reference on generated patterns and paths.
func TestDenylistGenerated(t *testing.T) {
	rng := newSplitmix(0x7130d15)
	for i := range 20000 {
		patterns := genPatterns(rng)
		name, dir := genPath(rng)
		d, err := CompileDenylist(patterns)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := d.Match(name, dir), referenceMatch(patterns, name, dir); got != want {
			t.Fatalf("case %d: Match(%q, dir=%v) with %q = %v, reference %v", i, name, dir, patterns, got, want)
		}
	}
}

func FuzzDenylist(f *testing.F) {
	for _, v := range denylistVectors {
		f.Add(strings.Join(v.patterns, "\n"), v.path, v.dir)
	}
	// Bypass-shaped seeds (T-R02): aliases, case, traversal-looking names.
	f.Add("config/secret.yml", "config/./secret.yml", false)
	f.Add("config/secret.yml", "Config/secret.yml", false)
	f.Add("secret/", "secret/../secret/x", false)
	f.Add("*.jar\n!*.jar.bak", "plugins/a.jar.bak/x.jar", false)
	f.Add("/**/a", "a", false)
	f.Add("[", "[", false)
	f.Fuzz(func(t *testing.T, patterns, name string, dir bool) {
		lines := strings.Split(patterns, "\n")
		if len(lines) > MaxDenylistPatterns {
			lines = lines[:MaxDenylistPatterns]
		}
		d, err := CompileDenylist(lines)
		if err != nil {
			return
		}
		if validate(name, false, DefaultLimits()) != nil {
			return
		}
		got := d.Match(name, dir)
		if got != d.Match(name, dir) {
			t.Fatal("not deterministic")
		}
		// A denied parent directory denies everything below it.
		segments := strings.Split(name, "/")
		for i := 1; i < len(segments); i++ {
			if d.Match(strings.Join(segments[:i], "/"), true) && !got {
				t.Fatalf("parent %q denied, %q not", strings.Join(segments[:i], "/"), name)
			}
		}
		if referenceDomain(lines) && asciiName(name) {
			if want := referenceMatch(lines, name, dir); got != want {
				t.Fatalf("Match(%q, dir=%v) with %q = %v, reference %v", name, dir, lines, got, want)
			}
		}
	})
}

// referenceDomain: the patterns use only bytes the regexp reference
// translates (no classes, ASCII).
func referenceDomain(patterns []string) bool {
	for _, p := range patterns {
		for i := 0; i < len(p); i++ {
			if c := p[i]; c < 0x20 || c > 0x7e || c == '[' || c == ']' {
				return false
			}
		}
	}
	return true
}

func asciiName(name string) bool {
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] > 0x7e {
			return false
		}
	}
	return true
}

// referenceMatch is an independent implementation of the same gitignore
// rules for class-free ASCII patterns: each pattern becomes one regular
// expression over the whole path.
func referenceMatch(patterns []string, name string, dir bool) bool {
	if name == "" || name == "." {
		return false
	}
	type rx struct {
		re              *regexp.Regexp
		negate, dirOnly bool
	}
	var rules []rx
	for _, p := range patterns {
		// Strip unescaped trailing spaces.
		for strings.HasSuffix(p, " ") {
			n := 0
			for j := len(p) - 2; j >= 0 && p[j] == '\\'; j-- {
				n++
			}
			if n%2 == 1 {
				break
			}
			p = p[:len(p)-1]
		}
		if p == "" || p[0] == '#' {
			continue
		}
		r := rx{}
		if p[0] == '!' {
			r.negate, p = true, p[1:]
		}
		if strings.HasSuffix(p, "/") {
			n := 0
			for j := len(p) - 2; j >= 0 && p[j] == '\\'; j-- {
				n++
			}
			if n%2 == 0 {
				r.dirOnly, p = true, p[:len(p)-1]
			}
		}
		if p == "" {
			continue
		}
		anchored := strings.Contains(p, "/")
		p = strings.TrimPrefix(p, "/")
		if p == "" {
			continue
		}
		// Unescape into (literal?, byte) pairs, then split on '/'.
		type ch struct {
			b   byte
			lit bool
		}
		var chars []ch
		never := false
		for i := 0; i < len(p); i++ {
			if p[i] == '\\' {
				if i+1 == len(p) {
					never = true
					break
				}
				i++
				chars = append(chars, ch{p[i], true})
				continue
			}
			chars = append(chars, ch{p[i], p[i] != '*' && p[i] != '?'})
		}
		if never {
			continue
		}
		var segs [][]ch
		cur := []ch{}
		for _, c := range chars {
			if c.b == '/' {
				segs = append(segs, cur)
				cur = []ch{}
				continue
			}
			cur = append(cur, c)
		}
		segs = append(segs, cur)
		var b strings.Builder
		b.WriteString("^")
		if !anchored {
			b.WriteString("(?:[^/]+/)*")
		}
		for i, s := range segs {
			last := i == len(segs)-1
			globstar := anchored && len(s) == 2 && !s[0].lit && s[0].b == '*' && !s[1].lit && s[1].b == '*'
			switch {
			case globstar && !last:
				b.WriteString("(?:[^/]+/)*")
				continue
			case globstar:
				b.WriteString(".+")
				continue
			}
			for _, c := range s {
				switch {
				case !c.lit && c.b == '*':
					b.WriteString("[^/]*")
				case !c.lit && c.b == '?':
					b.WriteString("[^/]")
				default:
					b.WriteString(regexp.QuoteMeta(string(c.b)))
				}
			}
			if !last {
				b.WriteString("/")
			}
		}
		b.WriteString("$")
		r.re = regexp.MustCompile(b.String())
		rules = append(rules, r)
	}
	excluded := func(p string, isDir bool) bool {
		for i := len(rules) - 1; i >= 0; i-- {
			r := rules[i]
			if r.dirOnly && !isDir {
				continue
			}
			if r.re.MatchString(p) {
				return !r.negate
			}
		}
		return false
	}
	parts := strings.Split(name, "/")
	for i := 1; i <= len(parts); i++ {
		if excluded(strings.Join(parts[:i], "/"), i < len(parts) || dir) {
			return true
		}
	}
	return false
}

// genPatterns returns 1–4 patterns over a small alphabet so that matches
// are frequent; the reference domain excludes classes.
func genPatterns(rng *splitmix) []string {
	atoms := []string{"a", "b", "ab", "*", "?", "a*", "*b", `\*`, "**", "a**", `\ `, " "}
	out := make([]string, 1+rng.IntN(4))
	for i := range out {
		var b strings.Builder
		if rng.IntN(4) == 0 {
			b.WriteString("!")
		}
		if rng.IntN(3) == 0 {
			b.WriteString("/")
		}
		segs := 1 + rng.IntN(3)
		for s := range segs {
			if s > 0 {
				b.WriteString("/")
			}
			b.WriteString(atoms[rng.IntN(len(atoms))])
		}
		if rng.IntN(3) == 0 {
			b.WriteString("/")
		}
		out[i] = b.String()
	}
	return out
}

func genPath(rng *splitmix) (string, bool) {
	names := []string{"a", "b", "ab", "ba", "aa", "x", "a b", "a*", "[a", ":", "]", "-", "1", "z", "[x]"}
	segs := make([]string, 1+rng.IntN(4))
	for i := range segs {
		segs[i] = names[rng.IntN(len(names))]
	}
	return strings.Join(segs, "/"), rng.IntN(2) == 0
}

// splitmix is a deterministic generator for test cases (a 31-bit linear
// congruential generator); the cases need reproducibility, not
// unpredictability.
type splitmix struct{ state int }

func newSplitmix(seed int) *splitmix { return &splitmix{state: seed & 0x7fffffff} }

// IntN returns a value in [0, n), n > 0.
func (r *splitmix) IntN(n int) int {
	r.state = (r.state*1103515245 + 12345) & 0x7fffffff
	return (r.state >> 8) % n
}
