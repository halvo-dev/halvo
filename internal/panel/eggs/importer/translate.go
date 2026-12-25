package importer

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/gen/egg"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/shared/units"
)

// Defaults of § Import translation (sources have no such values).
const (
	DefaultInstallTimeout = 1800
	DefaultStopTimeout    = 30
	DefaultStartupTimeout = 300
	DefaultPort           = 25565
	MaxUpdateURLBytes     = 2048
)

type translator struct {
	b          *budget
	root       *Node
	format     string
	issues     []Issue
	sourceUUID *string
	updateURL  *string
	// srcPrefix is the source pointer of a native definition.
	srcPrefix string
	// rename maps a source variable name to its Halvo env_name.
	rename map[string]string
}

func optPtr(p string) *string {
	if p == "" {
		return nil
	}
	p = truncateBytes(p, MaxPointerBytes)
	return &p
}

func (t *translator) add(sev, code, src, tgt, detail string) {
	t.issues = append(t.issues, Issue{
		Severity: sev, Code: code, SourcePointer: optPtr(src), TargetPointer: optPtr(tgt),
		Detail: truncateBytes(detail, MaxDetailBytes),
	})
}

func (t *translator) errorf(code, src, tgt, f string, a ...any) {
	t.add(SeverityError, code, src, tgt, fmt.Sprintf(f, a...))
}

func (t *translator) warnf(code, src, tgt, f string, a ...any) {
	t.add(SeverityWarning, code, src, tgt, fmt.Sprintf(f, a...))
}

func (t *translator) infof(code, src, tgt, f string, a ...any) {
	t.add(SeverityInfo, code, src, tgt, fmt.Sprintf(f, a...))
}

// native decodes a halvo.egg/v1 definition at src strictly as an
// EggDefinition, without translation; decode failures leave no definition.
func (t *translator) native(n *Node, src string) *format.Definition {
	t.srcPrefix = src
	def, errs := format.Decode("", toJSONTree(n))
	if len(errs) > 0 {
		for _, e := range errs {
			t.errorf(CodeFieldInvalid, src+e.Pointer, e.Pointer, "The definition does not match the schema at %s.", quote(src+e.Pointer))
		}
		return nil
	}
	return &def
}

// envelope reads the native export file halvo.egg-export/v1 (ADR-0048 §1):
// the definition strictly, its uuid as the source UUID and its update_url.
func (t *translator) envelope() (*format.Definition, error) {
	n := t.root.Get("definition")
	if n == nil || n.Kind != Object {
		return nil, invalid("The halvo.egg-export/v1 source has no definition object.")
	}
	t.readUpdateURL(t.root, "")
	t.readUUID()
	if t.root.Get("icon") != nil && t.root.Get("icon").Kind != Null {
		t.infof(CodeFieldIgnored, "/icon", "", "The egg icon is not imported.")
	}
	for _, k := range t.root.Keys {
		switch k {
		case "format", "exported_at", "uuid", "update_url", "icon", "definition":
		default:
			t.warnf(CodeFieldIgnored, pointer("", k), "", "The member %s is unknown and was ignored.", quote(k))
		}
	}
	return t.native(n, "/definition"), nil
}

// toJSONTree converts the ordered tree into jsonbody values (duplicate keys
// were rejected while parsing, so no member is lost).
func toJSONTree(n *Node) any {
	switch n.Kind {
	case Object:
		o := jsonbody.Object{}
		for i, k := range n.Keys {
			o[k] = toJSONTree(n.Vals[i])
		}
		return o
	case Array:
		a := make([]any, 0, len(n.Items))
		for _, e := range n.Items {
			a = append(a, toJSONTree(e))
		}
		return a
	case String:
		return n.Text
	case Number:
		return json.Number(n.Text)
	case Bool:
		return n.Bool
	default:
		return nil
	}
}

// validate turns every validator failure of the final definition into an
// error issue, unless an error issue already covers that pointer or an
// ancestor of it.
func (t *translator) validate(def format.Definition) {
	covered := func(p string) bool {
		for _, i := range t.issues {
			if i.Severity != SeverityError || i.TargetPointer == nil {
				continue
			}
			tp := *i.TargetPointer
			if tp == p || strings.HasPrefix(p, tp+"/") {
				return true
			}
		}
		return false
	}
	for _, e := range format.Validate(def) {
		if covered(e.Pointer) {
			continue
		}
		code := CodeFieldInvalid
		switch {
		case e.Pointer == "":
			code = CodeLimitExceeded
		case strings.HasSuffix(e.Pointer, "/default"):
			code = CodeDefaultInvalid
		case strings.HasSuffix(e.Pointer, "/ref"), e.Pointer == "/install/image":
			code = CodeImageInvalid
		case strings.HasPrefix(e.Pointer, "/startup/") && strings.HasSuffix(e.Pointer, "/argv/0"):
			if i, err := strconv.Atoi(strings.Split(e.Pointer, "/")[2]); err == nil && i < len(def.Startup) &&
				format.CheckProgram(def.Startup[i].Argv) != format.ProgramOK {
				code = CodeStartupShellInterpreter
			}
		}
		src := ""
		if t.format == FormatHalvo {
			src = t.srcPrefix + e.Pointer
		}
		where := e.Pointer
		if where == "" {
			where = "/"
		}
		t.errorf(code, src, e.Pointer, "The definition fails validation at %s.", quote(where))
	}
}

