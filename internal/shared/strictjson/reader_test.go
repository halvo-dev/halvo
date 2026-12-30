package strictjson_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/halvo/halvo/internal/shared/strictjson"
)

// walk reads a whole document token by token, or with every member and
// element of the outermost value at once, and returns what it saw.
func walk(d *strictjson.Decoder, values bool) (string, error) {
	var seen strings.Builder
	depth := 0
	for {
		var got any
		var err error
		if values && depth == 1 && d.More() {
			var raw json.RawMessage
			raw, err = d.Value()
			got = string(raw)
		} else {
			got, err = d.Token()
		}
		if err != nil {
			return seen.String(), err
		}
		fmt.Fprintf(&seen, "%T %v\n", got, got)
		switch got {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return seen.String(), d.End()
		}
	}
}

// class is the class of a rejection, or the error itself.
func class(err error) error {
	if e, ok := errors.AsType[*strictjson.Error](err); ok {
		return e.Class
	}
	return err
}

// same reports a difference between NewReader and NewDecoder for a document.
func same(t *testing.T, name, document string, l strictjson.Limits) {
	t.Helper()
	sources := map[string]func(io.Reader) io.Reader{
		"whole":       func(r io.Reader) io.Reader { return r },
		"bytes":       iotest.OneByteReader,
		"half":        iotest.HalfReader,
		"data at EOF": iotest.DataErrReader,
	}
	for how, source := range sources {
		for _, values := range []bool{false, true} {
			d, err := strictjson.NewDecoder([]byte(document), l)
			if err != nil {
				t.Fatal(err)
			}
			want, wantErr := walk(d, values)
			d, err = strictjson.NewReader(source(strings.NewReader(document)), 1<<20, l)
			if err != nil {
				t.Fatal(err)
			}
			got, gotErr := walk(d, values)
			if got != want || class(gotErr) != class(wantErr) { //nolint:errorlint // the classes themselves
				t.Errorf("%s, %s, values %v: %v after\n%s, want %v after\n%s", name, how, values, gotErr, got, wantErr, want)
			}
		}
	}
}

