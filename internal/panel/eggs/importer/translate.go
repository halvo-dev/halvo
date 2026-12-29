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
	DefaultStopTimeout    = 600 // what Wings waits before it kills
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
	// shell is the startup mode classify decided on (D67).
	shell bool
	// vars are the variables of the source; see classify.
	vars *Variables
	// parent is Options.Parent, copied the parts taken from it.
	parent *format.Definition
	copied []string
	// patterns bounds the patterns of the source together (S-07).
	patterns format.Patterns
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
// ancestor of it. A native definition gets the warnings about its defaults
// here; translate gives them for the other formats. A default is not checked
// against rules that are invalid themselves: nothing bounds the number and
// the length of their patterns (S-07).
func (t *translator) validate(def format.Definition) {
	errs := format.Validate(def)
	if t.format == FormatHalvo {
		invalidRules := map[string]bool{}
		for _, e := range errs {
			if v, _, inRules := strings.Cut(e.Pointer, "/rules"); inRules || v == "/variables" {
				invalidRules[v] = true
			}
		}
		for i, v := range def.Variables {
			p := pointerIdx("/variables", i)
			if !invalidRules["/variables"] && !invalidRules[p] {
				t.checkDefault(v, t.srcPrefix+p+"/default", p+"/default")
			}
		}
	}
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
	for _, e := range errs {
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
		case !def.Shell() && strings.HasPrefix(e.Pointer, "/startup/") && strings.HasSuffix(e.Pointer, "/argv/0"):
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
	if err := t.classify(); err != nil {
		return def, err
	}
	if err := t.variables(&def, script); err != nil {
		return def, err
	}
	if err := t.b.tick(); err != nil {
		return def, err
	}
	if err := t.startup(&def); err != nil {
		return def, err
	}
	cfg, err := t.config()
	if err != nil {
		return def, err
	}
	t.stop(&def, cfg)
	t.started(&def, cfg)
	if err := t.files(&def, cfg); err != nil {
		return def, err
	}
	t.inheritDenylist(&def)
	t.install(&def)
	t.ignored(cfg)
	t.inheritance(&def, cfg)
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
		if t.reservedName(env) {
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
			t.errorf(CodeDefaultInvalid, src+"/default_value", tgt+"/default", "The default value of %s is not a scalar.", quote(env))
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
	rules, ti, err := translateRules(list, v.Default, &t.patterns, t.b.check)
	if err != nil {
		return v, err
	}
	for _, i := range append(ri, ti...) {
		t.add(i.Severity, i.Code, src+"/rules", tgt+"/rules", i.Detail)
	}
	v.Rules = rules
	t.checkDefault(v, src+"/default_value", tgt+"/default")
	if e.Has("field_type") {
		t.infof(CodeFieldIgnored, src+"/field_type", "", "The field type is not used by Halvo.")
	}
	return v, nil
}

// checkDefault reports a default that breaks the rules of its own variable.
// The default is kept: a value is checked when a server gets it, so the egg
// can be used once every server has a value of its own. A default that is no
// storable text at all stays an error.
func (t *translator) checkDefault(v format.Variable, src, tgt string) {
	switch err := t.patterns.CheckValue(v.Rules, v.Default); {
	case errors.Is(err, format.ErrValueInvalid):
		t.errorf(CodeDefaultInvalid, src, tgt, "The default value of %s has a line break or another control character, or is longer than %s.",
			quote(v.EnvName), units.Bound(format.MaxValueBytes))
	case errors.Is(err, format.ErrValueRequired):
		t.warnf(CodeDefaultInvalid, src, tgt, "The variable %s is required and has no default; every server needs its own value.", quote(v.EnvName))
	case err != nil:
		t.warnf(CodeDefaultInvalid, src, tgt, "The default value of %s breaks the variable's own rules; every server needs its own value.", quote(v.EnvName))
	}
}

// placeholderMap is the fixed rewrite table of § Import translation. The
// four memory placeholders meant the JVM heap; they become server.heap_mib
// (SPEC-0004 D18), so an imported egg runs with a heap below its container.
var placeholderMap = func() map[string]string {
	m := map[string]string{
		"server.build.memory": "server.heap_mib", "server.build.memory_limit": "server.heap_mib",
		"server.build.default.port": "server.container_port", "server.allocations.default.port": "server.container_port",
		"server.build.default.ip": "server.ip", "server.allocations.default.ip": "server.ip",
		"server.build.cpu": "server.cpu_percent", "server.build.disk": "server.disk_mib", "server.uuid": "server.id",
		"config.docker.interface": "node.gateway_ipv4", "config.docker.network.interface": "node.gateway_ipv4",
	}
	for _, form := range variableForms { // the variables that the panel itself sets
		m[form+"SERVER_MEMORY"], m[form+"SERVER_PORT"], m[form+"SERVER_IP"] = "server.heap_mib", "server.container_port", "server.ip"
	}
	return m
}()

// variableForms are the prefixes under which a source reads the environment of
// the server.
var variableForms = []string{"", "env.", "server.build.env.", "server.build.environment.", "server.environment."}

// variableOf returns the source name of the declared variable that the key of
// a source placeholder reads. The panel's own names are not variables.
func variableOf(key string, declared func(string) bool) (string, bool) {
	if _, fixed := placeholderMap[key]; fixed {
		return "", false
	}
	for _, f := range variableForms {
		if name, isForm := strings.CutPrefix(key, f); isForm && declared(name) {
			return name, true
		}
	}
	return "", false
}

// mapKeys replaces the key of every placeholder of a source template by its
// Halvo key and keeps the text around them. It scans the template once and
// calls each for every placeholder; one without a Halvo key stays as it is.
func (t *translator) mapKeys(tpl string, each func(raw, target string, known bool)) string {
	var out strings.Builder
	rest := tpl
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
			var name string
			if name, ok = variableOf(key, func(name string) bool { _, declared := t.rename[name]; return declared }); ok {
				target = "var." + t.rename[name]
			}
		}
		each(raw, target, ok)
		if !ok {
			target = raw
		}
		out.WriteString("{{" + target + "}}")
	}
}

