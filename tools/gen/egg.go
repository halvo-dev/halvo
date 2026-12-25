package main

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v4"
	"go.yaml.in/yaml/v4/plugin/loaderlimits"
)

// The egg templating contract (SPEC-0002 § Contract delta → Templating):
// contracts/egg/template.yaml defines the placeholder grammar, the key
// allowlist (the whole template context, S-05), the limits and the reserved
// environment names; contracts/egg/template-vectors.yaml holds the
// conformance vectors that the panel validator and the daemon renderer both
// run (D2). Both files are parsed with TASK-0003's catalog bounds (S-07).

const (
	templateSource = "contracts/egg/template.yaml"
	vectorsSource  = "contracts/egg/template-vectors.yaml"

	// eggContractDepth is TASK-0003's catalog nesting bound.
	eggContractDepth = 8
	// eggContractDeadline bounds the validation of both files; it lies within
	// the 5 s deadline of the catalog process (TASK-0003).
	eggContractDeadline = 2 * time.Second

	// The only prefix entry and its context section (SPEC-0002 § Behavior 2).
	variablePrefix  = "var."
	variableSection = "vars"
)

var (
	envNamePattern    = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	contextKeyPattern = regexp.MustCompile(`^([a-z][a-z0-9]*)\.([a-z][a-z0-9_]*)$`)
	vectorNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,95}$`)
	canonicalInteger  = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,17})$`)
	vectorErrorKinds  = []string{"syntax", "unknown_key", "undeclared_variable", "too_long", "value_invalid"}
)

// Template locations whose rendering differs from the default substitution
// (TASK-0510): SPEC-0002 D65 startup_shell keeps {{var.X}} as the literal
// reference {{X}} and checks every other value; config_path (F1-06,
// interpolated config file names) substitutes every value and checks it.
// The generator knows exactly these two locations and their variable rule.
const (
	locationStartupShell = "startup_shell"
	locationConfigPath   = "config_path"
	variablesReference   = "reference"
	variablesValue       = "value"
)

var knownLocations = map[string]string{locationStartupShell: variablesReference, locationConfigPath: variablesValue}

// templateKey is one allowlist entry: a full key, or the variable prefix.
type templateKey struct {
	Name    string // "server.id", or "var." for the prefix entry
	Prefix  bool
	Integer bool // type integer; otherwise string
	Section string
	Field   string // empty for the prefix entry
}

type templateLimits struct {
	PlaceholdersPerTemplate, TemplateBytes, RenderedBytes int
}

type templateContract struct {
	Open, Close   string
	KeyPattern    string
	keyPattern    *regexp.Regexp
	Keys          []templateKey
	Limits        templateLimits
	BaseEnv       []string
	ReservedEnv   []string
	SplicePattern string
	Splices       []templateSplice
	// ShellReservedEnv is SPEC-0002 D66: names no variable of a shell-mode
	// egg or of an egg with a writable installer may use.
	ShellReservedEnv []string
	// Locations are the special template locations in contract order.
	Locations []templateLocation
}

// templateLocation is one special location: Variables is "reference" (a
// declared var.X renders as the literal text {{X}}, its value is never
// read) or "value" (the value is substituted). Every substituted value must
// match ValuePattern, else the template fails with value_invalid.
type templateLocation struct {
	Name, Variables, ValuePattern string
	valuePattern                  *regexp.Regexp
}

type templateSplice struct {
	Key, Location, RequiresRuntime string
}

// vectorValue is one context value of a vector.
type vectorValue struct {
	Integer bool
	Int     int64
	Str     string
}

type templateVector struct {
	Name                    string
	Template                string
	Values                  map[string]vectorValue // by full key, e.g. "server.id"
	Vars                    map[string]string
	Output                  string
	Error                   string // one of vectorErrorKinds; empty for a positive vector
	Spec, Location, Runtime string
	Splices                 map[string][]string
	Elements                []string // non-nil for a successful splice, including zero elements
}

type eggContract struct {
	Template *templateContract
	Vectors  []templateVector
}

