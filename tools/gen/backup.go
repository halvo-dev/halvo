package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// This deliberately small JSON Schema subset is sufficient for the versioned
// files. Unknown keywords fail generation rather than silently losing a bound.
type backupContract struct {
	schemas    [4]*jsonValue
	paths, kat []byte
	pathsJSON  []byte
}

// backupSchemas names the file schemas in backupContract.schemas order:
// SPEC-0006 D10, D21, D116, D117.
type backupSchema struct {
	fixture, goName, constName, format string
	limit                              int
}

var backupSchemas = []backupSchema{
	{"recovery-file", "RecoveryFile", "RecoveryFileSchema", "halvo.recovery/v1", 4 << 10},
	{"server-description", "ServerDescription", "ServerDescriptionSchema", "halvo.server-description/v1", 256 << 10},
	{"panel-profile", "PanelProfile", "PanelProfileSchema", "halvo.panel-profile/v1", 12 << 20},
	{"panel-profile-content", "PanelProfileContent", "PanelProfileContentSchema", "halvo.panel-profile-content/v1", 8 << 20},
}

// readBackupContract reads, in order: the recovery-file and server-description
// schemas, the path vectors, the KAT, the fixtures, and the two panel-profile
// schemas (appended last so earlier reader positions stay stable).
func readBackupContract(inputs [7]io.Reader) (backupContract, error) {
	var c backupContract
	for i, in := range []io.Reader{inputs[0], inputs[1], inputs[5], inputs[6]} {
		data, err := readBounded(in)
		if err != nil {
			return c, err
		}
		s, err := parseJSONTree(data, 16)
		if err != nil {
			return c, err
		}
		if err = checkBackupSchema(s, 0); err != nil {
			return c, err
		}
		c.schemas[i] = s
	}
	var err error
	c.paths, err = readBounded(inputs[2])
	if err != nil {
		return c, err
	}
	if err = validateRepositoryPaths(c.paths); err != nil {
		return c, err
	}
	var pathsValue map[string]interface{}
	if err = yaml.Load(c.paths, &pathsValue); err != nil {
		return c, err
	}
	if c.pathsJSON, err = json.Marshal(pathsValue); err != nil {
		return c, err
	}
	c.kat, err = readBounded(inputs[3])
	if err != nil {
		return c, err
	}
	if err = validateRecoveryKAT(c.kat, c.schemas[0]); err != nil {
		return c, err
	}
	data, err := readBounded(inputs[4])
	if err != nil {
		return c, err
	}
	fixtures, err := parseJSONTree(data, 16)
	if err != nil {
		return c, err
	}
	if fixtures.kind != jsonArray || len(fixtures.items) < 4 {
		return c, fmt.Errorf("missing backup schema fixtures")
	}
	var positive, negative [4]bool
	for _, f := range fixtures.items {
		n := f.field("schema")
		valid := f.field("valid")
		value := f.field("value")
		if n == nil || n.kind != jsonString || f.field("name") == nil || f.field("name").kind != jsonString || valid == nil || valid.kind != jsonBool || value == nil {
			return c, fmt.Errorf("malformed backup fixture")
		}
		i := slices.IndexFunc(backupSchemas, func(b backupSchema) bool { return b.fixture == n.str })
		if i < 0 {
			return c, fmt.Errorf("unknown fixture schema")
		}
		err = validateBackupFile(c.schemas[i], value)
		if (err == nil) != valid.b {
			if err != nil {
				return c, fmt.Errorf("fixture %s: %w", f.field("name").str, err)
			}
			return c, fmt.Errorf("rejecting fixture %s was accepted", f.field("name").str)
		}
		if valid.b {
			positive[i] = true
		} else {
			negative[i] = true
		}
	}
	if positive != [4]bool{true, true, true, true} || negative != [4]bool{true, true, true, true} {
		return c, fmt.Errorf("every file schema needs accepting and rejecting fixtures")
	}
	return c, nil
}

