package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"unicode"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/strictjson"
)

type jsonKind int

const (
	jsonObject jsonKind = iota + 1
	jsonArray
	jsonString
	jsonNumber
	jsonBool
	jsonNull
)

// jsonValue is a parsed JSON value that keeps object key order, so generated
// output follows the schema's order deterministically.
type jsonValue struct {
	kind   jsonKind
	str    string
	num    json.Number
	b      bool
	keys   []string
	fields map[string]*jsonValue
	items  []*jsonValue
}

func (v *jsonValue) field(key string) *jsonValue {
	if v == nil || v.kind != jsonObject {
		return nil
	}
	return v.fields[key]
}

// parseJSONTree parses exactly one JSON value with the catalog bounds: at
// most maxCatalogBytes (checked by the caller's bounded read), maxDepth
// nesting levels, unique object keys, valid UTF-8 and no control or
// formatting characters in strings.
func parseJSONTree(data []byte, maxDepth int) (*jsonValue, error) {
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("JSON is not valid UTF-8")
	}
	// strictjson refuses duplicate keys, lone surrogates, trailing data and
	// objects or arrays nested deeper than maxDepth.
	decoder, err := strictjson.NewDecoder(data, strictjson.Limits{MaxDepth: maxDepth})
	if err != nil {
		return nil, err
	}
	value, err := parseJSONValue(decoder)
	if err != nil {
		return nil, err
	}
	if err := decoder.End(); err != nil {
		return nil, fmt.Errorf("JSON has trailing data")
	}
	return value, nil
}

// decodeErr names a duplicate key and an excess depth.
func decodeErr(err error) error {
	se, _ := errors.AsType[*strictjson.Error](err)
	switch {
	case se != nil && errors.Is(err, strictjson.ErrDuplicate):
		return fmt.Errorf("duplicate JSON key %q", se.Member())
	case errors.Is(err, strictjson.ErrTooDeep):
		return fmt.Errorf("JSON nesting exceeds the depth bound: %w", err)
	}
	return fmt.Errorf("decode JSON: %w", err)
}

func parseJSONValue(decoder *strictjson.Decoder) (*jsonValue, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, decodeErr(err)
	}
	switch t := token.(type) {
	case json.Delim:
		switch t {
		case '{':
			value := &jsonValue{kind: jsonObject, fields: map[string]*jsonValue{}}
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, decodeErr(err)
				}
				key, _ := keyToken.(string)
				if err := checkJSONText(key); err != nil {
					return nil, err
				}
				child, err := parseJSONValue(decoder)
				if err != nil {
					return nil, err
				}
				value.keys = append(value.keys, key)
				value.fields[key] = child
			}
			if _, err := decoder.Token(); err != nil {
				return nil, decodeErr(err)
			}
			return value, nil
		case '[':
			value := &jsonValue{kind: jsonArray}
			for decoder.More() {
				child, err := parseJSONValue(decoder)
				if err != nil {
					return nil, err
				}
				value.items = append(value.items, child)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, decodeErr(err)
			}
			return value, nil
		default:
			return nil, fmt.Errorf("decode JSON: unexpected delimiter %v", t)
		}
	case string:
		if err := checkJSONText(t); err != nil {
			return nil, err
		}
		return &jsonValue{kind: jsonString, str: t}, nil
	case json.Number:
		return &jsonValue{kind: jsonNumber, num: t}, nil
	case bool:
		return &jsonValue{kind: jsonBool, b: t}, nil
	case nil:
		return &jsonValue{kind: jsonNull}, nil
	default:
		return nil, fmt.Errorf("decode JSON: unexpected token %v", t)
	}
}

func checkJSONText(s string) error {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return fmt.Errorf("JSON string contains a control or formatting character")
		}
	}
	return nil
}
