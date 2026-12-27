package main

import (
	"fmt"
	"slices"
	"strings"
)

// icuArgs returns the argument names of an ICU MessageFormat message as
// lingui compiles it ({name}, {0}, {count, plural, one {…} other {…}}),
// nested select and plural branches included. Apostrophe quoting follows
// ICU: a doubled apostrophe is a literal one and an apostrophe before a
// brace starts a quoted run. A plural whose "other" form shows its number is
// listed once more as "name #"; the form for one ("a file") needs none.
func icuArgs(msg string) ([]string, error) {
	out := map[string]bool{}
	p := icuParser{s: msg}
	if err := p.message(out, 0); err != nil {
		return nil, err
	}
	if p.i < len(p.s) {
		return nil, fmt.Errorf("unbalanced } at %d", p.i)
	}
	names := make([]string, 0, len(out))
	for n := range out {
		names = append(names, n)
	}
	slices.Sort(names)
	return names, nil
}

type icuParser struct {
	s string
	i int
	// numbers counts the "#" outside quotes read so far, and the arguments by
	// name: {count} in a plural of count is the same number.
	numbers int
	seen    map[string]int
}

// message reads text and arguments until the closing } of a nested
// message (depth > 0) or the end.
func (p *icuParser) message(out map[string]bool, depth int) error {
	for p.i < len(p.s) {
		switch ch := p.s[p.i]; ch {
		case '\'':
			p.i++
			if p.i < len(p.s) && p.s[p.i] == '\'' {
				p.i++
				continue
			}
			if p.i < len(p.s) && (p.s[p.i] == '{' || p.s[p.i] == '}') {
				end := strings.IndexByte(p.s[p.i:], '\'')
				if end < 0 {
					p.i = len(p.s)
				} else {
					p.i += end + 1
				}
			}
		case '{':
			p.i++
			if err := p.argument(out, depth); err != nil {
				return err
			}
		case '}':
			if depth == 0 {
				return nil
			}
			p.i++
			return nil
		default:
			if ch == '#' {
				p.numbers++
			}
			p.i++
		}
	}
	if depth > 0 {
		return fmt.Errorf("unclosed {")
	}
	return nil
}

func (p *icuParser) skipSpace() {
	for p.i < len(p.s) && strings.IndexByte(" \t\n\r", p.s[p.i]) >= 0 {
		p.i++
	}
}

// word reads up to the next ',', '{' or '}'.
func (p *icuParser) word() string {
	start := p.i
	for p.i < len(p.s) && strings.IndexByte(",{}", p.s[p.i]) < 0 {
		p.i++
	}
	return strings.TrimSpace(p.s[start:p.i])
}

// argument reads one {name[, type[, style]]} after its opening brace.
func (p *icuParser) argument(out map[string]bool, depth int) error {
	name := p.word()
	if name == "" || strings.ContainsAny(name, " \t\n") {
		return fmt.Errorf("invalid argument name %q", name)
	}
	out[name] = true
	if p.seen == nil {
		p.seen = map[string]int{}
	}
	p.seen[name]++
	if p.i >= len(p.s) {
		return fmt.Errorf("unclosed argument %q", name)
	}
	if p.s[p.i] == '}' {
		p.i++
		return nil
	}
	if p.s[p.i] != ',' {
		return fmt.Errorf("unexpected %q in argument %q", p.s[p.i], name)
	}
	p.i++
	typ := p.word()
	if p.i >= len(p.s) {
		return fmt.Errorf("unclosed argument %q", name)
	}
	switch typ {
	case "plural", "select", "selectordinal":
		if p.s[p.i] != ',' {
			return fmt.Errorf("argument %q: %s without cases", name, typ)
		}
		p.i++
		for {
			p.skipSpace()
			if p.i >= len(p.s) {
				return fmt.Errorf("unclosed argument %q", name)
			}
			if p.s[p.i] == '}' {
				p.i++
				return nil
			}
			sel := p.word()
			if sel == "" || p.i >= len(p.s) || p.s[p.i] != '{' {
				return fmt.Errorf("argument %q: case without a message", name)
			}
			p.i++
			before := p.numbers + p.seen[name]
			if err := p.message(out, depth+1); err != nil {
				return err
			}
			if typ != "select" && sel == "other" && p.numbers+p.seen[name] > before {
				out[name+" #"] = true
			}
		}
	default:
		// number, date, time with an optional simple style.
		end := strings.IndexByte(p.s[p.i:], '}')
		if end < 0 {
			return fmt.Errorf("unclosed argument %q", name)
		}
		p.i += end + 1
		return nil
	}
}
