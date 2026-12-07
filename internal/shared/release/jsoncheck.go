package release

import (
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/strictjson"
)

// maxJSONDepth bounds object and array nesting in every document of this
// package (the deepest one, the manifest, needs three levels).
const maxJSONDepth = 8

// decodeStrict checks that data is exactly one JSON object within limit
// bytes, valid UTF-8, nested at most maxJSONDepth deep and without duplicate
// object keys, and then decodes it into v. Unknown fields are ignored so a
// signed document can gain informational fields without breaking older
// clients; the schema number guards incompatible changes.
func decodeStrict(data []byte, limit int, v any) error {
	if len(data) > limit {
		return tooLarge("document exceeds %d bytes", limit)
	}
	if !utf8.Valid(data) {
		return malformed("document is not valid UTF-8")
	}
	if err := checkJSONShape(data); err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return malformed("document does not match the schema: %v", err)
	}
	return nil
}

func checkJSONShape(data []byte) error {
	dec, err := strictjson.NewDecoder(data, strictjson.Limits{MaxDepth: maxJSONDepth})
	if err != nil {
		return malformed("invalid JSON")
	}
	tok, err := dec.Token()
	if err != nil {
		return shapeErr(err)
	}
	if tok != json.Delim('{') {
		return malformed("document must be a JSON object")
	}
	if err := walkObject(dec); err != nil {
		return shapeErr(err)
	}
	if err := dec.End(); err != nil {
		return shapeErr(err)
	}
	return nil
}

// shapeErr maps strictjson's verdicts to this package's errors.
func shapeErr(err error) error {
	se, _ := errors.AsType[*strictjson.Error](err)
	switch {
	case se == nil:
		return err // walkObject's own key error
	case errors.Is(err, strictjson.ErrTooDeep):
		return tooLarge("JSON nesting exceeds %d levels", maxJSONDepth)
	case errors.Is(err, strictjson.ErrDuplicate):
		return malformed("duplicate key %q", se.Member())
	case errors.Is(err, strictjson.ErrTrailing):
		return malformed("trailing data after the JSON object")
	}
	return malformed("invalid JSON")
}

// walkObject consumes an object whose '{' was read, checking every key;
// strictjson refuses duplicates, bad encoding and excess depth.
func walkObject(dec *strictjson.Decoder) error {
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if key, _ := tok.(string); !validKey(key) {
			return malformed("invalid JSON object key")
		}
		if err := walkValue(dec); err != nil {
			return err
		}
	}
	_, err := dec.Token()
	return err
}

// validKey allows only lowercase ASCII keys. encoding/json matches field
// names case-insensitively (with Unicode folding), so "VERSION" or a key with
// the Kelvin sign would otherwise override a field next to its exact
// spelling and the duplicate check above would not see it.
func validKey(k string) bool {
	if k == "" || len(k) > 64 || k[0] < 'a' || k[0] > 'z' {
		return false
	}
	for i := 1; i < len(k); i++ {
		c := k[i]
		if !lowerAlnum(c) && c != '_' {
			return false
		}
	}
	return true
}

func walkValue(dec *strictjson.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		return walkObject(dec)
	case json.Delim('['):
		for dec.More() {
			if err := walkValue(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	}
	return nil
}