// A stream is judged as the same bytes in memory are, however they arrive.
//
// Task: TASK-0698 AC-01 (S-07)
func TestReaderIsAsStrict(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want error
	}{
		"every kind":          {` {"s":"a\u00e9","n":-1.5e3,"t":true,"f":false,"z":null,"a":[],"o":{"a":1}} ` + "\n", nil},
		"a number alone":      {`12345`, nil},
		"same name elsewhere": {`{"a":{"a":1},"b":[{"a":1},{"a":1}]}`, nil},
		"depth at the limit":  {`{"a":{"b":[1]}}`, nil},
		"too deep":            {`{"a":{"b":[[1]]}}`, strictjson.ErrTooDeep},
		"duplicate":           {`{"a":1,"a":2}`, strictjson.ErrDuplicate},
		"duplicate nested":    {`{"x":[{"a":1,"a":1}]}`, strictjson.ErrDuplicate},
		"duplicate by escape": {`{"a":1,"\u0061":2}`, strictjson.ErrDuplicate},
		"lone surrogate":      {`{"a":"\ud800"}`, strictjson.ErrSyntax},
		"invalid UTF-8":       {"{\"a\":\"\xff\"}", strictjson.ErrSyntax},
		"invalid UTF-8 name":  {"{\"\xff\":1}", strictjson.ErrSyntax},
		"bad number":          {`{"a":01}`, strictjson.ErrSyntax},
		"trailing value":      {`{} {}`, strictjson.ErrTrailing},
		"trailing garbage":    {`{}x`, strictjson.ErrTrailing},
		"cut in a value":      {`{"a":"x`, strictjson.ErrSyntax},
		"cut in an object":    {`{"a":1`, strictjson.ErrSyntax},
		"wrong end":           {`[1}`, strictjson.ErrSyntax},
		"nothing":             {``, strictjson.ErrSyntax},
	} {
		same(t, name, tc.in, strictjson.Limits{MaxDepth: 3})
		d, err := strictjson.NewReader(strings.NewReader(tc.in), 1<<20, strictjson.Limits{MaxDepth: 3})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = walk(d, false); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	for _, bad := range []struct{ value, depth int }{{0, 1}, {-1, 1}, {1, 0}} {
		if _, err := strictjson.NewReader(strings.NewReader(`{}`), bad.value, strictjson.Limits{MaxDepth: bad.depth}); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

// The bounds are exact.
//
// Task: TASK-0698 AC-01 (S-07)
func TestReaderBounds(t *testing.T) {
	x := func(n int) string { return strings.Repeat("x", n) }
	space := func(n int) string { return strings.Repeat(" ", n) }
	for name, tc := range map[string]struct {
		in       string
		maxBytes int
		ok       bool
	}{
		"a string at the limit":         {`"` + x(998) + `"`, 0, true},
		"a longer string":               {`"` + x(999) + `"`, 0, false},
		"a number at the limit":         {strings.Repeat("1", 1000), 0, true},
		"a longer number":               {strings.Repeat("1", 1001), 0, false},
		"white space at the limit":      {space(999) + `1`, 0, true},
		"more white space":              {space(1000) + `1`, 0, false},
		"white space at the end":        {`[]` + space(1000), 0, true},
		"more white space at the end":   {`[]` + space(1001), 0, false},
		"many values":                   {`[` + strings.Repeat(`"`+x(900)+`",`, 100) + `1]`, 0, true},
		"a longer element":              {`["` + x(999) + `"]`, 0, false},
		"a name at the limit":           {`{"` + x(1000-64) + `":1}`, 0, true},
		"a longer name":                 {`{"` + x(1000-63) + `":1}`, 0, false},
		"names of closed objects":       {`[` + strings.Repeat(`{"`+x(900)+`":1},`, 100) + `1]`, 0, true},
		"names of open objects":         {`{"` + x(600) + `":{"` + x(600) + `":1}}`, 0, false},
		"names after a closed object":   {`{"` + x(400) + `":{"` + x(400) + `":1},"` + x(401) + `":1}`, 0, true},
		"the whole stream at its limit": {`[1,2,3]`, 7, true},
		"a longer stream":               {`[1,2,3] `, 7, false},
	} {
		for how, source := range map[string]io.Reader{"whole": strings.NewReader(tc.in), "bytes": iotest.OneByteReader(strings.NewReader(tc.in))} {
			d, err := strictjson.NewReader(source, 1000, strictjson.Limits{MaxBytes: tc.maxBytes, MaxDepth: 5})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := walk(d, false); tc.ok && err != nil || !tc.ok && !errors.Is(err, strictjson.ErrTooLarge) {
				t.Errorf("%s, %s: %v", name, how, err)
			}
		}
	}

	// The same with whole values, of 1000 bytes with their separator.
	for name, tc := range map[string]struct {
		in string
		ok bool
	}{
		"at the limit":                  {`[["` + x(400) + `","` + x(593) + `"],["` + x(400) + `","` + x(592) + `"]]`, true},
		"longer":                        {`[["` + x(400) + `","` + x(594) + `"]]`, false},
		"longer with its separator":     {`[1,["` + x(400) + `","` + x(593) + `"]]`, false},
		"white space before the next":   {`["` + x(900) + `"` + space(900) + `,1` + space(900) + `]`, true},
		"names":                         {`{"` + x(400) + `":1,"` + x(401) + `":1}`, true},
		"more names":                    {`{"` + x(400) + `":1,"` + x(500) + `":1}`, false},
		"names of an object in a value": {`{"a":{"` + x(400) + `":1,"` + x(500) + `":1}}`, true},
	} {
		d, err := strictjson.NewReader(iotest.OneByteReader(strings.NewReader(tc.in)), 1000, strictjson.Limits{MaxDepth: 5})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := walk(d, true); tc.ok && err != nil || !tc.ok && !errors.Is(err, strictjson.ErrTooLarge) {
			t.Errorf("values, %s: %v", name, err)
		}
	}

	// After an error everything returns it.
	d, _ := strictjson.NewReader(strings.NewReader(`[["`+x(1000)+`"]]`), 1000, strictjson.Limits{MaxDepth: 5})
	_, _ = d.Token()
	if v, err := d.Value(); v != nil || !errors.Is(err, strictjson.ErrTooLarge) {
		t.Errorf("a longer value: %d bytes, %v", len(v), err)
	}
	if _, err := d.Token(); d.More() || !errors.Is(err, strictjson.ErrTooLarge) || !errors.Is(d.End(), strictjson.ErrTooLarge) {
		t.Errorf("after it: %v", err)
	}
}

// endless gives a start and then the same bytes for ever.
type endless struct {
	start, again string
	n            int // for %d in again
	rest         string
	read         int
}

func (e *endless) Read(p []byte) (int, error) {
	if e.rest == "" {
		if e.rest, e.start = e.start, ""; e.rest == "" {
			e.rest = e.again
			if strings.Contains(e.again, "%d") {
				e.rest = fmt.Sprintf(e.again, e.n)
				e.n++
			}
		}
	}
	n := copy(p, e.rest)
	e.rest = e.rest[n:]
	e.read += n
	return n, nil
}

// A source that never ends costs a multiple of maxValue at most, whatever it
// repeats.
//
// Task: TASK-0698 AC-03 (S-07)
func TestAttackReaderEndlessSources(t *testing.T) {
	const maxValue = 64 << 10
	for name, tc := range map[string]struct {
		start, again string
		reads        int // at most, 0 for a source that is only bounded by its reader
	}{
		"a string":             {`["`, `xxxxxxxxxxxxxxxx`, 2 * maxValue},
		"a name":               {`{"`, `xxxxxxxxxxxxxxxx`, 2 * maxValue},
		"a number":             {`[1`, `1111111111111111`, 2 * maxValue},
		"white space":          {`[`, ` `, 2 * maxValue},
		"white space at first": {``, "\n", 2 * maxValue},
		"white space after it": {`[]`, "\t", 2 * maxValue},
		"names":                {`{"a":1`, `,"n%d":1`, 64 * maxValue},
		"arrays":               {``, `[`, 2 * maxValue},
		"objects":              {``, `{"a":`, 2 * maxValue},
	} {
		source := &endless{start: tc.start, again: tc.again}
		d, err := strictjson.NewReader(source, maxValue, strictjson.Limits{MaxDepth: 32})
		if err != nil {
			t.Fatal(err)
		}
		for err == nil {
			if tok, e := d.Token(); e != nil {
				err = e
			} else if tok == json.Delim(']') {
				err = d.End()
			}
		}
		if want := map[string]error{"arrays": strictjson.ErrTooDeep, "objects": strictjson.ErrTooDeep}[name]; want != nil && !errors.Is(err, want) || want == nil && !errors.Is(err, strictjson.ErrTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
		if source.read > tc.reads {
			t.Errorf("%s: %d bytes read", name, source.read)
		}
	}

	// Many small elements go on for as long as the caller wants. 8 MiB of
	// them, read one at a time, leave nothing behind.
	source := &endless{start: `[1`, again: `,{"name":"abcdefgh","size":1}`}
	d, err := strictjson.NewReader(source, maxValue, strictjson.Limits{MaxDepth: 32})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = d.Token()
	heap := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc) //nolint:gosec // size of a heap
	}
	before := heap()
	for source.read < 8<<20 {
		if _, err := d.Value(); err != nil {
			t.Fatal(err)
		}
	}
	if more := heap() - before; more > 4*maxValue {
		t.Errorf("%d bytes more", more)
	}
	runtime.KeepAlive(d)
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

type source func([]byte) (int, error)

func (s source) Read(p []byte) (int, error) { return s(p) }

type odd struct{ error }

func (o odd) Unwrap() error { return o.error }

// An error of the source is never taken for the end or for bad JSON, wherever
// it comes.
//
// Task: TASK-0698 AC-01 (S-07)
func TestReaderKeepsTheErrorOfTheSource(t *testing.T) {
	const document = ` {"a":[1,"x",{"b":null}],"c":12} `
	for _, gone := range []error{errors.New("gone"), io.ErrUnexpectedEOF, odd{io.EOF}} {
		for cut := range len(document) + 1 {
			for _, values := range []bool{false, true} {
				for how, source := range map[string]io.Reader{
					"after":     io.MultiReader(strings.NewReader(document[:cut]), failing{gone}),
					"with data": iotest.DataErrReader(io.MultiReader(strings.NewReader(document[:cut]), failing{gone})),
				} {
					d, err := strictjson.NewReader(source, 1000, strictjson.Limits{MaxDepth: 5})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := walk(d, values); err != gone { //nolint:errorlint // the error itself
						t.Errorf("%v %s %q: %v", gone, how, document[:cut], err)
					}
					if d.End() != gone { //nolint:errorlint // the error itself
						t.Errorf("%v %s %q: another error later", gone, how, document[:cut])
					}
				}
			}
		}
	}
	// It counts also when the source goes on after it.
	parts := []string{`[1`, `,2`, `]`}
	d, _ := strictjson.NewReader(source(func(p []byte) (int, error) {
		if len(parts) == 0 {
			return 0, io.EOF
		}
		n := copy(p, parts[0])
		if parts = parts[1:]; len(parts) == 1 {
			return n, io.ErrUnexpectedEOF
		}
		return n, nil
	}), 1000, strictjson.Limits{MaxDepth: 5})
	if seen, err := walk(d, false); err != io.ErrUnexpectedEOF { //nolint:errorlint // the error itself
		t.Errorf("a source that goes on after an error: %v after %s", err, seen)
	}
	d, _ = strictjson.NewReader(iotest.ErrReader(nil), 1000, strictjson.Limits{MaxDepth: 5})
	if _, err := d.Token(); !errors.Is(err, io.ErrNoProgress) {
		t.Errorf("a source that gives nothing: %v", err)
	}
}

// sameWithLittle reports a verdict of a reader with a small bound that is
// neither that of the same bytes in memory nor that something is too large.
func sameWithLittle(t *testing.T, document string, maxValue int, l strictjson.Limits) {
	t.Helper()
	for _, values := range []bool{false, true} {
		d, _ := strictjson.NewDecoder([]byte(document), l)
		want, wantErr := walk(d, values)
		d, _ = strictjson.NewReader(iotest.HalfReader(strings.NewReader(document)), maxValue, l)
		got, gotErr := walk(d, values)
		if errors.Is(gotErr, strictjson.ErrTooLarge) {
			want, wantErr = want[:min(len(want), len(got))], gotErr
		}
		if got != want || class(gotErr) != class(wantErr) { //nolint:errorlint // the classes themselves
			t.Fatalf("%d for %q: %v after %s, want %v after %s", maxValue, document, gotErr, got, wantErr, want)
		}
	}
}
