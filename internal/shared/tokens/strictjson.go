package tokens

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/halvo/halvo/internal/shared/strictjson"
)

// jsonKind is the JSON type a header parameter or claim must have.
type jsonKind int

const (
	kindString jsonKind = iota + 1
	kindInteger
	kindStringArray
	// kindVersion is a JSON integer 1 … MaxVersion (av, gg; SPEC-0003 D28).
	kindVersion
	// kindTrue is the JSON literal true and nothing else: an optional flag
	// whose absence is its only false (dlb, SPEC-0014 D36). false, null, a
	// string or a number are rejected, so each meaning has one encoding.
	kindTrue
)

// maxArrayLen bounds arrays inside a token (perms).
const maxArrayLen = 16

// object is a strictly decoded flat JSON object: string, json.Number or
// []string values.
type object map[string]any

func (o object) str(k string) string {
	s, _ := o[k].(string)
	return s
}

// splitCompact splits a JWS compact serialization into exactly three
// non-empty base64url segments and decodes the first two strictly.
func splitCompact(token string) (header, payload []byte, err error) {
	if len(token) > MaxTokenBytes {
		return nil, nil, invalid("token exceeds %d bytes", MaxTokenBytes)
	}
	// encoding/base64 skips CR and LF even in strict mode, so the alphabet is
	// checked here: only base64url characters and the two separators.
	for i := 0; i < len(token); i++ {
		if !compactByte(token[i]) {
			return nil, nil, invalid("byte %d is outside the base64url alphabet", i)
		}
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, nil, invalid("token must have three segments")
	}
	for i, p := range parts {
		if p == "" {
			return nil, nil, invalid("segment %d is empty", i)
		}
	}
	dec := base64.RawURLEncoding.Strict()
	if header, err = dec.DecodeString(parts[0]); err != nil {
		return nil, nil, invalid("header is not base64url")
	}
	if payload, err = dec.DecodeString(parts[1]); err != nil {
		return nil, nil, invalid("claims are not base64url")
	}
	if _, err = dec.DecodeString(parts[2]); err != nil {
		return nil, nil, invalid("signature is not base64url")
	}
	return header, payload, nil
}

func compactByte(c byte) bool {
	switch {
	case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9':
		return true
	default:
		return c == '-' || c == '_' || c == '.'
	}
}

// decodeStrict decodes data as one JSON object whose members are exactly
// the keys of schema (all required) plus any keys of optional, and no
// others, each with its JSON type. It rejects invalid UTF-8, duplicate
// names, nested objects, oversized arrays and trailing data.
func decodeStrict(what string, data []byte, schema, optional map[string]jsonKind) (object, error) {
	// An object of scalars and string arrays nests two levels deep.
	dec, err := strictjson.NewDecoder(data, strictjson.Limits{MaxDepth: 2})
	if err != nil {
		return nil, invalid("%s: %v", what, err)
	}
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, invalid("%s is not a JSON object", what)
	}
	obj := object{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, nameErr(what, err)
		}
		key, ok := tok.(string)
		if !ok {
			return nil, invalid("%s: member name is not a string", what)
		}
		kind, known := schema[key]
		if !known {
			kind, known = optional[key]
		}
		if !known {
			return nil, invalid("%s: unexpected member %q", what, key)
		}
		v, err := decodeValue(dec, kind)
		if err != nil {
			return nil, invalid("%s: member %q: %v", what, key, err)
		}
		obj[key] = v
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, invalid("%s is not a closed JSON object", what)
	}
	if err := dec.End(); err != nil {
		return nil, invalid("%s has trailing data", what)
	}
	for key := range schema {
		if _, ok := obj[key]; !ok {
			return nil, invalid("%s: missing member %q", what, key)
		}
	}
	return obj, nil
}

// nameErr is the error of reading a member name; strictjson refuses a
// duplicate name (also one spelled with escapes) while reading it.
func nameErr(what string, err error) error {
	if se, ok := errors.AsType[*strictjson.Error](err); ok && errors.Is(err, strictjson.ErrDuplicate) {
		return invalid("%s: duplicate member %q", what, se.Member())
	}
	return invalid("%s: %v", what, err)
}

func decodeValue(dec *strictjson.Decoder, kind jsonKind) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch kind {
	case kindString:
		s, ok := tok.(string)
		if !ok {
			return nil, errors.New("want a string")
		}
		return s, nil
	case kindInteger:
		n, ok := tok.(json.Number)
		if !ok {
			return nil, errors.New("want an integer")
		}
		if strings.ContainsAny(n.String(), ".eE-+") || len(n.String()) > 12 {
			return nil, errors.New("want a non-negative integer NumericDate")
		}
		return n, nil
	case kindVersion:
		n, ok := tok.(json.Number)
		if !ok {
			return nil, errors.New("want an integer")
		}
		if strings.ContainsAny(n.String(), ".eE-+") || len(n.String()) > 16 {
			return nil, errors.New("want a positive integer version")
		}
		v, err := strconv.ParseUint(n.String(), 10, 64)
		if err != nil || v < 1 || v > MaxVersion {
			return nil, errors.New("want a version in [1, 2^53-1]")
		}
		return n, nil
	case kindTrue:
		if b, ok := tok.(bool); !ok || !b {
			return nil, errors.New("want the literal true (absent means false)")
		}
		return true, nil
	case kindStringArray:
		if tok != json.Delim('[') {
			return nil, errors.New("want an array")
		}
		out := []string{}
		for dec.More() {
			if len(out) == maxArrayLen {
				return nil, fmt.Errorf("array longer than %d", maxArrayLen)
			}
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			s, ok := tok.(string)
			if !ok {
				return nil, errors.New("want an array of strings")
			}
			out = append(out, s)
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim(']') {
			return nil, errors.New("unterminated array")
		}
		return out, nil
	}
	return nil, errors.New("unknown kind")
}