// parseEggContract validates both templating files and every vector.
func parseEggContract(ctx context.Context, templateData, vectorsData []byte) (*eggContract, error) {
	contract, err := parseTemplateContract(ctx, templateData)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", templateSource, err)
	}
	vectors, err := parseTemplateVectors(ctx, contract, vectorsData)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", vectorsSource, err)
	}
	return &eggContract{Template: contract, Vectors: vectors}, nil
}

// loadEggYAML decodes one document of the strict YAML subset of the catalogs:
// bounded size and depth, no anchors, aliases, merge keys or explicit tags,
// string keys without duplicates, and only string and canonical integer
// scalars without control or formatting characters.
func loadEggYAML(data []byte) (*yaml.Node, error) {
	if len(data) > maxCatalogBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxCatalogBytes)
	}
	limits := loaderlimits.New(loaderlimits.DepthValue(eggContractDepth), loaderlimits.AliasFunc(func(aliases, _ int) error {
		if aliases > 0 {
			return fmt.Errorf("aliases are not allowed")
		}
		return nil
	}))
	var document yaml.Node
	if err := yaml.Load(data, &document, yaml.WithUniqueKeys(), yaml.WithPlugin(limits)); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if err := checkEggNode(&document, 0); err != nil {
		return nil, err
	}
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
		return nil, fmt.Errorf("must hold exactly one YAML document")
	}
	return document.Content[0], nil
}

func checkEggNode(n *yaml.Node, depth int) error {
	if depth > eggContractDepth {
		return fmt.Errorf("nesting exceeds depth %d", eggContractDepth)
	}
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return fmt.Errorf("anchors and aliases are not allowed")
	}
	if n.Style&yaml.TaggedStyle != 0 {
		return fmt.Errorf("explicit tags are not allowed")
	}
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, child := range n.Content {
			if err := checkEggNode(child, depth+1); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			key, value := n.Content[i], n.Content[i+1]
			if key.Value == "<<" || key.Tag == "!!merge" {
				return fmt.Errorf("merge keys are not allowed")
			}
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return fmt.Errorf("keys must be string scalars")
			}
			if seen[key.Value] {
				return fmt.Errorf("duplicate YAML key %q", key.Value)
			}
			seen[key.Value] = true
			if err := checkEggNode(key, depth+1); err != nil {
				return err
			}
			if err := checkEggNode(value, depth+1); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!str":
		case "!!int":
			if !canonicalInteger.MatchString(n.Value) {
				return fmt.Errorf("integer %q is not a canonical decimal", n.Value)
			}
		default:
			return fmt.Errorf("scalar %q must be a string or an integer", n.Value)
		}
		for _, r := range n.Value {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return fmt.Errorf("scalar contains a control or formatting character")
			}
		}
	default:
		return fmt.Errorf("invalid YAML node")
	}
	return nil
}

// fields returns the members of a mapping after checking that it has only
// allowed keys and every required one.
func fields(n *yaml.Node, where string, required, optional []string) (map[string]*yaml.Node, error) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", where)
	}
	members := map[string]*yaml.Node{}
	for i := 0; i < len(n.Content); i += 2 {
		key := n.Content[i].Value
		if !slices.Contains(required, key) && !slices.Contains(optional, key) {
			return nil, fmt.Errorf("%s: unknown field %q", where, key)
		}
		members[key] = n.Content[i+1]
	}
	for _, key := range required {
		if members[key] == nil {
			return nil, fmt.Errorf("%s: missing field %q", where, key)
		}
	}
	return members, nil
}

func yamlString(n *yaml.Node, where string) (string, error) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", fmt.Errorf("%s must be a string", where)
	}
	return n.Value, nil
}

func yamlInt(n *yaml.Node, where string) (int64, error) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
		return 0, fmt.Errorf("%s must be an integer", where)
	}
	value, err := strconv.ParseInt(n.Value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", where, err)
	}
	return value, nil
}

func yamlStrings(n *yaml.Node, where string) ([]string, error) {
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be a list", where)
	}
	values := make([]string, 0, len(n.Content))
	for i, item := range n.Content {
		value, err := yamlString(item, fmt.Sprintf("%s[%d]", where, i))
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, nil
}