// str reads an optional string member; a non-string is reported.
func (t *translator) str(n *Node, key, src string) (string, bool) {
	v := n.Get(key)
	if v == nil || v.Kind == Null {
		return "", false
	}
	switch v.Kind {
	case String:
		return v.Text, true
	case Number:
		return v.Text, true
	case Bool:
		return strconv.FormatBool(v.Bool), true
	}
	t.warnf(CodeFieldInvalid, pointer(src, key), "", "The member %s is not a string and was ignored.", quote(key))
	return "", false
}

func (t *translator) pelican() bool {
	return t.format == FormatPLCNv1 || t.format == FormatPLCNv2 || t.format == FormatPLCNv3
}

func (t *translator) translate() (format.Definition, error) {
	r := t.root
	def := format.Definition{
		Format: format.FormatV1, Tags: []string{}, Features: []string{}, FileDenylist: []string{},
		DefaultPort: DefaultPort, StopTimeoutSeconds: DefaultStopTimeout, StartupTimeoutSeconds: DefaultStartupTimeout,
		Started: format.Started{Substrings: []string{}, Regexes: []string{}}, ConfigFiles: []format.ConfigFile{},
		Variables: []format.Variable{},
	}
	t.meta()
	t.identity(&def)
	if t.pelican() {
		t.tags(&def)
	}
	t.features(&def)
	t.images(&def)
	t.denylist(&def)
	script := ""
	if s, ok := r.Get("scripts").Get("installation").Get("script").Str(); ok {
		script = s
	}
	if err := t.variables(&def, script); err != nil {
		return def, err
	}
	if err := t.b.tick(); err != nil {
		return def, err
	}
	t.startup(&def)
	cfg, err := t.config()
	if err != nil {
		return def, err
	}
	t.stop(&def, cfg)
	t.started(&def, cfg)
	if err := t.files(&def, cfg); err != nil {
		return def, err
	}
	t.install(&def)
	t.ignored(cfg)
	t.inheritance(cfg)
	return def, t.b.tick()
}

// meta reads source.update_url and the source UUID: Pelican's, and the one
// Halvo's own PTDL_v2 export adds so a re-export upserts (ADR-0048 §1.2).
func (t *translator) meta() {
	t.readUpdateURL(t.root.Get("meta"), "/meta")
	if t.pelican() || t.format == FormatPTDLv2 {
		t.readUUID()
	}
}

func (t *translator) readUpdateURL(n *Node, src string) {
	if u, ok := t.str(n, "update_url", src); ok && u != "" {
		if strings.HasPrefix(u, "https://") && len(u) <= MaxUpdateURLBytes && format.ValidValueText(u) {
			t.updateURL = &u
		} else {
			t.warnf(CodeFieldInvalid, src+"/update_url", "", "The update URL is not an https URL of at most 2048 bytes and was dropped.")
		}
	}
}