func checkBackupSchema(s *jsonValue, depth int) error {
	if s == nil || s.kind != jsonObject || depth > 12 {
		return fmt.Errorf("invalid backup schema depth or type")
	}
	allowed := []string{"$schema", "$id", "title", "description", "type", "properties", "required", "additionalProperties", "items", "maxItems", "minLength", "maxLength", "minimum", "maximum", "pattern", "format", "const", "enum"}
	for _, k := range s.keys {
		if !slices.Contains(allowed, k) {
			return fmt.Errorf("unsupported backup schema keyword %s", k)
		}
	}
	t := s.field("type")
	if t == nil {
		return fmt.Errorf("backup schema needs type")
	}
	types := []string{t.str}
	if t.kind == jsonArray {
		types = nil
		for _, v := range t.items {
			types = append(types, v.str)
		}
	}
	for _, kind := range types {
		if !slices.Contains([]string{"object", "array", "string", "integer", "boolean", "null"}, kind) {
			return fmt.Errorf("unsupported backup schema type %s", kind)
		}
	}
	switch types[0] {
	case "object":
		p, r, a := s.field("properties"), s.field("required"), s.field("additionalProperties")
		if p == nil || p.kind != jsonObject || r == nil || r.kind != jsonArray || a == nil || a.kind != jsonBool || a.b {
			return fmt.Errorf("backup objects must be closed and require every property")
		}
		var required []string
		for _, v := range r.items {
			required = append(required, v.str)
		}
		if !slices.Equal(required, p.keys) {
			return fmt.Errorf("backup required properties differ")
		}
		for _, k := range p.keys {
			if err := checkBackupSchema(p.field(k), depth+1); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
	case "array":
		if s.field("maxItems") == nil {
			return fmt.Errorf("unbounded backup array")
		}
		return checkBackupSchema(s.field("items"), depth+1)
	case "string":
		if s.field("maxLength") == nil && s.field("pattern") == nil && s.field("const") == nil && s.field("enum") == nil && s.field("format") == nil {
			return fmt.Errorf("unbounded backup string")
		}
		if p := s.field("pattern"); p != nil {
			if _, err := regexp.Compile(p.str); err != nil {
				return err
			}
		}
	case "integer":
		if s.field("minimum") == nil || s.field("maximum") == nil {
			return fmt.Errorf("unbounded backup integer")
		}
	}
	return nil
}

func schemaAllows(s *jsonValue, kind string) bool {
	t := s.field("type")
	if t.kind == jsonString {
		return t.str == kind
	}
	for _, v := range t.items {
		if v.str == kind {
			return true
		}
	}
	return false
}

// JSON Schema bounds individual fields; the file protocol also bounds its
// complete compact UTF-8 serialization before any consumer decodes it.
func validateBackupFile(schema, value *jsonValue) error {
	format := schema.field("properties").field("format").field("const")
	limit := 0
	for _, b := range backupSchemas {
		if format != nil && format.str == b.format {
			limit = b.limit
		}
	}
	if limit == 0 {
		return fmt.Errorf("unknown backup file schema")
	}
	data, err := marshalJSONValue(value)
	if err != nil {
		return err
	}
	if len(data) > limit {
		return fmt.Errorf("backup file exceeds %d bytes", limit)
	}
	return validateBackupValue(schema, value, "$")
}

func validateBackupValue(s, v *jsonValue, path string) error {
	fail := func() error { return fmt.Errorf("%s violates backup schema", path) }
	kind := map[jsonKind]string{jsonObject: "object", jsonArray: "array", jsonString: "string", jsonNumber: "integer", jsonBool: "boolean", jsonNull: "null"}[v.kind]
	if !schemaAllows(s, kind) {
		return fail()
	}
	// const and enum apply to every type, null included (JSON Schema), so
	// they run before the null early return.
	same := func(x *jsonValue) bool {
		return x.kind == v.kind && x.str == v.str && x.b == v.b && string(x.num) == string(v.num) && x.kind != jsonObject && x.kind != jsonArray
	}
	if c := s.field("const"); c != nil && !same(c) {
		return fail()
	}
	if e := s.field("enum"); e != nil {
		found := false
		for _, x := range e.items {
			if same(x) {
				found = true
			}
		}
		if !found {
			return fail()
		}
	}
	if v.kind == jsonNull {
		return nil
	}
	bound := func(key string, n int64, lower bool) bool {
		b := s.field(key)
		if b == nil {
			return true
		}
		limit, err := strconv.ParseInt(string(b.num), 10, 64)
		return err == nil && (lower && n >= limit || !lower && n <= limit)
	}
	switch v.kind {
	case jsonObject:
		p := s.field("properties")
		for _, k := range p.keys {
			if v.field(k) == nil {
				return fail()
			}
		}
		for _, k := range v.keys {
			child := p.field(k)
			if child == nil {
				return fail()
			}
			if err := validateBackupValue(child, v.field(k), path+"/"+k); err != nil {
				return err
			}
		}
	case jsonArray:
		if !bound("maxItems", int64(len(v.items)), false) {
			return fail()
		}
		for i, x := range v.items {
			if err := validateBackupValue(s.field("items"), x, fmt.Sprintf("%s/%d", path, i)); err != nil {
				return err
			}
		}
	case jsonString:
		n := int64(utf8.RuneCountInString(v.str))
		if !bound("minLength", n, true) || !bound("maxLength", n, false) {
			return fail()
		}
		if p := s.field("pattern"); p != nil {
			re, err := regexp.Compile(p.str)
			if err != nil || !re.MatchString(v.str) {
				return fail()
			}
		}
		if f := s.field("format"); f != nil {
			if f.str != "date-time" {
				return fail()
			}
			if _, err := time.Parse(time.RFC3339Nano, v.str); err != nil {
				return fail()
			}
		}
	case jsonNumber:
		n, err := strconv.ParseInt(string(v.num), 10, 64)
		if err != nil || !bound("minimum", n, true) || !bound("maximum", n, false) {
			return fail()
		}
	}
	return nil
}

func backupType(s *jsonValue, ts bool) string {
	t := s.field("type")
	if t.kind == jsonArray {
		base := *s
		base.fields = map[string]*jsonValue{}
		for k, v := range s.fields {
			base.fields[k] = v
		}
		base.fields["type"] = t.items[0]
		if ts {
			return backupType(&base, true) + " | null"
		}
		return "*" + backupType(&base, false)
	}
	switch t.str {
	case "object":
		var b strings.Builder
		if ts {
			b.WriteString("{\n")
		} else {
			b.WriteString("struct {\n")
		}
		p := s.field("properties")
		for _, k := range p.keys {
			typ := backupType(p.field(k), ts)
			if ts {
				fmt.Fprintf(&b, "%s: %s;\n", k, typ)
			} else {
				fmt.Fprintf(&b, "%s %s %s\n", identifier(k), typ, "`json:"+strconv.Quote(k)+"`")
			}
		}
		b.WriteString("}")
		return b.String()
	case "array":
		if ts {
			return "(" + backupType(s.field("items"), true) + ")[]"
		}
		return "[]" + backupType(s.field("items"), false)
	case "integer":
		if ts {
			return "number"
		}
		return "int64"
	case "boolean":
		if ts {
			return "boolean"
		}
		return "bool"
	case "string":
		if ts {
			if c := s.field("const"); c != nil {
				return strconv.Quote(c.str)
			}
		}
		return "string"
	}
	panic("validated backup schema has unknown type")
}

func renderBackupGo(c backupContract) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("// Code generated by go run ./tools/gen from contracts/backup/; DO NOT EDIT.\n// Package backup contains the versioned recovery, snapshot and panel-profile file types.\npackage backup\n")
	for i, s := range backupSchemas {
		fmt.Fprintf(&b, "// %s is the closed %s file schema; its serialized bound is %d bytes.\ntype %s %s\n", s.goName, s.format, s.limit, s.goName, backupType(c.schemas[i], false))
	}
	b.WriteString(backupVectorGoTypes)
	// Immutable string constants allow consumers to reuse the exact schemas/vectors.
	for i, s := range backupSchemas {
		data, err := marshalJSONValue(c.schemas[i])
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "const %s = %s\n", s.constName, strconv.Quote(string(data)))
	}
	fmt.Fprintf(&b, "const RepositoryPathVectors = %s\nconst RecoveryKnownAnswer = %s\n", strconv.Quote(string(c.paths)), strconv.Quote(string(c.kat)))
	return format.Source(b.Bytes())
}