func parseTemplateContract(ctx context.Context, data []byte) (*templateContract, error) {
	root, err := loadEggYAML(data)
	if err != nil {
		return nil, err
	}
	top, err := fields(root, "template contract", []string{"version", "placeholder", "keys", "limits", "base_env", "reserved_env", "splices", "splice_pattern", "shell_reserved_env", "locations"}, nil)
	if err != nil {
		return nil, err
	}
	if version, err := yamlInt(top["version"], "version"); err != nil || version != 1 {
		return nil, fmt.Errorf("version must be 1")
	}
	c := &templateContract{}
	if err := c.parseSplices(top); err != nil {
		return nil, err
	}
	placeholder, err := fields(top["placeholder"], "placeholder", []string{"open", "close", "key_pattern"}, nil)
	if err != nil {
		return nil, err
	}
	if c.Open, err = yamlString(placeholder["open"], "placeholder.open"); err != nil {
		return nil, err
	}
	if c.Close, err = yamlString(placeholder["close"], "placeholder.close"); err != nil {
		return nil, err
	}
	// The grammar of § Behavior 2 has exactly these delimiters and no escape.
	if c.Open != "{{" || c.Close != "}}" {
		return nil, fmt.Errorf("placeholder delimiters must be {{ and }}")
	}
	if c.KeyPattern, err = yamlString(placeholder["key_pattern"], "placeholder.key_pattern"); err != nil {
		return nil, err
	}
	// Go (daemon, panel) and the SPA must read the pattern the same way.
	if err := checkWSPattern(c.KeyPattern); err != nil {
		return nil, fmt.Errorf("placeholder.key_pattern: %w", err)
	}
	c.keyPattern = regexp.MustCompile(c.KeyPattern)
	if err := c.parseKeys(ctx, top["keys"]); err != nil {
		return nil, err
	}
	if err := checkEggIdentifiers(c); err != nil {
		return nil, err
	}
	if err := c.parseLimits(top["limits"]); err != nil {
		return nil, err
	}
	if c.ReservedEnv, err = envNames(top["reserved_env"], "reserved_env"); err != nil {
		return nil, err
	}
	if c.BaseEnv, err = envNames(top["base_env"], "base_env"); err != nil {
		return nil, err
	}
	for _, name := range c.BaseEnv {
		if !slices.Contains(c.ReservedEnv, name) {
			return nil, fmt.Errorf("base_env name %s is missing from reserved_env", name)
		}
	}
	if c.ShellReservedEnv, err = envNames(top["shell_reserved_env"], "shell_reserved_env"); err != nil {
		return nil, err
	}
	if err := c.parseLocations(top["locations"]); err != nil {
		return nil, err
	}
	return c, ctx.Err()
}

// parseLocations reads the special locations: each known location exactly
// once with its fixed variable rule and an anchored value pattern that Go
// and the SPA read the same way.
func (c *templateContract) parseLocations(n *yaml.Node) error {
	if n == nil || n.Kind != yaml.MappingNode || len(n.Content) != 2*len(knownLocations) {
		return fmt.Errorf("locations must be a mapping of exactly %d entries", len(knownLocations))
	}
	for i := 0; i < len(n.Content); i += 2 {
		name := n.Content[i].Value
		where := "locations." + name
		rule, known := knownLocations[name]
		if !known {
			return fmt.Errorf("%s: unknown location", where)
		}
		entry, err := fields(n.Content[i+1], where, []string{"variables", "value_pattern"}, nil)
		if err != nil {
			return err
		}
		loc := templateLocation{Name: name}
		if loc.Variables, err = yamlString(entry["variables"], where+".variables"); err != nil {
			return err
		}
		if loc.Variables != rule {
			return fmt.Errorf("%s.variables must be %s", where, rule)
		}
		if loc.ValuePattern, err = yamlString(entry["value_pattern"], where+".value_pattern"); err != nil {
			return err
		}
		if !strings.HasPrefix(loc.ValuePattern, "^") || !strings.HasSuffix(loc.ValuePattern, "$") {
			return fmt.Errorf("%s.value_pattern must be anchored with ^ and $", where)
		}
		if err := checkWSPattern(loc.ValuePattern); err != nil {
			return fmt.Errorf("%s.value_pattern: %w", where, err)
		}
		loc.valuePattern = regexp.MustCompile(loc.ValuePattern)
		// A value pattern must never admit the placeholder delimiters, so a
		// substituted value cannot look like a placeholder to a later reader.
		if loc.valuePattern.MatchString(c.Open) || loc.valuePattern.MatchString(c.Close) {
			return fmt.Errorf("%s.value_pattern admits placeholder delimiters", where)
		}
		c.Locations = append(c.Locations, loc)
	}
	return nil
}