func (t *translator) readUUID() {
	if u, ok := t.str(t.root, "uuid", ""); ok {
		if uuidRe.MatchString(u) {
			l := strings.ToLower(u)
			t.sourceUUID = &l
		} else {
			t.warnf(CodeFieldInvalid, "/uuid", "", "The uuid is not a UUID and was dropped.")
		}
	}
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (t *translator) identity(def *format.Definition) {
	name, _ := t.str(t.root, "name", "")
	if strings.TrimSpace(name) == "" {
		t.errorf(CodeFieldMissing, "/name", "/name", "The egg has no name.")
	}
	if n := truncateChars(name, format.MaxNameChars); n != name {
		t.warnf(CodeLimitExceeded, "/name", "/name", "The name was truncated to 64 characters.")
		name = n
	}
	def.Name = name
	author, _ := t.str(t.root, "author", "")
	if a := truncateBytes(author, format.MaxAuthorBytes); a != author {
		t.warnf(CodeLimitExceeded, "/author", "/author", "The author was truncated to 254 bytes.")
		author = a
	}
	def.Author = author
	desc, _ := t.str(t.root, "description", "")
	if d := truncateBytes(desc, format.MaxDescriptionBytes); d != desc {
		t.warnf(CodeLimitExceeded, "/description", "/description", "The description was truncated to 4096 bytes.")
		desc = d
	}
	def.Description = desc
}

var tagRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func (t *translator) tags(def *format.Definition) {
	list, ok := items(t.root.Get("tags"))
	if !ok {
		t.warnf(CodeFieldInvalid, "/tags", "", "The tags are not an array and were dropped.")
		return
	}
	for i, e := range list {
		src := pointerIdx("/tags", i)
		s, ok := e.Str()
		tag := strings.ToLower(s)
		switch {
		case !ok || !tagRe.MatchString(tag):
			t.warnf(CodeFieldInvalid, src, "", "The tag %s is invalid and was dropped.", quote(s))
		case slices.Contains(def.Tags, tag):
		case len(def.Tags) >= format.MaxTags:
			t.warnf(CodeLimitExceeded, src, "/tags", "More than 16 tags; the tag %s was dropped.", quote(tag))
		default:
			def.Tags = append(def.Tags, tag)
		}
	}
}

func (t *translator) features(def *format.Definition) {
	list, ok := items(t.root.Get("features"))
	if !ok {
		t.warnf(CodeFieldInvalid, "/features", "", "The features are not an array and were dropped.")
		return
	}
	for i, e := range list {
		s, _ := e.Str()
		switch {
		case !slices.Contains(format.Features, s):
			t.warnf(CodeFeatureUnknown, pointerIdx("/features", i), "", "The feature %s is unknown and was dropped.", quote(s))
		case !slices.Contains(def.Features, s):
			def.Features = append(def.Features, s)
		}
	}
}

// uniqueLabel returns label truncated to 64 characters and unique among
// labels.
func uniqueLabel(label string, labels []string) string {
	l := truncateChars(label, format.MaxLabelChars)
	for i := 2; slices.Contains(labels, l); i++ {
		suffix := " (" + strconv.Itoa(i) + ")"
		l = truncateChars(label, format.MaxLabelChars-len(suffix)) + suffix
	}
	return l
}

func (t *translator) addImage(def *format.Definition, label, ref, src string) {
	tgt := pointerIdx("/images", len(def.Images))
	if len(def.Images) >= format.MaxImages {
		t.warnf(CodeLimitExceeded, src, "/images", "More than 16 images; %s was dropped.", quote(ref))
		return
	}
	if !format.ValidImageRef(ref) {
		t.errorf(CodeImageInvalid, src, tgt+"/ref", "The image reference %s is invalid.", quote(ref))
	}
	var labels []string
	for _, im := range def.Images {
		labels = append(labels, im.Label)
	}
	if strings.TrimSpace(label) == "" {
		label = ref
	}
	l := uniqueLabel(label, labels)
	if l != label {
		t.warnf(CodeLimitExceeded, src, tgt+"/label", "The image label was shortened or made unique: %s.", quote(l))
	}
	def.Images = append(def.Images, format.Image{Label: l, Ref: ref})
}

func (t *translator) images(def *format.Definition) {
	if t.format == FormatPTDLv1 {
		imgs := t.root.Get("images")
		single, hasSingle := t.root.Get("image").Str()
		if imgs != nil && imgs.Kind == Array && len(imgs.Items) > 0 {
			var refs []string
			for i, e := range imgs.Items {
				s, ok := e.Str()
				if !ok {
					t.errorf(CodeImageInvalid, pointerIdx("/images", i), "", "An image reference is not a string.")
					continue
				}
				refs = append(refs, s)
				t.addImage(def, s, s, pointerIdx("/images", i))
			}
			if hasSingle && !slices.Contains(refs, single) {
				t.infof(CodeFieldIgnored, "/image", "", "Both image and images are present; image %s was ignored.", quote(single))
			}
		} else if hasSingle && single != "" {
			t.addImage(def, single, single, "/image")
		}
	} else if di := t.root.Get("docker_images"); di != nil && di.Kind == Object {
		for i, k := range di.Keys {
			src := pointer("/docker_images", k)
			ref, ok := di.Vals[i].Str()
			if !ok {
				t.errorf(CodeImageInvalid, src, "", "The image reference of %s is not a string.", quote(k))
				continue
			}
			t.addImage(def, k, ref, src)
		}
	}
	if len(def.Images) == 0 {
		t.errorf(CodeFieldMissing, "", "/images", "The egg has no image.")
	}
}

func (t *translator) denylist(def *format.Definition) {
	n := t.root.Get("file_denylist")
	list, ok := items(n)
	type entry struct {
		key   int
		value *Node
	}
	var entries []entry
	if n != nil && n.Kind == Object && len(n.Keys) > 0 {
		ok = true
		for i, key := range n.Keys {
			index, err := strconv.Atoi(key)
			if err != nil || index < 0 || strconv.Itoa(index) != key {
				ok = false
				break
			}
			entries = append(entries, entry{key: index, value: n.Vals[i]})
		}
		if ok {
			slices.SortFunc(entries, func(a, b entry) int { return cmp.Compare(a.key, b.key) })
			list = make([]*Node, 0, len(entries))
			for _, e := range entries {
				list = append(list, e.value)
			}
			t.infof(CodeFieldIgnored, "/file_denylist", "/file_denylist", "Numeric file denylist keys were replaced by array positions in numeric key order.")
		}
	}
	if !ok {
		t.warnf(CodeFieldInvalid, "/file_denylist", "", "The file denylist is not an array or an object with canonical decimal integer keys and was dropped.")
		return
	}
	for i, e := range list {
		src := pointerIdx("/file_denylist", i)
		if len(entries) > 0 {
			src = pointerIdx("/file_denylist", entries[i].key)
		}
		s, ok := e.Str()
		switch {
		case !ok || s == "" || len(s) > format.MaxDenylistBytes || strings.ContainsRune(s, 0) || controlAt(s) >= 0:
			t.warnf(CodeFieldInvalid, src, "", "A file denylist entry is invalid and was dropped.")
		case len(def.FileDenylist) >= format.MaxDenylist:
			t.warnf(CodeLimitExceeded, src, "/file_denylist", "More than 128 file denylist entries; the rest was dropped.")
			return
		default:
			def.FileDenylist = append(def.FileDenylist, s)
		}
	}
}

var envNameRe = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)

type srcVar struct {
	v    format.Variable
	sort int64
	pos  int
}