func renderBackupTS(c backupContract) []byte {
	var b strings.Builder
	b.WriteString("// Code generated by go run ./tools/gen from contracts/backup/; DO NOT EDIT.\n")
	for i, s := range backupSchemas {
		fmt.Fprintf(&b, "export type %s = %s;\n", s.goName, backupType(c.schemas[i], true))
	}
	b.WriteString(backupVectorTSTypes)
	fmt.Fprintf(&b, "export const repositoryPathVectors = %s as const satisfies RepositoryPathsFile;\n", c.pathsJSON)
	fmt.Fprintf(&b, "export const recoveryKnownAnswer = %s as const satisfies RecoveryKnownAnswerVector;\n", strings.TrimSpace(string(c.kat)))
	return []byte(b.String())
}

// These two data files have no standalone JSON Schema. Their field contracts
// are validated by validateRepositoryPaths/validateRecoveryKAT above.
const backupVectorGoTypes = `
// RepositoryPathVector is a canonical D59 location fixture for one target.
type RepositoryPathVector struct {
 Kind string ` + "`json:\"kind\" yaml:\"kind\"`" + `
 Root string ` + "`json:\"root\" yaml:\"root\"`" + `
 Prefix string ` + "`json:\"prefix\" yaml:\"prefix\"`" + `
 GatewayURL string ` + "`json:\"gateway_url\" yaml:\"gateway_url\"`" + `
 RepositoryID string ` + "`json:\"repository_id\" yaml:\"repository_id\"`" + `
 Fingerprint string ` + "`json:\"fingerprint\" yaml:\"fingerprint\"`" + `
 RepositoryRoot string ` + "`json:\"repository_root\" yaml:\"repository_root\"`" + `
 RestURL string ` + "`json:\"rest_url\" yaml:\"rest_url\"`" + `
 RecoveryFile string ` + "`json:\"recovery_file\" yaml:\"recovery_file\"`" + `
 InstanceID string ` + "`json:\"instance_id\" yaml:\"instance_id\"`" + `
 CreatedAt string ` + "`json:\"created_at\" yaml:\"created_at\"`" + `
 ProfileFile string ` + "`json:\"profile_file\" yaml:\"profile_file\"`" + `
}
// RepositoryPathsFile contains the shared D59 vectors.
type RepositoryPathsFile struct {
 Format string ` + "`json:\"format\" yaml:\"format\"`" + `
 Vectors []RepositoryPathVector ` + "`json:\"vectors\" yaml:\"vectors\"`" + `
}
// RecoveryKnownAnswerVector uses deliberately public test entropy, never production secrets.
type RecoveryKnownAnswerVector struct {
 Format string ` + "`json:\"format\"`" + `
 SecretHex string ` + "`json:\"secret_hex\"`" + `
 Words []string ` + "`json:\"words\"`" + `
 IKMHex string ` + "`json:\"ikm_hex\"`" + `
 PublicKeyHex string ` + "`json:\"public_key_hex\"`" + `
 Fingerprint string ` + "`json:\"fingerprint\"`" + `
 EphemeralIKMHex string ` + "`json:\"ephemeral_ikm_hex\"`" + `
 Password string ` + "`json:\"password\"`" + `
 File RecoveryFile ` + "`json:\"file\"`" + `
}
`