// location returns the special location of a vector, if any.
func (c *templateContract) location(name string) *templateLocation {
	for i := range c.Locations {
		if c.Locations[i].Name == name {
			return &c.Locations[i]
		}
	}
	return nil
}

func (c *templateContract) parseKeys(ctx context.Context, n *yaml.Node) error {
	if n == nil || n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return fmt.Errorf("keys must be a non-empty list")
	}
	for i, item := range n.Content {
		if err := ctx.Err(); err != nil {
			return err
		}
		where := fmt.Sprintf("keys[%d]", i)
		entry, err := fields(item, where, []string{"type"}, []string{"key", "prefix"})
		if err != nil {
			return err
		}
		kind, err := yamlString(entry["type"], where+".type")
		if err != nil {
			return err
		}
		if kind != "string" && kind != "integer" {
			return fmt.Errorf("%s: type must be string or integer", where)
		}
		key := templateKey{Integer: kind == "integer"}
		switch {
		case entry["key"] != nil && entry["prefix"] != nil, entry["key"] == nil && entry["prefix"] == nil:
			return fmt.Errorf("%s needs exactly one of key and prefix", where)
		case entry["key"] != nil:
			if key.Name, err = yamlString(entry["key"], where+".key"); err != nil {
				return err
			}
			parts := contextKeyPattern.FindStringSubmatch(key.Name)
			if !c.keyPattern.MatchString(key.Name) || parts == nil || parts[1] == variableSection {
				return fmt.Errorf("%s: key %q does not match key_pattern or is not <section>.<field>", where, key.Name)
			}
			key.Section, key.Field = parts[1], parts[2]
		default:
			if key.Name, err = yamlString(entry["prefix"], where+".prefix"); err != nil {
				return err
			}
			// The variable prefix is the only prefix: its names are the egg's
			// declared variables, held in the vectors' vars section.
			if key.Name != variablePrefix || key.Integer {
				return fmt.Errorf("%s: the only prefix is %q of type string", where, variablePrefix)
			}
			if !c.keyPattern.MatchString(key.Name+"A") || c.keyPattern.MatchString(key.Name) {
				return fmt.Errorf("%s: prefix %q does not match key_pattern", where, key.Name)
			}
			key.Prefix, key.Section = true, variableSection
		}
		for _, other := range c.Keys {
			if other.Name == key.Name || (other.Prefix && strings.HasPrefix(key.Name, other.Name)) || (key.Prefix && strings.HasPrefix(other.Name, key.Name)) {
				return fmt.Errorf("%s: duplicate key or prefix %q", where, key.Name)
			}
		}
		c.Keys = append(c.Keys, key)
	}
	return nil
}

func (c *templateContract) parseLimits(n *yaml.Node) error {
	limits, err := fields(n, "limits", []string{"placeholders_per_template", "template_bytes", "rendered_bytes"}, nil)
	if err != nil {
		return err
	}
	values := map[string]int{}
	for name, node := range limits {
		value, err := yamlInt(node, "limits."+name)
		if err != nil {
			return err
		}
		if value <= 0 || value > maxCatalogBytes {
			return fmt.Errorf("limits.%s must be between 1 and %d", name, maxCatalogBytes)
		}
		values[name] = int(value)
	}
	c.Limits = templateLimits{values["placeholders_per_template"], values["template_bytes"], values["rendered_bytes"]}
	return nil
}

func envNames(n *yaml.Node, where string) ([]string, error) {
	names, err := yamlStrings(n, where)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s must not be empty", where)
	}
	for i, name := range names {
		if !envNamePattern.MatchString(name) {
			return nil, fmt.Errorf("%s: invalid environment name %q", where, name)
		}
		if slices.Contains(names[:i], name) {
			return nil, fmt.Errorf("%s: name %s is listed twice", where, name)
		}
	}
	return names, nil
}