// variables translates the variables (before startup and config files, so
// templates can be rewritten to the final names).
func (t *translator) variables(def *format.Definition, script string) error {
	t.rename = map[string]string{}
	list, ok := items(t.root.Get("variables"))
	if !ok {
		t.errorf(CodeFieldInvalid, "/variables", "", "The variables are not an array.")
		return nil
	}
	var kept []srcVar
	var scriptRefs []Issue
	taken := map[string]bool{}
	for i, e := range list {
		if err := t.b.tick(); err != nil {
			return err
		}
		src := pointerIdx("/variables", i)
		if e.Kind != Object {
			t.errorf(CodeFieldInvalid, src, "", "A variable is not an object and was dropped.")
			continue
		}
		old, _ := t.str(e, "env_variable", src)
		env, renamed := old, false
		if !envNameRe.MatchString(env) {
			norm := strings.ReplaceAll(strings.ToUpper(env), "-", "_")
			if !envNameRe.MatchString(norm) {
				t.errorf(CodeFieldInvalid, src+"/env_variable", "", "The variable %s has an invalid environment name and was dropped.", quote(old))
				continue
			}
			env, renamed = norm, true
		}
		if format.Reserved(env) {
			pref := "EGG_" + env
			if !envNameRe.MatchString(pref) {
				t.errorf(CodeFieldInvalid, src+"/env_variable", "", "The variable %s uses a reserved name and cannot be renamed.", quote(old))
				continue
			}
			env, renamed = pref, true
			if script != "" && strings.Contains(script, old) {
				scriptRefs = append(scriptRefs, Issue{Severity: SeverityWarning, Code: CodeScriptReferencesRenamed,
					SourcePointer: optPtr("/scripts/installation/script"), TargetPointer: optPtr("/install/script"),
					Detail: truncateBytes(fmt.Sprintf("The install script refers to %s, which was renamed to %s; the script is not rewritten.", quote(old), quote(env)), MaxDetailBytes)})
			}
		}
		if taken[env] {
			t.errorf(CodeDuplicate, src+"/env_variable", "", "The variable %s duplicates another variable and was dropped.", quote(env))
			continue
		}
		if len(kept) >= format.MaxVariables {
			t.warnf(CodeLimitExceeded, src, "/variables", "More than 64 variables; %s was dropped.", quote(env))
			continue
		}
		taken[env] = true
		if old != "" {
			if _, dup := t.rename[old]; !dup {
				t.rename[old] = env
			}
		}
		v, err := t.variable(e, src, len(kept), env)
		if err != nil {
			return err
		}
		if renamed {
			t.warnf(CodeVariableRenamed, src+"/env_variable", pointerIdx("/variables", len(kept))+"/env_name",
				"The variable %s was renamed to %s.", quote(old), quote(env))
		}
		sv := srcVar{v: v, sort: 1 << 62, pos: len(kept)}
		if s := e.Get("sort"); s != nil && s.Kind == Number && s.IsInt {
			sv.sort = s.Int
		}
		kept = append(kept, sv)
	}
	slices.SortStableFunc(kept, func(a, b srcVar) int {
		switch {
		case a.sort < b.sort:
			return -1
		case a.sort > b.sort:
			return 1
		}
		return 0
	})
	// The issue target pointers were written with the source position;
	// fix them up to the sorted position.
	moved := map[int]int{}
	for i, k := range kept {
		def.Variables = append(def.Variables, k.v)
		moved[k.pos] = i
	}
	t.remapVariablePointers(moved)
	t.issues = append(t.issues, scriptRefs...)
	return nil
}

func (t *translator) remapVariablePointers(moved map[int]int) {
	for i := range t.issues {
		tp := t.issues[i].TargetPointer
		if tp == nil || !strings.HasPrefix(*tp, "/variables/") {
			continue
		}
		parts := strings.SplitN((*tp)[len("/variables/"):], "/", 2)
		pos, err := strconv.Atoi(parts[0])
		if err != nil {
			continue
		}
		if to, ok := moved[pos]; ok && to != pos {
			np := "/variables/" + strconv.Itoa(to)
			if len(parts) == 2 {
				np += "/" + parts[1]
			}
			t.issues[i].TargetPointer = &np
		}
	}
}

// items returns the elements of an array; an empty object counts as an
// empty array (PHP exporters write [] as {}). ok is false for anything
// else.
func items(n *Node) ([]*Node, bool) {
	switch {
	case n == nil || n.Kind == Null:
		return nil, true
	case n.Kind == Array:
		return n.Items, true
	case n.Kind == Object && len(n.Keys) == 0:
		return nil, true
	}
	return nil, false
}

func truthy(n *Node) bool {
	if n == nil {
		return false
	}
	switch n.Kind {
	case Bool:
		return n.Bool
	case Number:
		return n.Text != "0"
	case String:
		return n.Text == "1" || strings.EqualFold(n.Text, "true")
	}
	return false
}

