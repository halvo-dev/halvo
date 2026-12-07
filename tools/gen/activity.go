package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/halvo/halvo/internal/shared/ids"
	"go.yaml.in/yaml/v4"
	"go.yaml.in/yaml/v4/plugin/loaderlimits"
)

type activityProperty struct {
	Type     string   `yaml:"type" json:"type"`
	MaxLen   int      `yaml:"max_len,omitempty" json:"max_len,omitempty"`
	MaxItems int      `yaml:"max_items,omitempty" json:"max_items,omitempty"`
	Prefix   string   `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	Values   []string `yaml:"values,omitempty" json:"values,omitempty"`
	// Optional lets an id property be absent (SPEC-0011 amendment by
	// TASK-0111: admin:server.transfer-start's batch_id, absent for a single
	// transfer); present, it is validated as usual. Only id properties and
	// enumerated string properties (SPEC-0014 D56, D63: server:crashed's
	// restart_decision, which a previous-minor v1.9 node never sends).
	Optional bool `yaml:"optional,omitempty" json:"optional,omitempty"`
}

type activityEntry struct {
	Name          string                      `yaml:"name" json:"name"`
	Scope         string                      `yaml:"scope" json:"scope"`
	Subjects      []string                    `yaml:"subjects" json:"subjects"`
	Properties    map[string]activityProperty `yaml:"properties" json:"properties"`
	Webhook       bool                        `yaml:"webhook" json:"webhook"`
	Mail          *string                     `yaml:"mail" json:"mail"`
	TestOnly      *bool                       `yaml:"test_only,omitempty" json:"test_only,omitempty"`
	NodeAllowed   bool                        `yaml:"node_allowed" json:"node_allowed"`
	EmittedBy     string                      `yaml:"emitted_by" json:"emitted_by"`
	DescriptionEN string                      `yaml:"description_en" json:"description_en"`
	DescriptionDE string                      `yaml:"description_de" json:"description_de"`
}

// New catalogs use typed numeric/bool fields, unlike the legacy string-only
// error catalog. Keep the same bounded, alias-free, strict YAML loader.
func decodeTypedCatalog(r io.Reader, target any) error {
	data, err := readBounded(r)
	if err != nil {
		return err
	}
	limits := loaderlimits.New(loaderlimits.DepthValue(16), loaderlimits.AliasFunc(func(n, _ int) error {
		if n > 0 {
			return fmt.Errorf("catalog aliases are not allowed")
		}
		return nil
	}))
	return yaml.Load(data, target, yaml.WithKnownFields(), yaml.WithUniqueKeys(), yaml.WithPlugin(limits))
}

// The node prefix (SPEC-0014 D64) names daemon events about the node itself
// (node:maintenance.*); like halvo and auth it maps to another scope (admin).
var activityNamePattern = regexp.MustCompile(`^(server|account|admin|auth|node):[a-z_.-]+$`)
var activityKeyPattern = regexp.MustCompile(`^[a-z][a-z_]*$`)
var activityEmitterPattern = regexp.MustCompile(`^(daemon|panel/[a-z][a-z_]*)$`)

var activitySubjects = []string{"server", "user", "backup", "allocation", "subuser", "schedule", "task", "database", "database_host", "node", "egg", "backup_target", "webhook", "api_key", "passkey", "ssh_key", "identity", "identity_provider", "session", "role", "transfer", "transfer_batch", "mount", "update_run", "egg_index_source"}

// activitySubjectPrefixes maps every subject type to the ID prefix of its
// stored (global) ID; the Recorder validates subject IDs against it.
var activitySubjectPrefixes = map[string]ids.Prefix{
	"server": ids.Server, "user": ids.User, "backup": ids.Backup, "allocation": ids.Alloc, "subuser": ids.Subuser,
	"schedule": ids.Schedule, "task": ids.Task, "database": ids.Database, "database_host": ids.DatabaseHost,
	"node": ids.Node, "egg": ids.Egg, "backup_target": ids.BackupTarget, "webhook": ids.Webhook, "api_key": ids.Key,
	// SPEC-0009 D75 (TASK-0080).
	"passkey": ids.Passkey, "ssh_key": ids.SSHKey, "identity": ids.Identity, "identity_provider": ids.IdentityProvider, "session": ids.Session,
	// SPEC-0010 D50, SPEC-0009 D75 (TASK-0090); the DB constraint is TASK-0081's 00070.
	"role": ids.Role,
	// SPEC-0011 D42 (TASK-0103); the DB constraint is widened by TASK-0105's
	// 00090 and TASK-0106's 00091.
	"transfer": ids.Transfer, "transfer_batch": ids.TransferBatch, "mount": ids.Mount,
	// SPEC-0012 D47(5) (TASK-0111); the DB constraint is widened by
	// TASK-0114's 00092 and TASK-0116's 00093.
	"update_run": ids.UpdateRun, "egg_index_source": ids.EggIndexSource,
}

// Event mail is notification mail only. Token mails (account_setup,
// password_reset) and the test mail never travel through events: they go
// through mail.EnqueueAuth or the test endpoint (D35).
var activityMailTemplates = []string{"password_changed", "subuser_added", "subuser_removed", "install_finished", "reinstall_finished", "backup_finished", "restore_finished", "transfer_finished"}

// activityTemplateBase is the scalar part of the D24 regular payload; the
// generated allowlist adds properties.<key> for each catalog key.
var activityTemplateBase = []string{"event", "occurred_at", "actor.kind", "actor.id", "server.id", "server.name"}

type activityCatalog struct {
	Events []activityEntry `yaml:"events"`
	// NotRecorded is the D56/D59 list of write operations without an event.
	NotRecorded []string `yaml:"not_recorded"`
}

func activityIdentifier(name string) string {
	return identifier(strings.NewReplacer(":", "_", "-", "_").Replace(name))
}

func parseActivity(r io.Reader) ([]activityEntry, error) {
	c, err := parseActivityCatalog(r)
	return c.Events, err
}

func parseActivityCatalog(r io.Reader) (activityCatalog, error) {
	var c activityCatalog
	if err := decodeTypedCatalog(r, &c); err != nil {
		return activityCatalog{}, err
	}
	events, err := validateActivityEvents(c.Events)
	if err != nil {
		return activityCatalog{}, err
	}
	if len(c.NotRecorded) == 0 || len(c.NotRecorded) > 256 || !slices.IsSorted(c.NotRecorded) {
		return activityCatalog{}, fmt.Errorf("not_recorded must be a sorted, bounded operation list")
	}
	for i, id := range c.NotRecorded {
		if !operationIDPattern.MatchString(id) || (i > 0 && c.NotRecorded[i-1] == id) {
			return activityCatalog{}, fmt.Errorf("invalid or duplicate not_recorded operation: %q", id)
		}
	}
	c.Events = events
	return c, nil
}

func validateActivityEvents(events []activityEntry) ([]activityEntry, error) {
	c := struct{ Events []activityEntry }{events}
	if len(c.Events) == 0 {
		return nil, fmt.Errorf("empty activity catalog")
	}
	seen, identifiers := map[string]bool{}, map[string]bool{}
	for _, e := range c.Events {
		if e.Name == "halvo:webhook.test" {
			if e.TestOnly == nil || !*e.TestOnly || e.Webhook || e.Mail != nil || e.NodeAllowed {
				return nil, fmt.Errorf("invalid test-only event")
			}
		} else if !activityNamePattern.MatchString(e.Name) || e.TestOnly != nil {
			return nil, fmt.Errorf("invalid activity name or test_only: %s", e.Name)
		}
		id := activityIdentifier(e.Name)
		if seen[e.Name] || identifiers[id] {
			return nil, fmt.Errorf("duplicate event or generated identifier: %s", e.Name)
		}
		seen[e.Name], identifiers[id] = true, true
		if !activityEmitterPattern.MatchString(e.EmittedBy) {
			return nil, fmt.Errorf("missing or invalid emitted_by: %s", e.Name)
		}
		prefix, _, _ := strings.Cut(e.Name, ":")
		wantScope := prefix
		if prefix == "auth" {
			wantScope = "account"
		}
		if prefix == "halvo" || prefix == "node" {
			wantScope = "admin"
		}
		if e.Scope != wantScope || strings.TrimSpace(e.DescriptionEN) == "" || strings.TrimSpace(e.DescriptionDE) == "" {
			return nil, fmt.Errorf("invalid event metadata: %s", e.Name)
		}
		if e.Mail != nil && !slices.Contains(activityMailTemplates, *e.Mail) {
			return nil, fmt.Errorf("unknown or token mail template on an event: %s", e.Name)
		}
		if len(e.Subjects) > 32 || (e.Scope == "server" && !slices.Contains(e.Subjects, "server")) {
			return nil, fmt.Errorf("invalid subjects")
		}
		subjects := map[string]bool{}
		for _, s := range e.Subjects {
			if _, ok := activitySubjectPrefixes[s]; !ok || !slices.Contains(activitySubjects, s) || subjects[s] {
				return nil, fmt.Errorf("unknown or duplicate subject: %s", s)
			}
			subjects[s] = true
		}
		if e.NodeAllowed && !strings.HasPrefix(e.Name, "server:sftp.") && !strings.HasPrefix(e.Name, "server:file.") && e.Name != "server:crashed" && e.Name != "server:console.command" && !strings.HasPrefix(e.Name, "node:maintenance.") && e.Name != "node:runtime_vulnerable" {
			return nil, fmt.Errorf("invalid node event")
		}
		// SPEC-0014 D64: node events are the daemon's, about its own node only.
		if prefix == "node" && (!e.NodeAllowed || e.EmittedBy != "daemon" || !slices.Equal(e.Subjects, []string{"node"})) {
			return nil, fmt.Errorf("node events are daemon events with exactly the subject node: %s", e.Name)
		}
		if e.Properties == nil || len(e.Properties) > 16 {
			return nil, fmt.Errorf("properties require an allowlist of <=16 keys")
		}
		propertyIdentifiers := map[string]bool{}
		for k, p := range e.Properties {
			if !activityKeyPattern.MatchString(k) {
				return nil, fmt.Errorf("invalid property key")
			}
			field := identifier(k)
			if field == "Build" || propertyIdentifiers[field] {
				return nil, fmt.Errorf("conflicting property identifier")
			}
			propertyIdentifiers[field] = true
			if p.Optional && p.Type != "id" && (p.Type != "string" || len(p.Values) == 0) {
				return nil, fmt.Errorf("only id and enumerated string properties can be optional")
			}
			if len(p.Values) > 20 || (len(p.Values) > 0 && p.Type != "string") {
				return nil, fmt.Errorf("invalid string enumeration")
			}
			values := map[string]bool{}
			for _, value := range p.Values {
				if value == "" || len(value) > p.MaxLen || values[value] || strings.ContainsRune(value, 0) {
					return nil, fmt.Errorf("invalid string enumeration value")
				}
				values[value] = true
			}
			switch p.Type {
			case "string":
				if p.MaxLen < 1 || p.MaxLen > 512 || p.MaxItems != 0 || p.Prefix != "" {
					return nil, fmt.Errorf("invalid string bounds")
				}
			case "string_list":
				if p.MaxLen < 1 || p.MaxLen > 512 || p.MaxItems < 1 || p.MaxItems > 20 || p.Prefix != "" {
					return nil, fmt.Errorf("invalid list bounds")
				}
			case "id":
				if !slices.Contains(ids.Prefixes(), ids.Prefix(p.Prefix)) || p.MaxLen != 0 || p.MaxItems != 0 {
					return nil, fmt.Errorf("invalid ID prefix")
				}
			case "int", "bool":
				if p.MaxLen != 0 || p.MaxItems != 0 || p.Prefix != "" {
					return nil, fmt.Errorf("unexpected property bound")
				}
			default:
				return nil, fmt.Errorf("free-form or secret property type refused: %s", p.Type)
			}
		}
	}
	sort.Slice(c.Events, func(i, j int) bool { return c.Events[i].Name < c.Events[j].Name })
	return c.Events, nil
}

// Canonical encoding is shared verbatim with the generated runtime (D53).
func activityCanonical(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func renderActivityGo(entries []activityEntry, notRecorded []string) ([]byte, error) {
	var w sourceWriter
	w.line("// Code generated by go run ./tools/gen from contracts/activity.yaml; DO NOT EDIT.\npackage activity\n")
	w.line(`import ("bytes"; "encoding/json"; "fmt"; "slices"; "strings"; "unicode/utf8")`)
	w.line("type Name string\nconst (")
	for _, e := range entries {
		w.line("%s Name = %q", activityIdentifier(e.Name), e.Name)
	}
	w.line(")")
	w.line("const (MaxPropertyKeys=16; MaxPropertiesBytes=12288; MaxEventBytes=16384; MaxSubjects=32; MaxBatchEvents=500; MaxBatchBytes=262144)")
	w.line("type Property struct {Type string; MaxLen int; MaxItems int; Prefix string; Values []string; Optional bool}\ntype Definition struct {Name Name; Scope string; Subjects []string; Properties map[string]Property; Webhook bool; Mail string; TestOnly bool; NodeAllowed bool; EmittedBy string; DescriptionEN string; DescriptionDE string}")
	w.line("func All() []Name {return []Name{")
	for _, e := range entries {
		w.line("%s,", activityIdentifier(e.Name))
	}
	w.line("}}")
	w.line("func Describe(name Name) (Definition,bool) {switch name {")
	for _, e := range entries {
		mail := ""
		if e.Mail != nil {
			mail = *e.Mail
		}
		w.line("case %s: return Definition{Name:name,Scope:%q,Subjects:[]string{%s},Properties:map[string]Property{", activityIdentifier(e.Name), e.Scope, goStringItems(e.Subjects))
		for _, k := range sortedActivityKeys(e.Properties) {
			p := e.Properties[k]
			w.line("%q:{Type:%q,MaxLen:%d,MaxItems:%d,Prefix:%q,Values:[]string{%s},Optional:%t},", k, p.Type, p.MaxLen, p.MaxItems, p.Prefix, goStringItems(p.Values), p.Optional)
		}
		w.line("},Webhook:%t,Mail:%q,TestOnly:%t,NodeAllowed:%t,EmittedBy:%q,DescriptionEN:%q,DescriptionDE:%q},true", e.Webhook, mail, e.TestOnly != nil && *e.TestOnly, e.NodeAllowed, e.EmittedBy, e.DescriptionEN, e.DescriptionDE)
	}
	w.line("default:return Definition{},false}}")
	w.line("// SubjectPrefix returns the ID prefix of a subject type's stored (global) ID.")
	w.line("func SubjectPrefix(subjectType string) (string,bool) {switch subjectType {")
	for _, k := range sortedKeys(activitySubjectPrefixes) {
		w.line("case %q: return %q,true", k, string(activitySubjectPrefixes[k]))
	}
	w.line("default: return \"\",false}}")
	w.line("// TemplatePlaceholders is the D24 payload_template allowlist of one event: the regular payload's scalar paths and properties.<key>.")
	w.line("func TemplatePlaceholders(name Name) ([]string,bool) {switch name {")
	for _, e := range entries {
		w.line("case %s: return []string{%s},true", activityIdentifier(e.Name), goStringItems(activityPlaceholders(e)))
	}
	w.line("default: return nil,false}}")
	w.line("// NotRecorded lists the write operations that record no event (D56, D59); every other panel write operation has a catalog event.")
	w.line("func NotRecorded() []string {return []string{%s}}", goStringItems(notRecorded))
	w.line("%s", activityRuntime)
	for _, e := range entries {
		id := activityIdentifier(e.Name)
		w.line("type %sProperties struct {", id)
		for _, k := range sortedActivityKeys(e.Properties) {
			typ := map[string]string{"string": "string", "id": "string", "int": "int64", "bool": "bool", "string_list": "[]string"}[e.Properties[k].Type]
			tag := k
			if e.Properties[k].Optional {
				// An empty optional ID is absent, never "".
				tag += ",omitempty"
			}
			w.line("%s %s `json:%q`", identifier(k), typ, tag)
		}
		w.line("}")
		w.line("func (p %sProperties) Build() (map[string]any,error) {raw,err:=CanonicalJSON(p);if err!=nil{return nil,err};var values map[string]any; d:=json.NewDecoder(bytes.NewReader(raw));d.UseNumber();if err=d.Decode(&values);err!=nil{return nil,err};return values,ValidateProperties(%s,values)}", id, id)
	}
	return format.Source(w.Bytes())
}

func activityPlaceholders(e activityEntry) []string {
	out := slices.Clone(activityTemplateBase)
	for _, k := range sortedActivityKeys(e.Properties) {
		out = append(out, "properties."+k)
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func goStringItems(values []string) string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = fmt.Sprintf("%q", v)
	}
	return strings.Join(out, ",")
}
func sortedActivityKeys(m map[string]activityProperty) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

const activityRuntime = `
// CanonicalJSON uses compact encoding/json, HTML escaping off and invalid UTF-8 replacement.
func CanonicalJSON(v any) ([]byte,error) {var b bytes.Buffer;e:=json.NewEncoder(&b);e.SetEscapeHTML(false);if err:=e.Encode(v);err!=nil{return nil,err};return bytes.TrimSuffix(b.Bytes(),[]byte("\n")),nil}
// validID checks prefix, Crockford base32, UUIDv7 version and RFC 9562 variant.
// Generated packages cannot import internal/shared/ids (repository boundary).
func validID(prefix,s string) bool {
 if !strings.HasPrefix(s,prefix+"_")||len(s)!=len(prefix)+27{return false}
 raw:=s[len(prefix)+1:];alphabet:="0123456789abcdefghjkmnpqrstvwxyz"
 for i:=range len(raw) {d:=strings.IndexByte(alphabet,raw[i]);if d<0||(i==0&&d>7)||(i==10&&d>>1!=7)||(i==13&&d&12!=8){return false}}
 return true
}
// ValidateProperties validates the exact catalog shape: every key is a catalog key and every
// non-optional key is present (an optional id may be absent, never empty or null).
// Strings never contain U+0000: PostgreSQL text and jsonb refuse it (D59).
// Test-only payload construction is allowed here; Record must refuse Definition.TestOnly.
func ValidateProperties(name Name, values map[string]any) error {
 d,ok:=Describe(name);if !ok || values==nil || len(values)>len(d.Properties) || len(values)>MaxPropertyKeys{return fmt.Errorf("activity: unknown event or property set")}
 for k:=range values {if _,known:=d.Properties[k];!known{return fmt.Errorf("activity: unknown event or property set")}}
 for k,p:=range d.Properties {v,exists:=values[k];if !exists{if p.Optional{continue};return fmt.Errorf("activity: missing property %s",k)};valid:=false
 switch p.Type {
 case "string","id": s,ok:=v.(string);valid=ok && utf8.ValidString(s) && !strings.ContainsRune(s,0);if p.Type=="string" {valid=valid && len(s)<=p.MaxLen && (len(p.Values)==0||slices.Contains(p.Values,s))} else {valid=valid && validID(p.Prefix,s)}
 case "int":switch n:=v.(type){case int64,int:valid=true;case json.Number:_,err:=n.Int64();valid=err==nil}
 case "bool":_,valid=v.(bool)
 case "string_list":var list []string;switch a:=v.(type){case []string:if a==nil{return fmt.Errorf("activity: invalid list")};list=a;case []any:if a==nil{return fmt.Errorf("activity: invalid list")};for _,item:=range a {s,ok:=item.(string);if !ok{return fmt.Errorf("activity: invalid list")};list=append(list,s)};default:return fmt.Errorf("activity: invalid list")};valid=len(list)<=p.MaxItems;for _,s:=range list {valid=valid && utf8.ValidString(s) && !strings.ContainsRune(s,0) && len(s)<=p.MaxLen}
 };if !valid{return fmt.Errorf("activity: invalid property %s",k)}
 };raw,err:=CanonicalJSON(values);if err!=nil{return err};if len(raw)>MaxPropertiesBytes{return fmt.Errorf("activity: properties budget exceeded")};return nil
}

`

func renderActivityTS(entries []activityEntry, fixtures []byte) []byte {
	data, _ := json.MarshalIndent(entries, "", "  ")
	return []byte("// Code generated by go run ./tools/gen from contracts/activity.yaml and activity-fixtures.yaml; DO NOT EDIT.\nexport const activityCatalog = " + string(data) + " as const;\nexport type ActivityName = (typeof activityCatalog)[number]['name'];\nexport const activityLabels = Object.fromEntries(activityCatalog.map(e => [e.name, {en:e.description_en,de:e.description_de}])) as Record<ActivityName,{en:string;de:string}>;\nexport const activityFixtures = " + string(fixtures) + " as const;\n" + activityPlaceholdersTS(entries))
}

// The TS allowlist is the same data as TemplatePlaceholders (D24), so the
// template editor (TASK-0074) never hand-writes it.
func activityPlaceholdersTS(entries []activityEntry) string {
	m := map[string][]string{}
	for _, e := range entries {
		m[e.Name] = activityPlaceholders(e)
	}
	data, _ := json.MarshalIndent(m, "", "  ")
	return "export const activityTemplatePlaceholders = " + string(data) + " as const satisfies Record<ActivityName, readonly string[]>;\n"
}
