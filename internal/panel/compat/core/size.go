package core

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/compat"
)

// maxAnswerBytes bounds one answer (S-07). Most lists of an application route
// have no pages upstream, and an included resource is in the answer again
// under every item that has it: 5,000 allocations with the allocations of
// their node are 25 million.
const maxAnswerBytes = 32 << 20

// Count adds the size of what a handler has loaded for its answer and refuses
// it with 400 when it is more than an answer can have. A handler calls it
// while it loads, before the rest is in memory, for everything that no other
// limit bounds. The API measures the answer itself, see answerFits.
//
// The refusal of a request that has changed something would be a lie, and the
// client would send it again. So a write is only refused the relationships that
// it asked for, which Relate then leaves out; what it changed is one resource,
// and that has the limits of its fields.
func (c *Call) Count(bytes int) error {
	if c.writes() && !c.optional {
		return nil
	}
	if c.loaded += bytes; c.loaded > c.maxAnswer {
		return errListTooLarge
	}
	if c.loaded > early && !c.writes() && !c.place.now() {
		return errNoPlace
	}
	return nil
}

// errNoPlace ends a read whose answer needs a place while none is free. The
// API waits for one and calls the handler again; no client sees it.
var errNoPlace = errors.New("compat: no place for a large answer")

// takePlace takes the place of a large answer. A read that gets none starts
// again. A write has changed something, so it waits here, and is answered also
// without a place.
func (c *Call) takePlace(ctx context.Context) bool {
	if c.writes() {
		_ = c.place.wait(ctx)
		return true
	}
	return c.place.now()
}

// CountItems is Count for n values of type T, without what they point to.
func CountItems[T any](c *Call, n int) error {
	return c.Count(n * int(reflect.TypeFor[T]().Size()))
}

// answerFits reports whether the answer v has at most limit bytes. It adds up
// what compat.Encode would write, without writing it, and stops at the limit:
// a value that is in the answer a thousand times is in memory only once before
// it is encoded.
func answerFits(d compat.Dialect, v any, limit int) bool {
	m := measure{dialect: d, left: limit, columns: map[reflect.Type][]column{}}
	m.value(reflect.ValueOf(v), column{})
	return m.left >= 0
}

// withoutIncludes is the answer to a write without the relationships that the
// request asked for. Those that are always there stay.
func withoutIncludes(resource string, body any) any {
	if len(compat.Includes(resource)) == 0 {
		return body
	}
	out := reflect.New(reflect.TypeOf(body)).Elem()
	out.Set(reflect.ValueOf(body))
	all := out.FieldByName("Attributes").FieldByName("Relationships")
	target := all
	if all.Kind() == reflect.Pointer {
		if all.IsNil() {
			return body
		}
		target = reflect.New(all.Type().Elem()).Elem()
		target.Set(all.Elem())
		all.Set(target.Addr())
	}
	for _, include := range compat.Includes(resource) {
		for i := range target.NumField() {
			name, _, _ := strings.Cut(target.Type().Field(i).Tag.Get("compat"), ",")
			if name == include.Name && !include.Default {
				target.Field(i).SetZero()
			}
		}
	}
	if all.Kind() == reflect.Pointer && target.IsZero() {
		all.SetZero()
	}
	return out.Interface()
}

type measure struct {
	dialect compat.Dialect
	left    int
	columns map[reflect.Type][]column
}

// column is what the compat tag of a struct field says about its size. The
// one field of a compat.Relation has no tag and no name.
type column struct {
	index                     int
	name                      string
	optional, nullable, micro bool
	fixed                     int // the size of a value that is always the same
}

// The sizes of null, of the null_resource and of a time with its quotes.
const (
	nullSize         = len(`null`)
	nullResourceSize = len(`{"object":"null_resource","attributes":null}`)
	atomTimeSize     = len(`"2006-01-02T15:04:05+00:00"`)
	microTimeSize    = len(`"2006-01-02T15:04:05.000000Z"`)
)

var (
	emptyArrayType = reflect.TypeFor[compat.EmptyArray]()
	secretType     = reflect.TypeFor[compat.Secret]()
	timeType       = reflect.TypeFor[time.Time]()
	freeType       = reflect.TypeFor[map[string]any]()
)