func (t *translator) variable(e *Node, src string, pos int, env string) (format.Variable, error) {
	tgt := pointerIdx("/variables", pos)
	v := format.Variable{EnvName: env}
	name, _ := t.str(e, "name", src)
	if strings.TrimSpace(name) == "" {
		t.warnf(CodeFieldMissing, src+"/name", tgt+"/name", "The variable %s has no name; its environment name is used.", quote(env))
		name = env
	}
	if n := truncateChars(name, format.MaxVarNameChars); n != name {
		t.warnf(CodeLimitExceeded, src+"/name", tgt+"/name", "The variable name was truncated to 64 characters.")
		name = n
	}
	v.Name = name
	desc, _ := t.str(e, "description", src)
	if d := truncateBytes(desc, format.MaxVarDescBytes); d != desc {
		t.warnf(CodeLimitExceeded, src+"/description", tgt+"/description", "The variable description was truncated to 1024 bytes.")
		desc = d
	}
	v.Description = desc
	if d := e.Get("default_value"); d != nil {
		switch d.Kind {
		case String:
			v.Default = d.Text
		case Bool:
			v.Default = strconv.FormatBool(d.Bool)
		case Number:
			v.Default = d.Text
		case Null:
		default:
			t.errorf(CodeDefaultInvalid, src+"/default_value", tgt+"/default", "The default value is not a scalar.")
		}
	}
	viewable, editable := truthy(e.Get("user_viewable")), truthy(e.Get("user_editable"))
	switch {
	case !viewable && editable:
		v.UserAccess = "hidden"
		t.warnf(CodeVariableAccessAdjusted, src, tgt+"/user_access", "The variable is editable but not viewable; it is hidden.")
	case !viewable:
		v.UserAccess = "hidden"
	case !editable:
		v.UserAccess = "read"
	default:
		v.UserAccess = "write"
	}
	list, ri, err := rulesOf(e.Get("rules"))
	if err != nil {
		return v, err
	}
	rules, ti := TranslateRules(list, v.Default)
	for _, i := range append(ri, ti...) {
		t.add(i.Severity, i.Code, src+"/rules", tgt+"/rules", i.Detail)
	}
	v.Rules = rules
	if format.CheckValue(rules, v.Default) != nil {
		t.errorf(CodeDefaultInvalid, src+"/default_value", tgt+"/default", "The default value %s violates the translated rules.", quote(v.Default))
	}
	if e.Has("field_type") {
		t.infof(CodeFieldIgnored, src+"/field_type", "", "The field type is not used by Halvo.")
	}
	return v, nil
}

// placeholderMap is the fixed rewrite table of § Import translation. The
// four memory placeholders meant the JVM heap; they become server.heap_mib
// (SPEC-0004 D18), so an imported egg runs with a heap below its container.
var placeholderMap = map[string]string{
	"SERVER_MEMORY": "server.heap_mib", "server.build.memory": "server.heap_mib",
	"server.build.memory_limit": "server.heap_mib", "env.SERVER_MEMORY": "server.heap_mib",
	"SERVER_PORT": "server.container_port", "server.build.default.port": "server.container_port",
	"server.allocations.default.port": "server.container_port", "server.build.env.SERVER_PORT": "server.container_port",
	"env.SERVER_PORT": "server.container_port",
	"SERVER_IP":       "server.ip", "server.build.default.ip": "server.ip", "server.allocations.default.ip": "server.ip",
	"env.SERVER_IP":    "server.ip",
	"server.build.cpu": "server.cpu_percent", "server.build.disk": "server.disk_mib", "server.uuid": "server.id",
	"config.docker.interface": "node.gateway_ipv4", "config.docker.network.interface": "node.gateway_ipv4",
}

var variableForms = []string{"", "env.", "server.build.env.", "server.build.environment.", "server.environment."}

// rewrite rewrites the placeholders of one source template textually by
// the fixed table; it never evaluates anything and scans the source once.
func (t *translator) rewrite(tpl, src, tgt string) string {
	var out strings.Builder
	rest := tpl
	seen := map[string]bool{}
	for {
		open := strings.Index(rest, "{{")
		if open < 0 {
			out.WriteString(rest)
			return out.String()
		}
		closeAt := strings.Index(rest[open+2:], "}}")
		if closeAt < 0 {
			out.WriteString(rest)
			return out.String()
		}
		out.WriteString(rest[:open])
		raw := rest[open+2 : open+2+closeAt]
		rest = rest[open+2+closeAt+2:]
		key := strings.TrimSpace(raw)
		target, ok := placeholderMap[key]
		if !ok {
			for _, f := range variableForms {
				if name, isForm := strings.CutPrefix(key, f); isForm {
					if env, declared := t.rename[name]; declared {
						target, ok = "var."+env, true
						break
					}
				}
			}
		}
		if !ok {
			t.errorf(CodePlaceholderUnknown, src, tgt, "The placeholder %s is unknown.", quote("{{"+raw+"}}"))
			out.WriteString("{{" + raw + "}}")
			continue
		}
		if !seen[key] {
			t.infof(CodePlaceholderRewritten, src, tgt, "%s was rewritten to %s.", quote("{{"+raw+"}}"), quote("{{"+target+"}}"))
		}
		seen[key] = true
		out.WriteString("{{" + target + "}}")
	}
}

func (t *translator) startup(def *format.Definition) {
	type entry struct{ label, text, src string }
	var entries []entry
	if t.format == FormatPLCNv3 {
		sc := t.root.Get("startup_commands")
		if sc != nil && sc.Kind == Object {
			for i, k := range sc.Keys {
				src := pointer("/startup_commands", k)
				s, ok := sc.Vals[i].Str()
				if !ok {
					t.errorf(CodeFieldInvalid, src, "", "The startup command %s is not a string.", quote(k))
					continue
				}
				entries = append(entries, entry{k, s, src})
			}
		}
	} else if s, ok := t.root.Get("startup").Str(); ok {
		entries = append(entries, entry{"Default", s, "/startup"})
	}
	if len(entries) == 0 {
		t.errorf(CodeFieldMissing, "", "/startup", "The egg has no startup command.")
		return
	}
	var labels []string
	for _, e := range entries {
		if len(def.Startup) >= format.MaxStartupCommands {
			t.warnf(CodeLimitExceeded, e.src, "/startup", "More than 16 startup commands; %s was dropped.", quote(e.label))
			continue
		}
		tgt := pointerIdx("/startup", len(def.Startup))
		label := uniqueLabel(e.label, labels)
		if strings.TrimSpace(e.label) == "" {
			label = uniqueLabel("Default", labels)
		}
		labels = append(labels, label)
		argv, err := Tokenize(e.text)
		var te *TokenError
		switch {
		case errors.Is(err, ErrEmptyStartup):
			t.errorf(CodeFieldMissing, e.src, tgt+"/argv", "The startup command is empty.")
			argv = []string{}
		case errors.As(err, &te):
			t.errorf(CodeStartupShellConstruct, e.src, tgt+"/argv", "The startup command uses a shell construct: %s; Halvo runs it without a shell.", te.Error())
			argv = []string{truncateBytes(e.text, egg.MaxTemplateBytes)}
		default:
			if len(argv) > format.MaxArgv {
				t.errorf(CodeLimitExceeded, e.src, tgt+"/argv", "The startup command has more than 64 words.")
			}
			for j := range argv {
				argv[j] = t.rewrite(argv[j], e.src, pointerIdx(tgt+"/argv", j))
			}
			if v := format.CheckProgram(argv); v != format.ProgramOK {
				t.errorf(CodeStartupShellInterpreter, e.src, tgt+"/argv/0", "The startup command breaks the program rule: %s.", string(v))
			}
			if javaJar(argv) {
				t.infof(CodeRuntimeSuggested, e.src, tgt+"/argv", "The startup command runs java -jar; consider runtime: jvm with {{JVM_OPTS}} so Halvo plans the JVM flags.")
			}
		}
		def.Startup = append(def.Startup, format.StartupCommand{Label: label, Argv: argv})
	}
}