const backupVectorTSTypes = `
export type RepositoryPathVector = {
 kind: "gateway_disk" | "gateway_s3" | "node_local";
 root: string; prefix: string; gateway_url: string; repository_id: string;
 fingerprint: string; repository_root: string; rest_url: string; recovery_file: string;
 instance_id: string; created_at: string; profile_file: string;
};
export type RepositoryPathsFile = { format: "halvo.repository-paths/v1"; vectors: readonly RepositoryPathVector[] };
/** Deliberately public contract test entropy, never production secrets. */
export type RecoveryKnownAnswerVector = {
 format: "halvo.recovery-kat/v1"; secret_hex: string; words: readonly string[];
 ikm_hex: string; public_key_hex: string; fingerprint: string;
 ephemeral_ikm_hex: string; password: string; file: RecoveryFile;
};
`

func marshalJSONValue(v *jsonValue) ([]byte, error) {
	var value interface{}
	switch v.kind {
	case jsonObject:
		m := map[string]json.RawMessage{}
		for _, k := range v.keys {
			b, err := marshalJSONValue(v.field(k))
			if err != nil {
				return nil, err
			}
			m[k] = b
		}
		value = m
	case jsonArray:
		a := []json.RawMessage{}
		for _, x := range v.items {
			b, err := marshalJSONValue(x)
			if err != nil {
				return nil, err
			}
			a = append(a, b)
		}
		value = a
	case jsonString:
		value = v.str
	case jsonNumber:
		value = v.num
	case jsonBool:
		value = v.b
	}
	return json.Marshal(value)
}