// key returns the allowlist entry of a placeholder key, if any.
func (c *templateContract) key(name string) (templateKey, bool) {
	for _, key := range c.Keys {
		if key.Name == name || (key.Prefix && strings.HasPrefix(name, key.Name)) {
			return key, true
		}
	}
	return templateKey{}, false
}

func parseTemplateVectors(ctx context.Context, c *templateContract, data []byte) ([]templateVector, error) {
	root, err := loadEggYAML(data)
	if err != nil {
		return nil, err
	}
	if root.Kind != yaml.SequenceNode || len(root.Content) == 0 {
		return nil, fmt.Errorf("vectors must be a non-empty list")
	}
	var vectors []templateVector
	names := map[string]bool{}
	for i, item := range root.Content {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		vector, err := c.parseVector(ctx, item, fmt.Sprintf("vector %d", i))
		if err != nil {
			return nil, err
		}
		if names[vector.Name] {
			return nil, fmt.Errorf("duplicate vector name %q", vector.Name)
		}
		names[vector.Name] = true
		vectors = append(vectors, vector)
	}
	return vectors, nil
}

func (c *templateContract) parseVector(ctx context.Context, n *yaml.Node, where string) (templateVector, error) {
	members, err := fields(n, where, []string{"name", "template", "context", "expect"}, []string{"spec", "location", "runtime"})
	if err != nil {
		return templateVector{}, err
	}
	v := templateVector{Values: map[string]vectorValue{}, Vars: map[string]string{}}
	for key, target := range map[string]*string{"spec": &v.Spec, "location": &v.Location, "runtime": &v.Runtime} {
		if members[key] != nil {
			if *target, err = yamlString(members[key], where+"."+key); err != nil {
				return v, err
			}
		}
	}
	if v.Spec != "" && v.Spec != "SPEC-0002" && v.Spec != "SPEC-0004" && v.Spec != "SPEC-0005" {
		return v, fmt.Errorf("%s: unsupported spec", where)
	}
	// SPEC-0002 vectors (TASK-0510) exist only for the special locations,
	// which no other vector set may use; they carry no runtime.
	switch {
	case v.Spec == "SPEC-0002":
		if c.location(v.Location) == nil || members["runtime"] != nil {
			return v, fmt.Errorf("%s: spec SPEC-0002 requires a special location and no runtime", where)
		}
	case v.Spec != "SPEC-0004" && (members["location"] != nil || members["runtime"] != nil):
		return v, fmt.Errorf("%s: location and runtime require spec SPEC-0004", where)
	default:
		if v.Location == "" {
			v.Location = "config_value"
		}
		if v.Location != "startup_element" && v.Location != "config_value" {
			return v, fmt.Errorf("%s: invalid location", where)
		}
	}
	if v.Runtime != "" && v.Runtime != "jvm" {
		return v, fmt.Errorf("%s: invalid runtime", where)
	}
	if v.Name, err = yamlString(members["name"], where+".name"); err != nil {
		return v, err
	}
	if !vectorNamePattern.MatchString(v.Name) {
		return v, fmt.Errorf("%s: invalid vector name %q", where, v.Name)
	}
	where = "vector " + v.Name
	if v.Template, err = yamlString(members["template"], where+".template"); err != nil {
		return v, err
	}
	if err := c.parseContext(members["context"], where, &v); err != nil {
		return v, err
	}
	expect, err := fields(members["expect"], where+".expect", nil, []string{"output", "elements", "error"})
	if err != nil {
		return v, err
	}
	if len(expect) != 1 {
		return v, fmt.Errorf("%s: expect needs exactly one of output, elements and error", where)
	}
	if expect["elements"] != nil {
		if v.Spec != "SPEC-0004" {
			return v, fmt.Errorf("%s: elements requires spec SPEC-0004", where)
		}
		if v.Elements, err = yamlStrings(expect["elements"], where+".expect.elements"); err != nil {
			return v, err
		}
		elements, kind := c.classifySplice(v)
		if kind != "" || !slices.Equal(elements, v.Elements) {
			return v, fmt.Errorf("%s: expected elements differ from splice rendering (%s)", where, kind)
		}
		return v, nil
	}
	if _, kind := c.classifySplice(v); kind == "" {
		return v, fmt.Errorf("%s: a valid splice requires expect.elements", where)
	}
	if expect["output"] != nil {
		if v.Output, err = yamlString(expect["output"], where+".expect.output"); err != nil {
			return v, err
		}
		// D52: unknown keys are rejected in positive vectors only.
		keys := placeholderKeys(c, v.Template)
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			if _, ok := c.key(key); !ok || !c.keyPattern.MatchString(key) {
				return v, fmt.Errorf("%s: positive vector uses the key %q outside the allowlist", where, key)
			}
		}
	} else {
		if v.Error, err = yamlString(expect["error"], where+".expect.error"); err != nil {
			return v, err
		}
		if !slices.Contains(vectorErrorKinds, v.Error) {
			return v, fmt.Errorf("%s: unknown expected error %q", where, v.Error)
		}
	}
	output, kind, err := c.classify(ctx, v)
	if err != nil {
		return v, fmt.Errorf("%s: %w", where, err)
	}
	switch {
	case v.Error != "" && kind != v.Error:
		return v, fmt.Errorf("%s: expects %s, but the template gives %s", where, v.Error, describeKind(kind))
	case v.Error == "" && kind != "":
		return v, fmt.Errorf("%s: expects an output, but the template gives %s", where, kind)
	case v.Error == "" && output != v.Output:
		return v, fmt.Errorf("%s: expected output differs from the single-pass rendering %q", where, output)
	}
	return v, nil
}