// javaJar reports a startup command whose argv[0] names java and that
// contains -jar (SPEC-0004 D26: the egg keeps running unchanged, the
// importer only suggests runtime: jvm).
func javaJar(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	name := argv[0]
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	return name == "java" && slices.Contains(argv[1:], "-jar")
}

// config is the decoded config object: config.files, config.startup and
// config.logs may be JSON strings (Pterodactyl), decoded with the same
// limits, their depth added to the depth of their position.
type config struct {
	node                 *Node
	files, startup, logs *Node
	stop                 *Node
	extends              *Node
}

func (t *translator) config() (config, error) {
	c := config{node: t.root.Get("config")}
	if c.node == nil || c.node.Kind != Object {
		return c, nil
	}
	c.stop = c.node.Get("stop")
	c.extends = c.node.Get("extends")
	for _, m := range []struct {
		key string
		dst **Node
	}{{"files", &c.files}, {"startup", &c.startup}, {"logs", &c.logs}} {
		v := c.node.Get(m.key)
		if v != nil && v.Kind == String {
			if strings.TrimSpace(v.Text) == "" {
				continue
			}
			if len(v.Text) > MaxEmbeddedBytes {
				return c, invalid("An embedded config JSON string is larger than " + units.Bound(MaxEmbeddedBytes) + ".")
			}
			// The string sits at depth 3 (root, config, member).
			n, err := parseJSON([]byte(v.Text), 3, t.b)
			if err != nil {
				var se *SourceError
				if errors.As(err, &se) && se.Detail == "The source is not valid JSON." {
					return c, invalid("config." + m.key + " is not valid JSON.")
				}
				return c, err
			}
			v = n
		}
		*m.dst = v
	}
	return c, nil
}

func (t *translator) stop(def *format.Definition, c config) {
	s, ok := "", false
	if c.stop != nil && c.stop.Kind == String {
		s, ok = c.stop.Text, true
	}
	sig := func(name string) { def.Stop = format.Stop{Kind: "signal", Signal: &name} }
	switch {
	case !ok || s == "":
		t.errorf(CodeStopUnsupported, "/config/stop", "/stop", "The egg has no stop command.")
		def.Stop = format.Stop{Kind: "signal"}
	case s == "^C" || s == "^SIGINT":
		sig("SIGINT")
	case s == "^SIGTERM":
		sig("SIGTERM")
	case strings.HasPrefix(s, "^"):
		t.errorf(CodeStopUnsupported, "/config/stop", "/stop", "The stop value %s is not supported (only ^C, ^SIGINT, ^SIGTERM or a console command).", quote(s))
		def.Stop = format.Stop{Kind: "signal"}
	default:
		if !format.ValidConsoleLine(s) {
			t.errorf(CodeFieldInvalid, "/config/stop", "/stop/command", "The stop command is not a valid console line.")
		}
		def.Stop = format.Stop{Kind: "command", Command: &s}
	}
}

func (t *translator) started(def *format.Definition, c config) {
	src := "/config/startup"
	var subs []string
	if c.startup != nil && c.startup.Kind == Object {
		done := c.startup.Get("done")
		switch {
		case done == nil:
		case done.Kind == String:
			if done.Text != "" {
				subs = append(subs, done.Text)
			}
		case done.Kind == Array || done.Kind == Object:
			list, _ := items(done)
			for _, e := range list {
				if s, ok := e.Str(); ok && s != "" {
					subs = append(subs, s)
				}
			}
		}
		if sa := c.startup.Get("strip_ansi"); sa != nil && sa.Kind == Bool {
			def.Started.StripAnsi = sa.Bool
		}
		if c.startup.Has("userInteraction") {
			t.infof(CodeFieldIgnored, src+"/userInteraction", "", "userInteraction is not used by Halvo.")
		}
	}
	if len(subs) == 0 {
		t.errorf(CodeFieldMissing, src+"/done", "/started", "The egg has no started detection (config.startup.done).")
		return
	}
	for i, s := range subs {
		if len(def.Started.Substrings) >= format.MaxStartedEntries {
			t.warnf(CodeLimitExceeded, src+"/done", "/started/substrings", "More than 8 started strings; the rest was dropped.")
			break
		}
		if short := truncateBytes(s, format.MaxStartedBytes); short != s {
			t.warnf(CodeLimitExceeded, src+"/done", pointerIdx("/started/substrings", i), "A started string was truncated to 1024 bytes.")
			s = short
		}
		def.Started.Substrings = append(def.Started.Substrings, s)
	}
}