// rewrite rewrites the placeholders of one source template textually by
// the fixed table; it never evaluates anything and scans the source once.
func (t *translator) rewrite(tpl, src, tgt string) string {
	seen := map[string]bool{}
	return t.mapKeys(tpl, func(raw, target string, known bool) {
		if !known {
			t.errorf(CodePlaceholderUnknown, src, tgt, "The placeholder %s is unknown.", quote("{{"+raw+"}}"))
			return
		}
		key := strings.TrimSpace(raw)
		if !seen[key] {
			t.infof(CodePlaceholderRewritten, src, tgt, "%s was rewritten to %s.", quote("{{"+raw+"}}"), quote("{{"+target+"}}"))
		}
		seen[key] = true
	})
}

func (t *translator) startup(def *format.Definition) error {
	entries, bad := t.startupEntries()
	for _, e := range bad {
		t.errorf(CodeFieldInvalid, e.src, "", "The startup command %s is not a string.", quote(e.label))
	}
	if t.inheritsStartup(entries) {
		t.copyStartup(def)
		return nil
	}
	if len(entries) == 0 {
		t.errorf(CodeFieldMissing, "", "/startup", "The egg has no startup command.")
		return nil
	}
	if t.shell {
		def.StartupMode = new(format.StartupModeShell)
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
		argv := []string{}
		if t.shell {
			line, err := t.shellLine(def, e, tgt)
			if err != nil {
				return err
			}
			argv = line
		} else if words, err := Tokenize(e.text); err != nil { // classify leaves only the empty line
			t.errorf(CodeFieldMissing, e.src, tgt+"/argv", "The startup command is empty.")
		} else {
			argv = words
			if len(argv) > format.MaxArgv {
				t.errorf(CodeLimitExceeded, e.src, tgt+"/argv", "The startup command has more than 64 words.")
			}
			for j := range argv {
				argv[j] = t.rewrite(argv[j], e.src, pointerIdx(tgt+"/argv", j))
			}
			if javaJar(argv) {
				t.infof(CodeRuntimeSuggested, e.src, tgt+"/argv", "The startup command runs java -jar; consider runtime: jvm with {{JVM_OPTS}} so Halvo plans the JVM flags.")
			}
		}
		def.Startup = append(def.Startup, format.StartupCommand{Label: label, Argv: argv})
	}
	return nil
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
	sig := func(name string) { def.Stop = format.Stop{Kind: format.StopSignal, Signal: &name} }
	// The source's daemon reads a signal in any case.
	signal, isSignal := strings.CutPrefix(strings.ToUpper(s), "^")
	switch {
	case !ok && c.stop != nil && c.stop.Kind != Null:
		t.warnf(CodeStopUnsupported, "/config/stop", "/stop", "The stop value is not a string and was ignored; the server is stopped with the stop signal of its image, SIGTERM by default.")
		def.Stop = format.Stop{Kind: format.StopNative}
	case s == "" && t.parent != nil && t.inheritsConfig():
		def.Stop, def.StopTimeoutSeconds = t.parent.Stop, t.parent.StopTimeoutSeconds
		t.copied = append(t.copied, "the stop")
	case s == "":
		t.warnf(CodeStopUnsupported, "/config/stop", "/stop", "The egg has no stop command; the server is stopped with the stop signal of its image, SIGTERM by default.")
		def.Stop = format.Stop{Kind: format.StopNative}
	case isSignal && slices.Contains(format.StopSignals, signal):
		sig(signal)
	case isSignal && signal == "C":
		sig("SIGINT")
	case isSignal && signal == "^C":
		// The source's daemon knows no such signal and kills the server. The
		// author meant Ctrl+C, which lets it save first.
		t.warnf(CodeStopUnsupported, "/config/stop", "/stop", "The stop value %s is read as ^C; the server is stopped with SIGINT.", quote(s))
		sig("SIGINT")
	case isSignal:
		t.warnf(CodeStopUnsupported, "/config/stop", "/stop", "The stop value %s is no known signal; the server is stopped with SIGKILL and cannot save first.", quote(s))
		sig("SIGKILL")
	default:
		if !format.ValidConsoleLine(s) {
			t.errorf(CodeFieldInvalid, "/config/stop", "/stop/command", "The stop command is not a valid console line.")
		}
		def.Stop = format.Stop{Kind: format.StopCommand, Command: &s}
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
	if len(subs) == 0 && t.parent != nil && t.inheritsConfig() {
		def.Started, def.StartupTimeoutSeconds = t.parent.Started, t.parent.StartupTimeoutSeconds
		t.copied = append(t.copied, "the started detection")
		return
	}
	if len(subs) == 0 {
		t.errorf(CodeFieldMissing, src+"/done", "/started", "The egg has no started detection (config.startup.done).")
		return
	}
	regexes, substrings := 0, 0
	for _, s := range subs {
		if pattern, isRegex := strings.CutPrefix(s, regexPrefix); isRegex {
			switch regexes++; { // invalid ones count too, which bounds the compiling (S-07)
			case regexes <= format.MaxStartedEntries:
				t.startedRegex(def, src+"/done", pattern)
			case regexes == format.MaxStartedEntries+1:
				t.warnf(CodeLimitExceeded, src+"/done", "/started/regexes", "More than 8 started patterns; the rest was dropped.")
			}
			continue
		}
		if substrings++; substrings > format.MaxStartedEntries {
			if substrings == format.MaxStartedEntries+1 {
				t.warnf(CodeLimitExceeded, src+"/done", "/started/substrings", "More than 8 started strings; the rest was dropped.")
			}
			continue
		}
		i := len(def.Started.Substrings)
		if short := truncateBytes(s, format.MaxStartedBytes); short != s {
			t.warnf(CodeLimitExceeded, src+"/done", pointerIdx("/started/substrings", i), "A started string was truncated to 1024 bytes.")
			s = short
		}
		def.Started.Substrings = append(def.Started.Substrings, s)
	}
	if len(def.Started.Substrings)+len(def.Started.Regexes) == 0 {
		t.errorf(CodeFieldMissing, src+"/done", "/started", "The egg has no usable started detection (config.startup.done).")
	}
}

// startedRegex adds a started string with the prefix "regex:". The source's
// daemon compiles it with the same engine (RE2), so it is taken as it is.
func (t *translator) startedRegex(def *format.Definition, src, pattern string) {
	if len(pattern) > format.MaxStartedBytes {
		t.warnf(CodeLimitExceeded, src, "/started/regexes", "A started pattern is longer than 1024 bytes and was dropped.")
		return
	}
	err := t.patterns.Check(pattern)
	if errors.Is(err, format.ErrPatternCost) {
		t.warnf(CodeLimitExceeded, src, "/started/regexes", "The started pattern %s was dropped: %s.", quote(pattern), tooCostly)
		return
	}
	if err != nil || pattern == "" || strings.ContainsRune(pattern, 0) {
		t.warnf(CodeFieldInvalid, src, "/started/regexes", "The started pattern %s is no valid regular expression and was dropped.", quote(pattern))
		return
	}
	def.Started.Regexes = append(def.Started.Regexes, pattern)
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
		if t.parent != nil && t.inheritsConfig() && len(t.parent.ConfigFiles) > 0 {
			t.copyFiles(def)
		}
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
		target, valid := t.configPath(path, def)
		if !valid {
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
		if slices.ContainsFunc(def.ConfigFiles, func(o format.ConfigFile) bool { return o.Path == target }) {
			t.warnf(CodeDuplicate, src, "", "The config file %s has the same name as another one and was dropped.", quote(path))
			continue
		}
		f := format.ConfigFile{Path: target, Parser: parser, Create: createFile(entry), PathTemplate: format.HasPlaceholderOpen(target), Edits: []format.ConfigEdit{}}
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
				edits, err := t.edits(parser, key, find.Vals[j], esrc, tgt, len(f.Edits))
				if err != nil {
					return err
				}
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
		t.rewrite(path, src, tgt+"/path") // the same text again, for its issues
		t.checkPathDefaults(f.Path, src, tgt+"/path", def)
		t.newConditions(f, path, src, tgt+"/edits")
		def.ConfigFiles = append(def.ConfigFiles, f)
	}
	return nil
}

// newConditions says that a pattern as a condition starts to work: the source's
// daemon reads one only in json, yaml and toml files.
func (t *translator) newConditions(f format.ConfigFile, path, src, tgt string) {
	if f.Parser == "json" || f.Parser == "yaml" || f.Parser == "toml" {
		return
	}
	if slices.ContainsFunc(f.Edits, func(e format.ConfigEdit) bool { return e.WhenCurrentMatches != nil }) {
		t.infof(CodeEditUnsupported, src+"/find", tgt, "The config file %s has conditions that start with regex:. Pterodactyl and Pelican ignore them for the parser %s; Halvo reads them as regular expressions and applies them.", quote(path), f.Parser)
	}
}

// configPath translates a config file name, whose placeholders may read
// declared variables and server values.
func (t *translator) configPath(path string, def *format.Definition) (string, bool) {
	if !format.HasPlaceholderOpen(path) {
		return path, format.ValidConfigPath(path)
	}
	known := true
	target := t.mapKeys(path, func(_, _ string, ok bool) { known = known && ok })
	return target, known && format.ValidConfigPathTemplate(target, func(name string) bool { _, ok := def.Variable(name); return ok })
}

// pathValueRe is what a node accepts as a value in a config file name.
var pathValueRe = func() *regexp.Regexp {
	for _, l := range egg.Locations() {
		if l.Name == "config_path" {
			return regexp.MustCompile(l.ValuePattern)
		}
	}
	panic("egg contract without the location config_path")
}()

// checkPathDefaults warns about a variable in a config file name whose default
// no node accepts there: every start skips the file until the server has
// another value.
func (t *translator) checkPathDefaults(path, src, tgt string, def *format.Definition) {
	for _, v := range def.Variables {
		if strings.Contains(path, "{{var."+v.EnvName+"}}") && !pathValueRe.MatchString(v.Default) {
			t.warnf(CodePathInvalid, src, tgt, "The default value of %s cannot be part of a file name; the config file is skipped until a server has another value.", quote(v.EnvName))
		}
	}
}

// createFile reports whether a missing config file is created: always, unless
// the source says create_file false.
func createFile(entry *Node) bool {
	n := entry.Get("create_file")
	return n == nil || n.Kind != Bool || n.Bool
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

// regexPrefix marks a condition or a started string as a regular expression.
const regexPrefix = "regex:"

// condition translates the old value of a conditional edit. The source's
// daemon compiles a regular expression with the same engine (RE2) and expands
// the same group references in the new value.
func (t *translator) condition(old string) (equals, matches *string, err error) {
	pattern, isRegex := strings.CutPrefix(old, regexPrefix)
	if !isRegex {
		return &old, nil, nil
	}
	return nil, &pattern, t.patterns.CheckEdit(pattern)
}

// edits translates one find entry into edits; unsupported ones are dropped
// with edit_unsupported.
func (t *translator) edits(parser, key string, v *Node, src, fileTgt string, next int) ([]format.ConfigEdit, error) {
	unsupported := func(why string) ([]format.ConfigEdit, error) {
		t.warnf(CodeEditUnsupported, src, "", "The edit %s was dropped: %s.", quote(key), why)
		return nil, nil
	}
	switch {
	case strings.HasPrefix(key, regexPrefix):
		return unsupported("regex keys are not supported")
	case !format.ValidEditKey(parser, key):
		return unsupported("the key is invalid for the parser " + parser)
	}
	value := func(text, typ string, j int) format.ConfigEdit {
		tgt := pointerIdx(fileTgt+"/edits", j) + "/value"
		return format.ConfigEdit{Key: key, Value: t.rewrite(text, src, tgt), Type: typ}
	}
	switch v.Kind {
	case String, Number, Bool:
		text, typ, _ := scalarText(v)
		if strings.HasPrefix(text, regexPrefix) {
			return unsupported("a regular expression is no value")
		}
		return []format.ConfigEdit{value(text, typ, next)}, nil
	case Object:
		var out []format.ConfigEdit
		for i, old := range v.Keys {
			text, typ, ok := scalarText(v.Vals[i])
			if !ok {
				t.warnf(CodeEditUnsupported, pointer(src, old), "", "A conditional edit of %s was dropped: the new value is not a scalar.", quote(key))
				continue
			}
			if strings.HasPrefix(old, regexPrefix) { // parsed below (S-07)
				if err := t.b.check(); err != nil {
					return nil, err
				}
			}
			equals, matches, err := t.condition(old)
			why := ""
			switch {
			case errors.Is(err, format.ErrPatternCost):
				why = "its regular expression is " + tooCostly
			case err != nil:
				why = "its regular expression is invalid, too long or too complex"
			case strings.HasPrefix(text, regexPrefix):
				why = "a regular expression is no value"
			}
			if why != "" {
				t.warnf(CodeEditUnsupported, pointer(src, old), "", "A conditional edit of %s was dropped: %s.", quote(key), why)
				continue
			}
			e := value(text, typ, next+len(out))
			e.WhenCurrentEquals, e.WhenCurrentMatches = equals, matches
			out = append(out, e)
		}
		return out, nil
	default:
		return unsupported("the value is an array or null")
	}
}

var shells = map[string]string{"bash": "bash", "ash": "ash", "sh": "sh", "/bin/bash": "bash", "/bin/ash": "ash", "/bin/sh": "sh"}

func (t *translator) install(def *format.Definition) {
	inst := t.root.Get("scripts").Get("installation")
	script, _ := inst.Get("script").Str()
	if strings.TrimSpace(script) == "" {
		if t.inheritsScript() {
			t.copyInstall(def)
		}
		return
	}
	in := &format.Install{Script: script, TimeoutSeconds: DefaultInstallTimeout}
	if t.shell {
		in.Rootfs = new(format.RootfsWritable)
	}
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
