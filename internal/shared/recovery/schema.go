package recovery

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"sync"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/backup"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// fileSchema validates a document against one of the closed contracts/backup
// schemas at run time. tools/gen admits only a small JSON Schema subset
// (closed objects with every property required, bounded arrays, strings and
// integers, const, enum, pattern); this checker implements exactly that
// subset, so a document accepted here is accepted by the contract fixtures'
// validator and vice versa. Errors never contain document content.
type fileSchema struct {
	root  map[string]any
	once  sync.Once
	regex sync.Map // pattern → *regexp.Regexp
	err   error
}

var (
	profileSchema        = &fileSchema{}
	profileContentSchema = &fileSchema{}
	errSchema            = errors.New("recovery: document does not match its schema")
)

func (s *fileSchema) load(source string) error {
	s.once.Do(func() {
		s.err = json.Unmarshal([]byte(source), &s.root)
	})
	return s.err
}

// check validates data (already bounded by the caller) against the schema.
func (s *fileSchema) check(source string, data []byte, maxBytes, maxDepth int) error {
	if err := s.load(source); err != nil {
		return err
	}
	if len(data) > maxBytes || !utf8.Valid(data) {
		return errSchema
	}
	if err := strictjson.CheckObject(data, strictjson.Limits{MaxBytes: maxBytes, MaxDepth: maxDepth}); err != nil {
		return errSchema
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return errSchema
	}
	return s.value(s.root, v)
}

func (s *fileSchema) pattern(p string) (*regexp.Regexp, error) {
	if re, ok := s.regex.Load(p); ok {
		return re.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(p)
	if err != nil {
		return nil, err
	}
	s.regex.Store(p, re)
	return re, nil
}

func schemaTypes(schema map[string]any) []string {
	switch t := schema["type"].(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func bound(schema map[string]any, key string) (int64, bool) {
	n, ok := schema[key].(float64)
	if !ok {
		return 0, false
	}
	return int64(n), true
}

func (s *fileSchema) value(schema map[string]any, v any) error {
	kind := ""
	switch v.(type) {
	case nil:
		kind = "null"
	case bool:
		kind = "boolean"
	case string:
		kind = "string"
	case json.Number:
		kind = "integer"
	case []any:
		kind = "array"
	case map[string]any:
		kind = "object"
	}
	allowed := false
	for _, t := range schemaTypes(schema) {
		allowed = allowed || t == kind
	}
	if !allowed {
		return errSchema
	}
	// const and enum apply to every type, null included (JSON Schema), so
	// they run before the per-type checks and before null returns.
	if c, ok := schema["const"]; ok && !sameScalar(c, v) {
		return errSchema
	}
	if e, ok := schema["enum"]; ok {
		items, isList := e.([]any)
		found := false
		for _, item := range items {
			found = found || sameScalar(item, v)
		}
		if !isList || !found {
			return errSchema
		}
	}
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		n := int64(utf8.RuneCountInString(x))
		if lo, ok := bound(schema, "minLength"); ok && n < lo {
			return errSchema
		}
		if hi, ok := bound(schema, "maxLength"); ok && n > hi {
			return errSchema
		}
		if p, ok := schema["pattern"].(string); ok {
			re, err := s.pattern(p)
			if err != nil || !re.MatchString(x) {
				return errSchema
			}
		}
	case json.Number:
		// Integers only: no fraction, no exponent, no leading plus.
		n, err := strconv.ParseInt(string(x), 10, 64)
		if err != nil {
			return errSchema
		}
		if lo, ok := bound(schema, "minimum"); ok && n < lo {
			return errSchema
		}
		if hi, ok := bound(schema, "maximum"); ok && n > hi {
			return errSchema
		}
	case bool:
	case []any:
		hi, ok := bound(schema, "maxItems")
		items, isMap := schema["items"].(map[string]any)
		if !ok || !isMap || int64(len(x)) > hi {
			return errSchema
		}
		for _, item := range x {
			if err := s.value(items, item); err != nil {
				return err
			}
		}
	case map[string]any:
		props, ok := schema["properties"].(map[string]any)
		if !ok || len(x) != len(props) {
			return errSchema
		}
		for name, child := range x {
			p, ok := props[name].(map[string]any)
			if !ok {
				return errSchema
			}
			if err := s.value(p, child); err != nil {
				return err
			}
		}
	}
	return nil
}

// sameScalar compares two decoded JSON scalars; arrays and objects never
// match, so a const or enum over them refuses.
func sameScalar(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case json.Number:
		y, ok := b.(json.Number)
		return ok && x == y
	case float64:
		y, ok := b.(json.Number)
		return ok && y.String() == strconv.FormatFloat(x, 'f', -1, 64)
	}
	return false
}

// CheckProfileContent validates a decrypted panel-profile plaintext against
// the closed halvo.panel-profile-content/v1 schema (SPEC-0006 D117), at most
// MaxProfilePlaintext bytes. Writers call it before encrypting and readers
// after decrypting.
func CheckProfileContent(plaintext []byte) error {
	if len(plaintext) > MaxProfilePlaintext {
		return ErrProfileTooLarge
	}
	return profileContentSchema.check(backup.PanelProfileContentSchema, plaintext, MaxProfilePlaintext, 8)
}