// parserMap maps Pelican parser names to the format's; ini, xml and toml
// since SPEC-0014 D35 (before, SPEC-0002 D9 dropped them with
// parser_unsupported).
var parserMap = map[string]string{"properties": "properties", "file": "file", "json": "json", "yaml": "yaml", "yml": "yaml",
	"ini": "ini", "xml": "xml", "toml": "toml"}

// S-07 limits of an ini, xml or toml file entry at import (SPEC-0014 D35):
// at most 64 KiB of find keys and values and 100 edits per file.
const (
	MaxPatchEntryBytes = 64 << 10
	MaxPatchEntries    = 100
)

// PatchBounded reports whether parser is one of the SPEC-0014 editors
// whose file entries have the D35 import limits.
func PatchBounded(parser string) bool { return parser == "ini" || parser == "xml" || parser == "toml" }

// entryBytes is the byte size of a find object's keys and scalar values.
func entryBytes(n *Node) int {
	if n == nil {
		return 0
	}
	size := len(n.Text)
	for _, it := range n.Items {
		size += entryBytes(it)
	}
	for i, k := range n.Keys {
		size += len(k) + entryBytes(n.Vals[i])
	}
	return size
}

func (t *translator) files(def *format.Definition, c config) error {
	if list, ok := items(c.files); ok && len(list) == 0 {
		return nil
	}
	if c.files.Kind != Object {
		t.warnf(CodeFieldInvalid, "/config/files", "", "config.files is not an object and was dropped.")
		return nil
	}
	total := 0
	for i, path := range c.files.Keys {
		if err := t.b.tick(); err != nil {
			return err
		}
		src := pointer("/config/files", path)
		entry := c.files.Vals[i]
		if !format.ValidConfigPath(path) {
			t.warnf(CodePathInvalid, src, "", "The config file path %s is invalid and was dropped.", quote(path))
			continue
		}
		parserName, _ := entry.Get("parser").Str()
		parser, ok := parserMap[parserName]
		if !ok {
			t.warnf(CodeParserUnsupported, src+"/parser", "", "The parser %s is not supported; the config file was dropped.", quote(parserName))
			continue
		}
		if len(def.ConfigFiles) >= format.MaxConfigFiles {
			t.warnf(CodeLimitExceeded, src, "/config_files", "More than 32 config files; %s was dropped.", quote(path))
			continue
		}
		tgt := pointerIdx("/config_files", len(def.ConfigFiles))
		f := format.ConfigFile{Path: path, Parser: parser, Create: true, Edits: []format.ConfigEdit{}}
		find := entry.Get("find")
		if PatchBounded(parser) && entryBytes(find) > MaxPatchEntryBytes {
			t.warnf(CodeLimitExceeded, src+"/find", "/config_files", "The config file %s has more than 64 KiB of edits and was dropped.", quote(path))
			continue
		}
		if find != nil && find.Kind == Object {
			for j, key := range find.Keys {
				if err := t.b.tick(); err != nil {
					return err
				}
				esrc := pointer(src+"/find", key)
				edits := t.edits(parser, key, find.Vals[j], esrc, tgt, len(f.Edits))
				for _, e := range edits {
					if PatchBounded(parser) && len(f.Edits) >= MaxPatchEntries {
						t.warnf(CodeLimitExceeded, esrc, tgt+"/edits", "Too many edits (100 per ini, xml or toml file); the rest was dropped.")
						break
					}
					if len(f.Edits) >= format.MaxEditsPerFile || total >= format.MaxEditsTotal {
						t.warnf(CodeLimitExceeded, esrc, tgt+"/edits", "Too many edits (128 per file, 512 in total); the rest was dropped.")
						break
					}
					f.Edits = append(f.Edits, e)
					total++
				}
			}
		}
		if len(f.Edits) == 0 {
			t.infof(CodeFieldIgnored, src, "", "The config file %s has no translatable edits and was dropped.", quote(path))
			continue
		}
		def.ConfigFiles = append(def.ConfigFiles, f)
	}
	return nil
}

func scalarText(n *Node) (string, string, bool) {
	switch n.Kind {
	case String:
		return n.Text, "auto", true
	case Number:
		if n.IsInt {
			return n.Text, "integer", true
		}
		return n.Text, "auto", true
	case Bool:
		return strconv.FormatBool(n.Bool), "boolean", true
	}
	return "", "", false
}

