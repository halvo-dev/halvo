package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// The limits of a request (D22, S-07).
const (
	maxBody      = 1 << 20
	maxWriteBody = 4 << 20 // the file of files/write, as natively
	maxQuery     = 8 << 10
	maxDepth     = 32
	maxKeys      = 1000
)

// input is a body or a query as a tree of map[string]any, []any, string,
// json.Number, bool and nil. It can hold a password, so it never prints.
type input struct{ value any }

const redacted = "[redacted]"

func (input) String() string               { return redacted }
func (input) GoString() string             { return redacted }
func (input) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, redacted) }
func (input) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (input) MarshalText() ([]byte, error) { return []byte(redacted), nil }

var errMalformed = fail(apierrors.BadRequest, compat.ConditionMalformedJson, compat.ErrorValues{})

// readBody reads the body of a route that takes fields: JSON or a form. No
// body is an empty one.
func readBody(header http.Header, body io.Reader) (input, error) {
	raw, err := io.ReadAll(body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) || problem.CodeOf(err) == apierrors.RateLimited {
			return input{}, err
		}
		return input{}, problem.Wrap(apierrors.BadRequest, err)
	}
	if len(raw) == 0 {
		return input{map[string]any{}}, nil
	}
	media, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	switch {
	case err != nil:
		return input{}, problem.New(apierrors.BadRequest, "")
	case strings.HasSuffix(media, "/json"), strings.HasSuffix(media, "+json"):
		return parseJSON(raw)
	case media == "application/x-www-form-urlencoded":
		tree, err := parseForm(string(raw))
		return input{tree}, err
	}
	return input{}, problem.New(apierrors.BadRequest, "")
}

// parseJSON reads one JSON object. A list is the empty object of a client in
// PHP, which cannot tell the two apart.
func parseJSON(raw []byte) (input, error) {
	if err := strictjson.Check(raw, strictjson.Limits{MaxBytes: maxWriteBody, MaxDepth: maxDepth}); err != nil {
		return input{}, errMalformed
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		return input{}, errMalformed
	}
	if list, ok := tree.([]any); ok && len(list) == 0 {
		tree = map[string]any{}
	}
	if _, ok := tree.(map[string]any); !ok || countKeys(tree) > maxKeys {
		return input{}, errMalformed
	}
	return input{tree}, nil
}

func countKeys(value any) int {
	n := 0
	switch v := value.(type) {
	case map[string]any:
		n = len(v)
		for _, member := range v {
			n += countKeys(member)
		}
	case []any:
		for _, element := range v {
			n += countKeys(element)
		}
	}
	return n
}

// pair is one parameter of a query or a form: its name, the keys in brackets
// behind it, and its value.
type pair struct {
	name  string
	keys  []string
	value string
}

// parsePairs splits a query or a form the way PHP reads it: a[b][]=c. An
// escape that is none stays as it is.
func parsePairs(raw string) ([]pair, error) {
	var out []pair
	for part := range strings.SplitSeq(raw, "&") {
		if part == "" {
			continue
		}
		key, value, _ := strings.Cut(part, "=")
		p := pair{name: unescape(key), value: unescape(value)}
		if name, rest, ok := strings.Cut(p.name, "["); ok && name != "" && strings.HasSuffix(rest, "]") {
			p.name, p.keys = name, strings.Split(strings.TrimSuffix(rest, "]"), "][")
		}
		if p.name == "" {
			continue
		}
		out = append(out, p)
		if len(out) > maxKeys || len(p.keys) >= maxDepth {
			return nil, problem.New(apierrors.BadRequest, "")
		}
	}
	return out, nil
}

func unescape(text string) string {
	if plain, err := url.QueryUnescape(text); err == nil {
		return plain
	}
	return text
}

// parseForm reads a form or a query as a tree. A key without a text in its
// brackets is the next element of a list; a later value replaces an earlier
// one with the same key.
func parseForm(raw string) (map[string]any, error) {
	pairs, err := parsePairs(raw)
	if err != nil {
		return nil, err
	}
	root := map[string]any{}
	for _, p := range pairs {
		at, key := root, p.name
		for _, next := range p.keys {
			inner, ok := at[key].(map[string]any)
			if !ok {
				inner = map[string]any{}
				at[key] = inner
			}
			if at, key = inner, next; key == "" {
				key = nextIndex(inner)
			}
		}
		at[key] = p.value
	}
	return root, nil
}

func nextIndex(list map[string]any) string {
	next := len(list)
	for {
		key := strconv.Itoa(next)
		if _, taken := list[key]; !taken {
			return key
		}
		next++
	}
}

// listOf returns value as a list. An object whose keys are numbers is one too:
// a form has no other, and PHP writes a list with a gap this way.
func listOf(value any) ([]any, bool) {
	if list, ok := value.([]any); ok {
		return list, true
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}
	indexes := make([]int, 0, len(object))
	for key := range object {
		i, err := strconv.Atoi(key)
		if err != nil || i < 0 || strconv.Itoa(i) != key {
			return nil, false
		}
		indexes = append(indexes, i)
	}
	slices.Sort(indexes)
	list := make([]any, len(indexes))
	for i, index := range indexes {
		list[i] = object[strconv.Itoa(index)]
	}
	return list, true
}

// objectOf returns value as an object; the empty list is the empty one.
func objectOf(value any) (map[string]any, bool) {
	if list, ok := value.([]any); ok && len(list) == 0 {
		return map[string]any{}, true
	}
	object, ok := value.(map[string]any)
	return object, ok
}

// clean removes the spaces around every text and makes an empty one null, as
// the other panels do before they look at a request. rule.clean leaves out the
// texts whose spaces count.
func clean(value any) any {
	switch v := value.(type) {
	case string:
		if v = strings.TrimSpace(v); v == "" {
			return nil
		}
		return v
	case map[string]any:
		out := maps.Clone(v)
		for key, member := range out {
			out[key] = clean(member)
		}
		return out
	case []any:
		out := slices.Clone(v)
		for i, element := range out {
			out[i] = clean(element)
		}
		return out
	}
	return value
}
