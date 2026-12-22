package main

import (
	"fmt"
	"io"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
)

// The WS schema generator supports exactly the JSON Schema constructs the
// console schema uses and rejects everything else (SPEC-0001 AC-06 of
// TASK-0007): object variants with additionalProperties false and every
// property required, discriminated by a type const inside a root oneOf;
// strings with byte length bounds and a pattern, or with an enum; integers
// with bounds; arrays of such scalars with item bounds. The one exception to
// "every property required" (SPEC-0013 D35, TASK-0510) is an optional object
// property whose own properties are all required scalars, with
// additionalProperties false (feature_detected.params); every other nested
// object stays rejected.
const (
	wsSchemaURI      = "https://json-schema.org/draft/2020-12/schema"
	maxWSDepth       = 8 // TASK-0003's catalog depth
	maxWSVariants    = 64
	maxWSProperties  = 32
	maxWSStringBytes = 1 << 20
	maxWSItems       = 1 << 16
	maxWSPattern     = 256
	maxWSEnum        = 64
	maxSafeInteger   = 1<<53 - 1 // exact in TypeScript numbers
)

var (
	wsTitlePattern = regexp.MustCompile(`^(Client|Server)[A-Z][A-Za-z0-9]{0,63}$`)
	wsNamePattern  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	wsValuePattern = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,63}$`)
)

type wsSchema struct {
	ID, Title, Description string
	Variants               []wsVariant
}

type wsVariant struct {
	Title       string // Go and TS type name
	Client      bool   // client to daemon; otherwise daemon to client
	Type        string // discriminator value
	Description string
	Fields      []wsField
}

type wsField struct {
	Name        string
	Description string
	Array       bool
	MinItems    int64
	MaxItems    int64
	Scalar      wsScalar // the field itself, or the array items
	// Object holds the required scalar fields of an optional object
	// property; it is nil for every other field.
	Object []wsField
}

type wsScalar struct {
	Integer              bool
	MinLength, MaxLength int64 // bytes; strings without enum
	Pattern              string
	Enum                 []string
	Minimum, Maximum     int64 // integers
}

func generateWSSchema(r io.Reader, errorCodes map[string]bool) (*wsSchema, error) {
	data, err := readBounded(r)
	if err != nil {
		return nil, err
	}
	root, err := parseJSONTree(data, maxWSDepth)
	if err != nil {
		return nil, err
	}
	return buildWSSchema(root, errorCodes)
}

func allowKeys(v *jsonValue, where string, allowed ...string) error {
	if v.kind != jsonObject {
		return fmt.Errorf("%s must be an object", where)
	}
	for _, key := range v.keys {
		if !slices.Contains(allowed, key) {
			return fmt.Errorf("%s: unsupported keyword %q", where, key)
		}
	}
	return nil
}

func optionalText(v *jsonValue, key, where string) (string, error) {
	field := v.field(key)
	if field == nil {
		return "", nil
	}
	if field.kind != jsonString {
		return "", fmt.Errorf("%s: %s must be a string", where, key)
	}
	if len(field.str) > 1024 || strings.Contains(field.str, "*/") {
		return "", fmt.Errorf("%s: %s is too long or contains */", where, key)
	}
	return field.str, nil
}

func integerKeyword(v *jsonValue, key, where string, minimum, maximum int64) (int64, bool, error) {
	field := v.field(key)
	if field == nil {
		return 0, false, nil
	}
	if field.kind != jsonNumber {
		return 0, false, fmt.Errorf("%s: %s must be an integer", where, key)
	}
	n, err := strconv.ParseInt(field.num.String(), 10, 64)
	if err != nil || n < minimum || n > maximum {
		return 0, false, fmt.Errorf("%s: %s must be an integer in [%d, %d]", where, key, minimum, maximum)
	}
	return n, true, nil
}

func buildWSSchema(root *jsonValue, errorCodes map[string]bool) (*wsSchema, error) {
	if err := allowKeys(root, "schema", "$schema", "$id", "title", "description", "oneOf"); err != nil {
		return nil, err
	}
	if s := root.field("$schema"); s == nil || s.kind != jsonString || s.str != wsSchemaURI {
		return nil, fmt.Errorf("schema: $schema must be %s", wsSchemaURI)
	}
	schema := &wsSchema{}
	var err error
	for key, target := range map[string]*string{"$id": &schema.ID, "title": &schema.Title, "description": &schema.Description} {
		if *target, err = optionalText(root, key, "schema"); err != nil {
			return nil, err
		}
	}
	variants := root.field("oneOf")
	if variants == nil || variants.kind != jsonArray || len(variants.items) == 0 || len(variants.items) > maxWSVariants {
		return nil, fmt.Errorf("schema: oneOf must list 1 to %d message variants", maxWSVariants)
	}
	titles, types := map[string]bool{}, map[string]bool{}
	for i, item := range variants.items {
		variant, err := buildWSVariant(item, fmt.Sprintf("oneOf[%d]", i))
		if err != nil {
			return nil, err
		}
		if titles[variant.Title] {
			return nil, fmt.Errorf("duplicate variant title %q", variant.Title)
		}
		if types[variant.Type] {
			return nil, fmt.Errorf("duplicate type const %q", variant.Type)
		}
		titles[variant.Title], types[variant.Type] = true, true
		if variant.Type == "error" {
			if err := checkWSErrorCodes(variant, errorCodes); err != nil {
				return nil, err
			}
		}
		schema.Variants = append(schema.Variants, variant)
	}
	if err := checkWSIdentifiers(schema); err != nil {
		return nil, err
	}
	return schema, nil
}

func buildWSVariant(v *jsonValue, where string) (wsVariant, error) {
	if err := allowKeys(v, where, "title", "description", "type", "additionalProperties", "required", "properties"); err != nil {
		return wsVariant{}, err
	}
	title := v.field("title")
	if title == nil || title.kind != jsonString || !wsTitlePattern.MatchString(title.str) {
		return wsVariant{}, fmt.Errorf("%s: title must name a Client… or Server… type", where)
	}
	where = title.str
	variant := wsVariant{Title: title.str, Client: strings.HasPrefix(title.str, "Client")}
	var err error
	if variant.Description, err = optionalText(v, "description", where); err != nil {
		return wsVariant{}, err
	}
	if t := v.field("type"); t == nil || t.kind != jsonString || t.str != "object" {
		return wsVariant{}, fmt.Errorf("%s: type must be object", where)
	}
	if ap := v.field("additionalProperties"); ap == nil || ap.kind != jsonBool || ap.b {
		return wsVariant{}, fmt.Errorf("%s: additionalProperties must be false", where)
	}
	properties := v.field("properties")
	if properties == nil || properties.kind != jsonObject || len(properties.keys) < 1 || len(properties.keys) > maxWSProperties {
		return wsVariant{}, fmt.Errorf("%s: properties must hold 1 to %d properties", where, maxWSProperties)
	}
	required := v.field("required")
	if required == nil || required.kind != jsonArray {
		return wsVariant{}, fmt.Errorf("%s: required must list every property", where)
	}
	var requiredNames []string
	for _, item := range required.items {
		if item.kind != jsonString || slices.Contains(requiredNames, item.str) {
			return wsVariant{}, fmt.Errorf("%s: required must list unique property names", where)
		}
		requiredNames = append(requiredNames, item.str)
	}
	// Only an object property may be left out of required; it is then the
	// optional object of buildWSObjectField.
	present := slices.Clone(requiredNames)
	for _, name := range properties.keys {
		if !slices.Contains(requiredNames, name) && isWSObject(properties.field(name)) {
			present = append(present, name)
		}
	}
	if !sameSet(present, properties.keys) {
		return wsVariant{}, fmt.Errorf("%s: required must list every property exactly once", where)
	}
	discriminator := properties.field("type")
	if discriminator == nil {
		return wsVariant{}, fmt.Errorf("%s: missing type discriminator", where)
	}
	if err := allowKeys(discriminator, where+".type", "const", "description"); err != nil {
		return wsVariant{}, err
	}
	if c := discriminator.field("const"); c == nil || c.kind != jsonString || !wsNamePattern.MatchString(c.str) {
		return wsVariant{}, fmt.Errorf("%s: type must be a const lower-case name", where)
	} else {
		variant.Type = c.str
	}
	for _, name := range properties.keys {
		if name == "type" {
			continue
		}
		if !wsNamePattern.MatchString(name) {
			return wsVariant{}, fmt.Errorf("%s: invalid property name %q", where, name)
		}
		build := buildWSField
		if !slices.Contains(requiredNames, name) {
			build = buildWSObjectField
		}
		field, err := build(name, properties.field(name), where+"."+name)
		if err != nil {
			return wsVariant{}, err
		}
		variant.Fields = append(variant.Fields, field)
	}
	return variant, nil
}

func isWSObject(v *jsonValue) bool {
	if v == nil || v.kind != jsonObject {
		return false
	}
	t := v.field("type")
	return t != nil && t.kind == jsonString && t.str == "object"
}

// buildWSObjectField reads an optional object property: additionalProperties
// false and 1 to maxWSProperties properties, each a required scalar (a
// string, an enum or an integer; no array and no further object).
func buildWSObjectField(name string, v *jsonValue, where string) (wsField, error) {
	if err := allowKeys(v, where, "type", "description", "additionalProperties", "required", "properties"); err != nil {
		return wsField{}, err
	}
	field := wsField{Name: name}
	var err error
	if field.Description, err = optionalText(v, "description", where); err != nil {
		return wsField{}, err
	}
	if ap := v.field("additionalProperties"); ap == nil || ap.kind != jsonBool || ap.b {
		return wsField{}, fmt.Errorf("%s: additionalProperties must be false", where)
	}
	properties := v.field("properties")
	if properties == nil || properties.kind != jsonObject || len(properties.keys) < 1 || len(properties.keys) > maxWSProperties {
		return wsField{}, fmt.Errorf("%s: properties must hold 1 to %d properties", where, maxWSProperties)
	}
	required := v.field("required")
	if required == nil || required.kind != jsonArray {
		return wsField{}, fmt.Errorf("%s: required must list every property", where)
	}
	var requiredNames []string
	for _, item := range required.items {
		if item.kind != jsonString || slices.Contains(requiredNames, item.str) {
			return wsField{}, fmt.Errorf("%s: required must list unique property names", where)
		}
		requiredNames = append(requiredNames, item.str)
	}
	if !sameSet(requiredNames, properties.keys) {
		return wsField{}, fmt.Errorf("%s: required must list every property exactly once", where)
	}
	for _, key := range properties.keys {
		if !wsNamePattern.MatchString(key) {
			return wsField{}, fmt.Errorf("%s: invalid property name %q", where, key)
		}
		sub := wsField{Name: key}
		value := properties.field(key)
		if value == nil || value.kind != jsonObject {
			return wsField{}, fmt.Errorf("%s.%s must be a schema object", where, key)
		}
		if sub.Description, err = optionalText(value, "description", where+"."+key); err != nil {
			return wsField{}, err
		}
		if sub.Scalar, err = buildWSScalar(value, where+"."+key); err != nil {
			return wsField{}, err
		}
		field.Object = append(field.Object, sub)
	}
	return field, nil
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func buildWSField(name string, v *jsonValue, where string) (wsField, error) {
	if v == nil || v.kind != jsonObject {
		return wsField{}, fmt.Errorf("%s must be a schema object", where)
	}
	field := wsField{Name: name}
	var err error
	if field.Description, err = optionalText(v, "description", where); err != nil {
		return wsField{}, err
	}
	if t := v.field("type"); t != nil && t.kind == jsonString && t.str == "array" {
		if err := allowKeys(v, where, "type", "description", "items", "minItems", "maxItems"); err != nil {
			return wsField{}, err
		}
		field.Array = true
		field.MinItems, _, err = integerKeyword(v, "minItems", where, 0, maxWSItems)
		if err != nil {
			return wsField{}, err
		}
		var ok bool
		field.MaxItems, ok, err = integerKeyword(v, "maxItems", where, 1, maxWSItems)
		if err != nil {
			return wsField{}, err
		}
		if !ok || field.MinItems > field.MaxItems {
			return wsField{}, fmt.Errorf("%s: arrays need maxItems >= minItems", where)
		}
		items := v.field("items")
		if items == nil || items.kind != jsonObject {
			return wsField{}, fmt.Errorf("%s: items must be a schema object", where)
		}
		if _, err := optionalText(items, "description", where+"[]"); err != nil {
			return wsField{}, err
		}
		field.Scalar, err = buildWSScalar(items, where+"[]")
		return field, err
	}
	field.Scalar, err = buildWSScalar(v, where)
	return field, err
}

func buildWSScalar(v *jsonValue, where string) (wsScalar, error) {
	t := v.field("type")
	if t == nil || t.kind != jsonString {
		return wsScalar{}, fmt.Errorf("%s: type must be string, integer or array", where)
	}
	var scalar wsScalar
	var err error
	switch t.str {
	case "integer":
		if err := allowKeys(v, where, "type", "description", "minimum", "maximum"); err != nil {
			return wsScalar{}, err
		}
		scalar.Integer = true
		var hasMin, hasMax bool
		if scalar.Minimum, hasMin, err = integerKeyword(v, "minimum", where, -maxSafeInteger, maxSafeInteger); err != nil {
			return wsScalar{}, err
		}
		if scalar.Maximum, hasMax, err = integerKeyword(v, "maximum", where, -maxSafeInteger, maxSafeInteger); err != nil {
			return wsScalar{}, err
		}
		if !hasMin || !hasMax || scalar.Minimum > scalar.Maximum {
			return wsScalar{}, fmt.Errorf("%s: integers need minimum <= maximum", where)
		}
	case "string":
		if v.field("enum") != nil {
			if err := allowKeys(v, where, "type", "description", "enum"); err != nil {
				return wsScalar{}, err
			}
			enum := v.field("enum")
			if enum.kind != jsonArray || len(enum.items) == 0 || len(enum.items) > maxWSEnum {
				return wsScalar{}, fmt.Errorf("%s: enum must list 1 to %d values", where, maxWSEnum)
			}
			for _, item := range enum.items {
				if item.kind != jsonString || !wsValuePattern.MatchString(item.str) || slices.Contains(scalar.Enum, item.str) {
					return wsScalar{}, fmt.Errorf("%s: enum values must be unique lower-case names", where)
				}
				scalar.Enum = append(scalar.Enum, item.str)
			}
			return scalar, nil
		}
		if err := allowKeys(v, where, "type", "description", "minLength", "maxLength", "pattern"); err != nil {
			return wsScalar{}, err
		}
		if scalar.MinLength, _, err = integerKeyword(v, "minLength", where, 0, maxWSStringBytes); err != nil {
			return wsScalar{}, err
		}
		var ok bool
		if scalar.MaxLength, ok, err = integerKeyword(v, "maxLength", where, 1, maxWSStringBytes); err != nil {
			return wsScalar{}, err
		}
		if !ok || scalar.MinLength > scalar.MaxLength {
			return wsScalar{}, fmt.Errorf("%s: strings need maxLength >= minLength", where)
		}
		if pattern := v.field("pattern"); pattern != nil {
			if pattern.kind != jsonString {
				return wsScalar{}, fmt.Errorf("%s: pattern must be a string", where)
			}
			if err := checkWSPattern(pattern.str); err != nil {
				return wsScalar{}, fmt.Errorf("%s: %w", where, err)
			}
			scalar.Pattern = pattern.str
		}
	default:
		return wsScalar{}, fmt.Errorf("%s: unsupported type %q", where, t.str)
	}
	return scalar, nil
}

// checkWSPattern accepts an anchored pattern built only from literals,
// character classes, groups, alternation and repetition, written so Go (RE2)
// and ECMA-262 (also with the u flag, as JSON Schema validators use it) read
// it the same way.
func checkWSPattern(pattern string) error {
	if len(pattern) > maxWSPattern {
		return fmt.Errorf("pattern exceeds %d bytes", maxWSPattern)
	}
	if err := scanPortablePattern(pattern); err != nil {
		return err
	}
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return fmt.Errorf("invalid pattern: %w", err)
	}
	if parsed.Op != syntax.OpConcat || len(parsed.Sub) < 3 ||
		parsed.Sub[0].Op != syntax.OpBeginText || parsed.Sub[len(parsed.Sub)-1].Op != syntax.OpEndText {
		return fmt.Errorf("pattern must be anchored with ^ and $")
	}
	return checkPatternNode(parsed, true)
}

// Escapes with the same meaning in RE2 and ECMA-262 (u flag). Everything
// else is rejected: \a, \x{…}, \pL, \Q, \z, \s, \b, octal and
// backreferences differ between the engines or exist in only one.
const (
	portableEscapes      = `dDwWtnrfv` + `^$\.*+?()[]{}|/`
	portableClassEscapes = portableEscapes + `-`
	hexDigits            = "0123456789abcdefABCDEF"
)

var repetitionPattern = regexp.MustCompile(`^\{[0-9]{1,4}(,[0-9]{0,4})?\}`)

// scanPortablePattern walks the pattern source with an explicit allowlist.
// Outside a class, { must start a complete repetition and ] or } must be
// escaped (RE2 reads them as literals, ECMA-262 with the u flag rejects
// them); inside a class, a leading ] (a literal in RE2, the end of an empty
// class in ECMA-262) and an unescaped [ are rejected.
func scanPortablePattern(pattern string) error {
	if strings.Contains(pattern, "(?") {
		return fmt.Errorf("pattern uses unsupported group syntax (?")
	}
	inClass, classStart := false, false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		atClassStart := classStart
		classStart = false
		switch {
		case c == '\\':
			if i+1 == len(pattern) {
				return fmt.Errorf("pattern ends with a backslash")
			}
			next := pattern[i+1]
			allowed := portableEscapes
			if inClass {
				allowed = portableClassEscapes
			}
			switch {
			case next == 'x':
				if i+3 >= len(pattern) || !strings.ContainsRune(hexDigits, rune(pattern[i+2])) || !strings.ContainsRune(hexDigits, rune(pattern[i+3])) {
					return fmt.Errorf("pattern escape \\x needs two hex digits")
				}
				i += 3
			case strings.IndexByte(allowed, next) >= 0:
				i++
			default:
				return fmt.Errorf("pattern uses the non-portable escape \\%c", next)
			}
		case inClass:
			switch {
			case c == ']' && atClassStart:
				return fmt.Errorf("pattern has an empty or ]-leading character class")
			case c == ']':
				inClass = false
			case c == '[':
				return fmt.Errorf("pattern has an unescaped [ inside a character class")
			case c == '^' && atClassStart && pattern[i-1] == '[':
				classStart = true // the class content starts after the negation
			}
		case c == '[':
			inClass, classStart = true, true
		case c == '{':
			if !repetitionPattern.MatchString(pattern[i:]) {
				return fmt.Errorf("pattern has a { that does not start a repetition")
			}
			i += len(repetitionPattern.FindString(pattern[i:])) - 1
		case c == ']' || c == '}':
			return fmt.Errorf("pattern has an unescaped %c outside a character class", c)
		}
	}
	if inClass {
		return fmt.Errorf("pattern has an unterminated character class")
	}
	return nil
}

func checkPatternNode(n *syntax.Regexp, top bool) error {
	switch n.Op {
	case syntax.OpLiteral, syntax.OpCharClass, syntax.OpEmptyMatch:
	case syntax.OpBeginText, syntax.OpEndText:
		if !top {
			return fmt.Errorf("pattern anchors are allowed only at the ends")
		}
	case syntax.OpConcat, syntax.OpAlternate, syntax.OpCapture, syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
	default:
		return fmt.Errorf("pattern uses an unsupported construct")
	}
	for i, sub := range n.Sub {
		isEnd := top && n.Op == syntax.OpConcat && (i == 0 || i == len(n.Sub)-1)
		if err := checkPatternNode(sub, isEnd); err != nil {
			return err
		}
	}
	return nil
}

func checkWSErrorCodes(variant wsVariant, errorCodes map[string]bool) error {
	for _, field := range variant.Fields {
		if field.Name != "code" {
			continue
		}
		if field.Array || len(field.Scalar.Enum) == 0 {
			return fmt.Errorf("%s: code must be an enum of catalog codes", variant.Title)
		}
		for _, code := range field.Scalar.Enum {
			if !errorCodes[code] {
				return fmt.Errorf("%s: unknown error code %q", variant.Title, code)
			}
		}
		return nil
	}
	return fmt.Errorf("%s: the error message needs a code field", variant.Title)
}

// Every generated Go and TS identifier must be unique, including the fixed
// names of the generated support code.
func checkWSIdentifiers(schema *wsSchema) error {
	seen := map[string]bool{}
	for _, fixed := range wsFixedIdentifiers {
		seen[fixed] = true
	}
	add := func(name string) error {
		if seen[name] {
			return fmt.Errorf("generated identifier %q is not unique", name)
		}
		seen[name] = true
		return nil
	}
	for _, variant := range schema.Variants {
		if err := add(variant.Title); err != nil {
			return err
		}
		fieldNames := map[string]bool{}
		for _, field := range variant.Fields {
			goName := camelName(field.Name)
			if fieldNames[goName] || slices.Contains(wsReservedMembers, goName) {
				return fmt.Errorf("%s: field %q maps to a duplicate Go name", variant.Title, field.Name)
			}
			fieldNames[goName] = true
			if field.Object != nil {
				object := field.objectVariant(variant)
				if err := add(object.Title); err != nil {
					return err
				}
				memberNames := map[string]bool{}
				for _, member := range field.Object {
					if memberNames[camelName(member.Name)] {
						return fmt.Errorf("%s: field %q maps to a duplicate Go name", object.Title, member.Name)
					}
					memberNames[camelName(member.Name)] = true
					for _, name := range wsFieldIdentifiers(object, member) {
						if err := add(name); err != nil {
							return err
						}
					}
				}
				continue
			}
			for _, name := range wsFieldIdentifiers(variant, field) {
				if err := add(name); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// wsReservedMembers are the names of the generated struct's methods and of
// the discriminator field MarshalJSON adds; a field must not shadow them.
var wsReservedMembers = []string{"Type", "MessageType", "Validate", "MarshalJSON", "UnmarshalJSON"}

var wsFixedIdentifiers = []string{
	"ClientMessage", "ServerMessage", "DecodeClientMessage", "DecodeServerMessage",
	"EncodeClientMessage", "EncodeServerMessage", "ErrMalformed", "ValidationError",
}

// camelName turns snake_case or dotted names into an exported Go name.
func camelName(name string) string {
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '_' || r == '.' })
	for i, p := range parts {
		parts[i] = strings.ToUpper(p[:1]) + p[1:]
	}
	return strings.Join(parts, "")
}

// objectVariant describes the generated struct of an optional object field:
// its Go and TS type name, and the type discriminator of the message it
// belongs to; its fields are the object's scalar fields.
func (f wsField) objectVariant(variant wsVariant) wsVariant {
	return wsVariant{Title: variant.Title + camelName(f.Name), Client: variant.Client, Type: variant.Type, Description: f.Description, Fields: f.Object}
}

func (f wsField) enumType(variant wsVariant) string {
	if f.Array {
		return variant.Title + camelName(f.Name) + "Item"
	}
	return variant.Title + camelName(f.Name)
}

// wsFieldIdentifiers lists the package-level identifiers generated for a field.
func wsFieldIdentifiers(variant wsVariant, field wsField) []string {
	base := variant.Title + camelName(field.Name)
	var names []string
	if len(field.Scalar.Enum) > 0 {
		enumType := field.enumType(variant)
		names = append(names, enumType)
		for _, value := range field.Scalar.Enum {
			names = append(names, enumType+camelName(value))
		}
	}
	if field.Array {
		names = append(names, base+"MinItems", base+"MaxItems")
	}
	switch {
	case field.Scalar.Integer:
		names = append(names, base+"Minimum", base+"Maximum")
	case len(field.Scalar.Enum) == 0:
		names = append(names, base+"MinBytes", base+"MaxBytes")
	}
	if field.Scalar.Pattern != "" {
		names = append(names, base+"Pattern")
	}
	return names
}