// edits translates one find entry into edits; unsupported ones are dropped
// with edit_unsupported.
func (t *translator) edits(parser, key string, v *Node, src, fileTgt string, next int) []format.ConfigEdit {
	unsupported := func(why string) []format.ConfigEdit {
		t.warnf(CodeEditUnsupported, src, "", "The edit %s was dropped: %s.", quote(key), why)
		return nil
	}
	switch {
	case strings.HasPrefix(key, "regex:"):
		return unsupported("regex keys are not supported")
	case (parser == "json" || parser == "yaml") && (strings.ContainsAny(key, "[]") || !format.ValidDotPath(key)):
		return unsupported("the key is not a valid dot path")
	case !format.ValidEditKey(parser, key):
		return unsupported("the key is invalid")
	}
	value := func(text, typ string, when *string, j int) format.ConfigEdit {
		tgt := pointerIdx(fileTgt+"/edits", j) + "/value"
		return format.ConfigEdit{Key: key, Value: t.rewrite(text, src, tgt), Type: typ, WhenCurrentEquals: when}
	}
	switch v.Kind {
	case String, Number, Bool:
		text, typ, _ := scalarText(v)
		if strings.HasPrefix(text, "regex:") {
			return unsupported("regex values are not supported")
		}
		return []format.ConfigEdit{value(text, typ, nil, next)}
	case Object:
		var out []format.ConfigEdit
		for i, old := range v.Keys {
			text, typ, ok := scalarText(v.Vals[i])
			if !ok {
				t.warnf(CodeEditUnsupported, pointer(src, old), "", "A conditional edit of %s was dropped: the new value is not a scalar.", quote(key))
				continue
			}
			if strings.HasPrefix(old, "regex:") || strings.HasPrefix(text, "regex:") {
				t.warnf(CodeEditUnsupported, pointer(src, old), "", "A conditional edit of %s was dropped: regex values are not supported.", quote(key))
				continue
			}
			w := old
			out = append(out, value(text, typ, &w, next+len(out)))
		}
		return out
	default:
		return unsupported("the value is an array or null")
	}
}

var shells = map[string]string{"bash": "bash", "ash": "ash", "sh": "sh", "/bin/bash": "bash", "/bin/ash": "ash", "/bin/sh": "sh"}

func (t *translator) install(def *format.Definition) {
	inst := t.root.Get("scripts").Get("installation")
	script, _ := inst.Get("script").Str()
	if strings.TrimSpace(script) == "" {
		return
	}
	in := &format.Install{Script: script, TimeoutSeconds: DefaultInstallTimeout}
	if n := strings.ReplaceAll(script, "\r\n", "\n"); n != script {
		t.infof(CodeScriptNormalized, "/scripts/installation/script", "/install/script", "CRLF line endings of the install script were normalized to LF.")
		in.Script = n
	}
	img, ok := inst.Get("container").Str()
	switch {
	case !ok || img == "":
		t.errorf(CodeFieldMissing, "/scripts/installation/container", "/install/image", "The install script has no container image.")
	case !format.ValidImageRef(img):
		t.errorf(CodeImageInvalid, "/scripts/installation/container", "/install/image", "The install image reference %s is invalid.", quote(img))
	}
	in.Image = img
	ep, _ := inst.Get("entrypoint").Str()
	if sh, ok := shells[ep]; ok {
		in.Shell = sh
	} else {
		t.errorf(CodeFieldInvalid, "/scripts/installation/entrypoint", "/install/shell", "The install entrypoint %s is not bash, ash or sh.", quote(ep))
	}
	def.Install = in
}

// ignored reports dropped source fields (field_ignored info).
func (t *translator) ignored(c config) {
	keys := []string{"icon", "force_outgoing_ip", "script_is_privileged", "exported_at", "_comment"}
	if t.format != FormatPTDLv1 {
		keys = append(keys, "image")
	}
	for _, k := range keys {
		if t.root.Has(k) {
			t.infof(CodeFieldIgnored, pointer("", k), "", "%s is not used by Halvo.", quote(k))
		}
	}
	if t.root.Get("scripts").Get("installation").Has("privileged") {
		t.infof(CodeFieldIgnored, "/scripts/installation/privileged", "", "Install scripts never run privileged in Halvo.")
	}
	if c.logs != nil && c.logs.Kind != Null {
		t.infof(CodeFieldIgnored, "/config/logs", "", "config.logs is not used by Halvo.")
	}
}

func nonNull(n *Node) bool {
	if n == nil || n.Kind == Null {
		return false
	}
	if n.Kind == String && n.Text == "" {
		return false
	}
	return true
}

// inheritance flattens config_from, copy_script_from and config.extends
// (D48): with own values for the inherited part a warning, without an
// error.
func (t *translator) inheritance(c config) {
	ownConfig := func() bool {
		stop, _ := c.stop.Str()
		done := c.startup.Get("done")
		hasDone := done != nil && ((done.Kind == String && done.Text != "") || (done.Kind == Array && len(done.Items) > 0))
		_, hasStartup := t.root.Get("startup").Str()
		if t.format == FormatPLCNv3 {
			sc := t.root.Get("startup_commands")
			hasStartup = sc != nil && sc.Kind == Object && len(sc.Keys) > 0
		}
		return stop != "" && hasDone && hasStartup
	}
	for _, m := range []struct {
		src  string
		node *Node
	}{{"/config_from", t.root.Get("config_from")}, {"/config/extends", c.extends}} {
		if !nonNull(m.node) {
			continue
		}
		if ownConfig() {
			t.warnf(CodeInheritanceDropped, m.src, "", "The egg inherits its configuration; Halvo imports it self-contained with its own values.")
		} else {
			t.errorf(CodeInheritanceUnresolved, m.src, "", "The egg inherits its configuration but lacks its own stop, startup or started detection.")
		}
	}
	if nonNull(t.root.Get("copy_script_from")) {
		script, _ := t.root.Get("scripts").Get("installation").Get("script").Str()
		if strings.TrimSpace(script) != "" {
			t.warnf(CodeInheritanceDropped, "/copy_script_from", "", "The egg inherits its install script; Halvo imports its own script.")
		} else {
			t.errorf(CodeInheritanceUnresolved, "/copy_script_from", "/install", "The egg inherits its install script but has none of its own.")
		}
	}
}