func describeKind(kind string) string {
	if kind == "" {
		return "an output"
	}
	return kind
}

// parseContext accepts only allowlisted fields (D52): the server and node
// fields of the full keys, typed as declared, and vars whose names are
// environment names. An unknown field is rejected in every vector.
func (c *templateContract) parseContext(n *yaml.Node, where string, v *templateVector) error {
	sections := []string{variableSection, "splices"}
	for _, key := range c.Keys {
		if !slices.Contains(sections, key.Section) {
			sections = append(sections, key.Section)
		}
	}
	members, err := fields(n, where+".context", nil, sections)
	if err != nil {
		return err
	}
	for section, node := range members {
		if node.Kind != yaml.MappingNode {
			return fmt.Errorf("%s.context.%s must be a mapping", where, section)
		}
		for i := 0; i < len(node.Content); i += 2 {
			name, value := node.Content[i].Value, node.Content[i+1]
			field := fmt.Sprintf("%s.context.%s.%s", where, section, name)
			if section == "splices" {
				if v.Spec != "SPEC-0004" || !slices.ContainsFunc(c.Splices, func(s templateSplice) bool { return s.Key == name }) {
					return fmt.Errorf("%s: field outside the allowlist", field)
				}
				if v.Splices == nil {
					v.Splices = map[string][]string{}
				}
				flags, err := yamlStrings(value, field)
				if err != nil {
					return err
				}
				bytes := 0
				for _, flag := range flags {
					bytes += len(flag)
				}
				if len(flags) > 128 || bytes > 16<<10 {
					return fmt.Errorf("%s: splice exceeds argv limits", field)
				}
				v.Splices[name] = flags
				continue
			}
			if section == variableSection {
				if !envNamePattern.MatchString(name) {
					return fmt.Errorf("%s: field outside the allowlist", field)
				}
				if v.Vars[name], err = yamlString(value, field); err != nil {
					return err
				}
				continue
			}
			key, ok := c.key(section + "." + name)
			if !ok || key.Prefix {
				return fmt.Errorf("%s: field outside the allowlist", field)
			}
			if key.Integer {
				number, err := yamlInt(value, field)
				if err != nil {
					return err
				}
				v.Values[key.Name] = vectorValue{Integer: true, Int: number}
			} else {
				text, err := yamlString(value, field)
				if err != nil {
					return err
				}
				v.Values[key.Name] = vectorValue{Str: text}
			}
		}
	}
	return nil
}

// placeholderKeys lists the text of every complete placeholder, scanning as
// the grammar does; it stops at the first unterminated placeholder.
func placeholderKeys(c *templateContract, template string) []string {
	var keys []string
	for i := 0; i < len(template); {
		if !strings.HasPrefix(template[i:], c.Open) {
			i++
			continue
		}
		rest := template[i+len(c.Open):]
		end := strings.Index(rest, c.Close)
		if end < 0 {
			break
		}
		keys = append(keys, rest[:end])
		i += len(c.Open) + end + len(c.Close)
	}
	return keys
}