func (m *measure) columnsOf(t reflect.Type) []column {
	if known, ok := m.columns[t]; ok {
		return known
	}
	var out []column
	for i := range t.NumField() {
		tag, tagged := t.Field(i).Tag.Lookup("compat")
		name, options, _ := strings.Cut(tag, ",")
		c, shown := column{index: i, name: name}, true
		for option := range strings.SplitSeq(options, ",") {
			switch key, value, _ := strings.Cut(option, "="); key {
			case "pterodactyl":
				shown = m.dialect == compat.Pterodactyl
			case "pelican":
				shown = m.dialect == compat.Pelican
			case "optional":
				c.optional = true
			case "nullable":
				c.nullable = true
			case "micro":
				c.micro = true
			case "null":
				c.fixed = nullResourceSize
			case "const":
				c.fixed = textSize(value)
			}
		}
		if shown && (tagged || t.Field(i).IsExported()) {
			out = append(out, c)
		}
	}
	m.columns[t] = out
	return out
}

func (m *measure) value(v reflect.Value, c column) {
	if m.left < 0 || !v.IsValid() {
		return
	}
	// Interface copies its value, so it is only for the few that need it.
	switch v.Type() {
	case emptyArrayType:
		m.left -= len(`[]`)
		return
	case secretType:
		m.left -= textSize(v.Interface().(compat.Secret).Reveal()) //nolint:forcetypeassert // its type
		return
	case timeType:
		if m.left -= atomTimeSize; c.micro {
			m.left -= microTimeSize - atomTimeSize
		}
		return
	case freeType:
		m.free(v.Interface().(map[string]any), c.nullable) //nolint:forcetypeassert // its type
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		switch {
		case !v.IsNil():
			m.value(v.Elem(), c)
		case c.nullable:
			m.left -= nullSize
		default:
			m.left -= nullResourceSize
		}
	case reflect.Struct:
		m.object(v)
	case reflect.Slice:
		m.left -= max(v.Len()+1, len(`[]`)) // the brackets and the commas
		for i := 0; i < v.Len() && m.left >= 0; i++ {
			m.value(v.Index(i), column{})
		}
	case reflect.Map:
		if v.IsNil() && c.nullable {
			m.left -= nullSize
			return
		}
		m.left -= max(v.Len()+1, len(`{}`))
		for key, value := range v.Seq2() {
			m.left -= textSize(key.String()) + len(`:`)
			if m.value(value, column{}); m.left < 0 {
				return
			}
		}
	case reflect.String:
		m.left -= textSize(v.String())
	case reflect.Bool:
		if m.left -= len(`false`); v.Bool() {
			m.left++
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		var digits [20]byte
		m.left -= len(strconv.AppendInt(digits[:0], v.Int(), 10))
	default:
		m.json(v.Interface())
	}
}

func (m *measure) object(v reflect.Value) {
	columns := m.columnsOf(v.Type())
	if len(columns) == 1 && columns[0].name == "" { // a compat.Relation
		m.value(v.Field(columns[0].index), column{})
		return
	}
	shown := 0
	for _, c := range columns {
		value := v.Field(c.index)
		if c.optional && value.IsZero() {
			continue
		}
		shown++
		if m.left -= len(c.name) + len(`"":`) + c.fixed; c.fixed == 0 {
			m.value(value, c)
		}
	}
	m.left -= max(shown+1, len(`{}`))
}

// free measures an object whose members no contract names.
func (m *measure) free(value map[string]any, nullable bool) {
	switch {
	case len(value) > 0:
		m.json(value)
	case value == nil && nullable:
		m.left -= nullSize
	default:
		m.left -= len(`{}`)
	}
}

func (m *measure) json(v any) {
	var out counter
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(v) == nil { // compat.Encode reports the error
		m.left -= int(out) - len("\n")
	}
}

// counter counts what is written to it.
type counter int

func (c *counter) Write(p []byte) (int, error) {
	*c += counter(len(p))
	return len(p), nil
}

// textSize is the size of s as encoding/json writes it.
func textSize(s string) int {
	const short, long = len(`\n`), len(`\u0000`)
	size := len(`""`)
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			switch i++; {
			case b == '"', b == '\\', slices.Contains([]byte("\b\f\n\r\t"), b):
				size += short
			case b < ' ':
				size += long
			default:
				size++
			}
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if i += n; r == '\u2028' || r == '\u2029' {
			size += long
		} else {
			size += utf8.RuneLen(r) // a broken character becomes U+FFFD
		}
	}
	return size
}
