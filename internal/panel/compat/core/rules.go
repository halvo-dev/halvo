package core

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/compat"
)

// rule is a field of the contract with the fields below it, in the order of
// the contract. The errors of a request come in this order.
type rule struct {
	compat.Field
	below []*rule
	// asIs is a text whose spaces count: a password, or the name of a file.
	asIs bool
}

// paths are the fields of the file routes that name a file or a directory, by
// the ID of the route: "notes" and "notes " are two files (D22).
var paths = map[string][]string{
	"C28": {"directory"},
	"C29": {"file"},
	"C30": {"file"},
	"C31": {"root", "files.*.from", "files.*.to"},
	"C32": {"location"},
	"C33": {"file"},
	"C34": {"root", "files.*", "name"},
	"C35": {"root", "file"},
	"C36": {"root", "files.*"},
	"C37": {"root", "name"},
	"C38": {"root", "files.*.file"},
	"C39": {"directory", "filename"},
}

// rulesOf returns the rules of a dialect as a tree. asIs are the names of the
// fields that are taken as they are, besides the secret ones.
func rulesOf(d compat.Dialect, fields []compat.Field, asIs []string) *rule {
	root := &rule{Field: compat.Field{Kind: compat.Object}}
	for _, f := range fields {
		if !f.Dialects.Has(d) {
			continue
		}
		at := root
		path := strings.Split(f.Name, ".")
		for i, part := range path {
			next := at.child(part)
			if next == nil {
				next = &rule{Field: compat.Field{Name: part, Kind: compat.Object, Dialects: d}}
				at.below = append(at.below, next)
			}
			if i == len(path)-1 {
				next.Field, next.Name = f, part
				next.asIs = f.Secret || slices.Contains(asIs, f.Name)
			}
			at = next
		}
	}
	return root
}