// classify is the generator's reference reading of a vector: a single
// left-to-right pass (§ Behavior 2) whose substituted values are never scanned
// again. It returns the rendering or the error class:
//
//   - syntax: an unterminated or empty placeholder, or a nested {{;
//   - unknown_key: placeholder text that is not an allowlisted key (it does
//     not match key_pattern, or matches it without being in keys);
//   - undeclared_variable: var.X whose X is not in the vector's vars;
//   - too_long: the template, the placeholder count or the rendering exceeds
//     its limit;
//   - value_invalid: in a special location, a substituted value does not
//     match the location's value pattern.
//
// In startup_shell a declared var.X renders as the literal text {{X}}
// (SPEC-0002 D65): its value is never read, so the output is the same for
// every choice of variable values.
//
// Every negative vector has exactly one defect, so the order of these checks
// does not decide a vector's class. A server or node key without a context
// value is a defect of the vector file itself.
func (c *templateContract) classify(ctx context.Context, v templateVector) (string, string, error) {
	if len(v.Template) > c.Limits.TemplateBytes {
		return "", "too_long", nil
	}
	// The output never grows beyond the rendered limit: once a write would
	// exceed it, nothing more is written and the scan only looks for the
	// other defects (S-07; a small vector must not expand into memory).
	var out strings.Builder
	overflow := false
	write := func(text string) {
		if overflow || out.Len()+len(text) > c.Limits.RenderedBytes {
			overflow = true
			return
		}
		out.WriteString(text)
	}
	count := 0
	loc := c.location(v.Location)
	// substitute writes one value, checked against the location's pattern.
	substitute := func(value string) bool {
		if loc != nil && !loc.valuePattern.MatchString(value) {
			return false
		}
		write(value)
		return true
	}
	allowed := map[string]bool{} // placeholder texts already matched against key_pattern
	for i := 0; i < len(v.Template); {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		if !strings.HasPrefix(v.Template[i:], c.Open) {
			next := strings.Index(v.Template[i:], c.Open)
			if next < 0 {
				next = len(v.Template) - i
			}
			write(v.Template[i : i+next])
			i += next
			continue
		}
		rest := v.Template[i+len(c.Open):]
		end := strings.Index(rest, c.Close)
		if end < 0 {
			return "", "syntax", nil
		}
		text := rest[:end]
		if text == "" || strings.Contains(text, c.Open) {
			return "", "syntax", nil
		}
		key, ok := c.key(text)
		if ok && !allowed[text] {
			ok = c.keyPattern.MatchString(text)
			allowed[text] = ok
		}
		if !ok {
			return "", "unknown_key", nil
		}
		if count++; count > c.Limits.PlaceholdersPerTemplate {
			return "", "too_long", nil
		}
		if key.Prefix {
			name := strings.TrimPrefix(text, key.Name)
			value, declared := v.Vars[name]
			switch {
			case !declared:
				return "", "undeclared_variable", nil
			case loc != nil && loc.Variables == variablesReference:
				write(c.Open + name + c.Close)
			case !substitute(value):
				return "", "value_invalid", nil
			}
		} else {
			value, present := v.Values[key.Name]
			if !present {
				return "", "", fmt.Errorf("context lacks a value for %s", key.Name)
			}
			rendered := value.Str
			if value.Integer {
				rendered = strconv.FormatInt(value.Int, 10)
			}
			if !substitute(rendered) {
				return "", "value_invalid", nil
			}
		}
		i += len(c.Open) + end + len(c.Close)
	}
	if overflow {
		return "", "too_long", nil
	}
	return out.String(), "", nil
}

// readEggContract reads both templating files with the catalog size bound
// and validates them under eggContractDeadline.
func readEggContract(template, vectors io.Reader) (*eggContract, error) {
	templateData, err := readBounded(template)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", templateSource, err)
	}
	vectorsData, err := readBounded(vectors)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", vectorsSource, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), eggContractDeadline)
	defer cancel()
	return parseEggContract(ctx, templateData, vectorsData)
}
