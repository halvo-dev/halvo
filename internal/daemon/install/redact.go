package install

import (
	"sort"
	"strings"
)

// Redacted replaces every hidden value (SPEC-0002 § Redaction, D41).
const Redacted = "[redacted]"

// SegmentBytes is the longest line the install log stores; longer output is
// split there (§ Redaction, Streaming).
const SegmentBytes = 4096

// Redactor replaces every non-empty hidden value, longest first; a replaced
// span is never matched again.
type Redactor struct {
	values  []string // non-empty, unique, longest first
	longest int
}

// NewRedactor takes the values of the spec's redacted_variables.
func NewRedactor(values []string) *Redactor {
	seen := map[string]bool{}
	r := &Redactor{}
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			r.values = append(r.values, v)
			r.longest = max(r.longest, len(v))
		}
	}
	sort.SliceStable(r.values, func(i, j int) bool { return len(r.values[i]) > len(r.values[j]) })
	return r
}

type span struct {
	text     string
	redacted bool
	raw      int // raw input bytes this span stands for
}

// spans redacts text into spans, longest value first.
func (r *Redactor) spans(text string) []span {
	out := []span{{text: text, raw: len(text)}}
	for _, v := range r.values {
		var next []span
		for _, s := range out {
			if s.redacted || len(s.text) < len(v) {
				next = append(next, s)
				continue
			}
			rest := s.text
			for {
				i := strings.Index(rest, v)
				if i < 0 {
					break
				}
				if i > 0 {
					next = append(next, span{text: rest[:i], raw: i})
				}
				next = append(next, span{text: Redacted, redacted: true, raw: len(v)})
				rest = rest[i+len(v):]
			}
			if rest != "" {
				next = append(next, span{text: rest, raw: len(rest)})
			}
		}
		out = next
	}
	return out
}

// Redact redacts one complete string.
func (r *Redactor) Redact(text string) string {
	if len(r.values) == 0 {
		return text
	}
	var b strings.Builder
	for _, s := range r.spans(text) {
		b.WriteString(s.text)
	}
	return b.String()
}

// Lines splits a stream into redacted lines at '\n' and at SegmentBytes. At
// a SegmentBytes split it holds back the last L−1 raw bytes (L = the longest
// hidden value) so a value split across segments is still found. Values
// contain no newline (D19), so no match crosses '\n'.
type Lines struct {
	r       *Redactor
	pending []byte
	emit    func(line string) error
}

// NewLines emits every complete redacted line through emit.
func (r *Redactor) NewLines(emit func(string) error) *Lines { return &Lines{r: r, emit: emit} }

// Write feeds raw output.
func (l *Lines) Write(p []byte) (int, error) {
	for _, c := range p {
		if c == '\n' {
			line := string(l.pending)
			l.pending = l.pending[:0]
			if err := l.emit(l.r.Redact(line)); err != nil {
				return 0, err
			}
			continue
		}
		l.pending = append(l.pending, c)
		if len(l.pending) >= SegmentBytes+max(l.r.longest-1, 0) {
			if err := l.split(); err != nil {
				return 0, err
			}
		}
	}
	return len(p), nil
}

// split emits a segment of the pending bytes and keeps the last L−1 raw
// bytes, or more if the cut would fall inside a replaced value.
func (l *Lines) split() error {
	keep := max(l.r.longest-1, 0)
	cut := len(l.pending) - keep
	var b strings.Builder
	consumed := 0
	for _, s := range l.r.spans(string(l.pending)) {
		if consumed >= cut {
			break
		}
		if !s.redacted && consumed+s.raw > cut {
			b.WriteString(s.text[:cut-consumed])
			consumed = cut
			break
		}
		b.WriteString(s.text)
		consumed += s.raw
	}
	l.pending = append(l.pending[:0], l.pending[consumed:]...)
	return l.emit(b.String())
}

// Close emits the rest of the stream as a final line.
func (l *Lines) Close() error {
	if len(l.pending) == 0 {
		return nil
	}
	line := string(l.pending)
	l.pending = nil
	return l.emit(l.r.Redact(line))
}