func (r *rule) child(name string) *rule {
	for _, c := range r.below {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// clean is clean for a value of r and what is below it, without the texts that
// are taken as they are. An empty one is null too.
func (r *rule) clean(value any) any {
	if r == nil {
		return clean(value)
	}
	switch v := value.(type) {
	case string:
		if r.asIs && v != "" {
			return v
		}
	case map[string]any:
		out := maps.Clone(v)
		for key, member := range out {
			below := r.child(key)
			if below == nil {
				below = r.child("*")
			}
			out[key] = below.clean(member)
		}
		return out
	case []any:
		out := slices.Clone(v)
		for i, element := range out {
			out[i] = r.child("*").clean(element)
		}
		return out
	}
	return clean(value)
}

// checker applies the rules of a dialect to a request.
type checker struct {
	dialect compat.Dialect
	invalid []Invalid
}

// refuse adds an error. The text has the name of the field at {}, which can be
// a text of the request, so it is no part of the format.
func (c *checker) refuse(field, name, format string, args ...any) {
	if len(c.invalid) < maxFields {
		c.invalid = append(c.invalid, Invalid{Field: field, Rule: name, Detail: "The " + strings.ReplaceAll(fmt.Sprintf(format, args...), "{}", attribute(field))})
	}
}

// object checks the members of an object and returns those that the contract
// knows and that keep their rules.
func (c *checker) object(r *rule, path string, value map[string]any) map[string]any {
	out := map[string]any{}
	for _, f := range r.below {
		name := f.Name
		if path != "" {
			name = path + "." + name
		}
		member, present := value[f.Name]
		if checked, ok := c.member(f, name, member, present); ok {
			out[f.Name] = checked
		}
	}
	return out
}

// member checks one member of an object. ok is false for one that is absent or
// breaks a rule.
func (c *checker) member(f *rule, name string, value any, present bool) (out any, ok bool) {
	required := f.Required.Has(c.dialect)
	value = f.clean(value)
	list, isList := listOf(value)
	switch {
	case !present && !required:
		return nil, false
	case !present && (f.Nullable || f.Kind == compat.Map):
		c.refuse(name, "present", "{} field must be present.")
		return nil, false
	case value == nil && present && f.Nullable:
		return nil, true
	case value == nil && required && f.Kind != compat.Map, required && f.Kind == compat.Array && isList && len(list) == 0:
		c.refuse(name, "required", "{} field is required.")
		if f.Kind == compat.Object {
			c.object(f, name, nil)
		}
		return nil, false
	}
	return c.value(f, name, value)
}

// value checks a value that is there.
func (c *checker) value(f *rule, name string, value any) (out any, ok bool) {
	before := len(c.invalid)
	switch f.Kind {
	case compat.String:
		text, ok := textOf(value)
		if !ok {
			c.refuse(name, "string", "{} must be a string.")
			return nil, false
		}
		c.text(f, name, text)
		out = text
	case compat.Integer:
		number, ok := integerOf(value)
		if !ok {
			c.refuse(name, "integer", "{} must be an integer.")
			return nil, false
		}
		if f.Min != nil && number < *f.Min {
			c.refuse(name, "min", "{} must be at least %d.", *f.Min)
		}
		if f.Max != nil && number > *f.Max {
			c.refuse(name, "max", "{} must not be greater than %d.", *f.Max)
		}
		out = number
	case compat.Number:
		number, err := strconv.ParseFloat(numeral(value), 64)
		if err != nil || math.IsInf(number, 0) || math.IsNaN(number) {
			c.refuse(name, "numeric", "{} must be a number.")
			return nil, false
		}
		out = number
	case compat.Boolean:
		switch value {
		case true, "1", json.Number("1"):
			out = true
		case false, "0", json.Number("0"):
			out = false
		default:
			c.refuse(name, "boolean", "{} field must be true or false.")
			return nil, false
		}
	case compat.Array:
		list, ok := listOf(value)
		if !ok {
			c.refuse(name, "array", "{} must be an array.")
			return nil, false
		}
		if f.MinItems != nil && int64(len(list)) < *f.MinItems {
			c.refuse(name, "min", "{} must have at least %d items.", *f.MinItems)
		}
		elements := make([]any, 0, len(list))
		for i, element := range list {
			if len(c.invalid) >= maxFields {
				break
			}
			if each := f.child("*"); each != nil {
				element, ok = c.element(each, name+"."+strconv.Itoa(i), element)
			}
			if ok {
				elements = append(elements, element)
			}
		}
		out = elements
	default:
		object, ok := objectOf(value)
		if !ok {
			c.refuse(name, "array", "{} must be an array.")
			return nil, false
		}
		out = c.members(f, name, object)
	}
	return out, len(c.invalid) == before
}

// members checks an object: its known members, or with free keys all of them.
func (c *checker) members(f *rule, name string, object map[string]any) map[string]any {
	if f.Kind == compat.Object {
		return c.object(f, name, object)
	}
	each := f.child("*")
	if each == nil {
		return object
	}
	out := map[string]any{}
	for _, key := range sortedKeys(object) {
		if value, ok := c.element(each, name+"."+key, object[key]); ok {
			out[key] = value
		}
	}
	return out
}

// element checks an element of a list or of an object with free keys. It is
// there, so null is a value of the wrong type.
func (c *checker) element(f *rule, name string, value any) (any, bool) {
	if value == nil && f.Nullable {
		return nil, true
	}
	return c.value(f, name, value)
}

func (c *checker) text(f *rule, name, text string) {
	length := int64(utf8.RuneCountInString(text))
	if f.MinLength != nil && length < *f.MinLength {
		c.refuse(name, "min", "{} must be at least %d characters.", *f.MinLength)
	}
	if f.MaxLength != nil && length > *f.MaxLength {
		c.refuse(name, "max", "{} must not be greater than %d characters.", *f.MaxLength)
	}
	if len(f.Enum) > 0 && !slices.Contains(f.Enum, text) {
		c.invalidChoice(name)
	}
	if f.Pattern != "" && !pattern(f.Pattern).MatchString(text) {
		c.refuse(name, "regex", "{} format is invalid.")
	}
	switch {
	case f.KeepMasked: // the mask that an answer had is no address
	case f.Format == "email" && !isEmail(text):
		c.refuse(name, "email", "{} must be a valid email address.")
	case f.Format == "uri" && !isURL(text):
		c.refuse(name, "url", "{} format is invalid.")
	}
}

func (c *checker) invalidChoice(name string) {
	if len(c.invalid) < maxFields {
		c.invalid = append(c.invalid, Invalid{Field: name, Rule: "in", Detail: "The selected " + attribute(name) + " is invalid."})
	}
}

// textOf accepts a number as a text: a file mode or a port comes as either.
func textOf(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	}
	return "", false
}

// integerOf accepts a number and a text with one.
func integerOf(value any) (int64, bool) {
	text := numeral(value)
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		return n, true
	}
	const exact = 1 << 53
	if n, err := strconv.ParseFloat(text, 64); err == nil && n == math.Trunc(n) && math.Abs(n) <= exact {
		return int64(n), true
	}
	return 0, false
}

// numeral is the text of a number, or a text that no number has. The words and
// the hexadecimal digits that Go reads as numbers are none here.
func numeral(value any) string {
	text, ok := textOf(value)
	if !ok || strings.Trim(text, "0123456789+-.eE") != "" {
		return ""
	}
	return text
}

var patterns sync.Map // string → *regexp.Regexp

// pattern compiles a pattern of the contract once.
func pattern(text string) *regexp.Regexp {
	if known, ok := patterns.Load(text); ok {
		return known.(*regexp.Regexp)
	}
	compiled := regexp.MustCompile(text)
	patterns.Store(text, compiled)
	return compiled
}

func isEmail(text string) bool {
	address, err := mail.ParseAddress(text)
	return err == nil && address.Address == text
}

func isURL(text string) bool {
	u, err := url.Parse(text)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
