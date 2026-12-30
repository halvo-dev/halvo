package format

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/egg"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/jvm"
)

var (
	tagRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	envNameRe = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
)

// Validate applies the schema bounds of § Contract delta and every rule of
// § Egg validation rules to d. Each failure is a validation_failed field
// error with a JSON Pointer into the definition; nil means valid.
func Validate(d Definition) []problem.FieldError { return (&validator{}).validate(d) }

// ValidateUpdate is Validate for a definition that replaces a stored one. A key
// of a config edit that the stored definition has in the same file is kept, and
// so are its patterns, also if a later version of the panel no longer takes
// them: the egg must stay editable without repairing them first. The patterns
// that d still has count towards MaxPatternCost before the new ones do, so an
// egg does not grow beyond the bound one update at a time.
func ValidateUpdate(d, stored Definition) []problem.FieldError {
	v := &validator{kept: map[storedKey]bool{}, conditions: map[string]bool{}}
	for _, f := range stored.ConfigFiles {
		for _, e := range f.Edits {
			v.kept[storedKey{f.Path, f.Parser, e.Key}] = true
		}
	}
	patterns, conditions := patternsOf(stored)
	still := map[string]bool{}
	a, b := patternsOf(d)
	for _, s := range slices.Concat(a, b) {
		still[s] = true
	}
	for _, s := range conditions {
		v.conditions[s] = true
	}
	for _, s := range slices.Concat(patterns, conditions) {
		if still[s] {
			v.patterns.keep(s)
		}
	}
	return v.validate(d)
}

// patternsOf lists the patterns of the rules and the started detection, and the
// conditions of the config edits.
func patternsOf(d Definition) (patterns, conditions []string) {
	patterns = slices.Clone(d.Started.Regexes)
	for _, variable := range d.Variables {
		patterns = append(patterns, variable.Rules.Patterns...)
	}
	for _, f := range d.ConfigFiles {
		for _, e := range f.Edits {
			if e.WhenCurrentMatches != nil {
				conditions = append(conditions, *e.WhenCurrentMatches)
			}
		}
	}
	return patterns, conditions
}

// storedKey is the key of a config edit in its file.
type storedKey struct{ path, parser, key string }

func (v *validator) validate(d Definition) []problem.FieldError {
	v.definition(d)
	if len(v.errs) == 0 {
		if b, err := Canonical(d); err != nil || len(b) > MaxCanonicalBytes {
			v.fail("") // rule 9
		}
	}
	return v.errs
}

// WithPrefix prepends prefix to every pointer (for example /definition).
func WithPrefix(prefix string, errs []problem.FieldError) []problem.FieldError {
	out := make([]problem.FieldError, len(errs))
	for i, e := range errs {
		out[i] = problem.Field(prefix+e.Pointer, e.Code)
	}
	return out
}

type validator struct {
	errs       []problem.FieldError
	patterns   Patterns
	kept       map[storedKey]bool // see ValidateUpdate
	conditions map[string]bool    // likewise
}

func (v *validator) fail(ptr string) {
	v.errs = append(v.errs, problem.Field(ptr, apierrors.ValidationFailed))
}

// text checks rule 8 (valid UTF-8, no NUL) and a byte range.
func (v *validator) text(ptr, s string, minBytes, maxBytes int) bool {
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) || len(s) < minBytes || len(s) > maxBytes {
		v.fail(ptr)
		return false
	}
	return true
}

// label checks a character range and the absence of control characters
// (rule 8 for name, labels and variable names).
func (v *validator) label(ptr, s string, minChars, maxChars int) bool {
	n := utf8.RuneCountInString(s)
	if !utf8.ValidString(s) || hasControl(s) || n < minChars || n > maxChars {
		v.fail(ptr)
		return false
	}
	return true
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func (v *validator) count(ptr string, n, lo, hi int) bool {
	if n < lo || n > hi {
		v.fail(ptr)
		return false
	}
	return true
}

func (v *validator) oneOf(ptr, s string, allowed []string) bool {
	if !slices.Contains(allowed, s) {
		v.fail(ptr)
		return false
	}
	return true
}

func (v *validator) between(ptr string, n, lo, hi int64) {
	if n < lo || n > hi {
		v.fail(ptr)
	}
}

func (v *validator) regex(ptr, s string) {
	if v.text(ptr, s, 1, MaxPatternBytes) && v.patterns.Check(s) != nil {
		v.fail(ptr)
	}
}

func (v *validator) definition(d Definition) {
	v.oneOf("/format", d.Format, []string{FormatV1})
	v.label("/name", d.Name, 1, MaxNameChars)
	v.text("/author", d.Author, 0, MaxAuthorBytes)
	v.text("/description", d.Description, 0, MaxDescriptionBytes)
	if v.count("/tags", len(d.Tags), 0, MaxTags) {
		seen := map[string]bool{}
		for i, t := range d.Tags {
			if !tagRe.MatchString(t) || seen[t] {
				v.fail(idx("/tags", i))
			}
			seen[t] = true
		}
	}
	if v.count("/features", len(d.Features), 0, MaxFeatures) {
		seen := map[string]bool{}
		for i, f := range d.Features {
			if !slices.Contains(Features, f) || seen[f] {
				v.fail(idx("/features", i))
			}
			seen[f] = true
		}
	}
	if v.count("/images", len(d.Images), 1, MaxImages) {
		seen := map[string]bool{}
		for i, im := range d.Images {
			p := idx("/images", i)
			if v.label(p+"/label", im.Label, 1, MaxLabelChars) && seen[im.Label] {
				v.fail(p + "/label") // rule 1: labels unique
			}
			seen[im.Label] = true
			if !ValidImageRef(im.Ref) {
				v.fail(p + "/ref")
			}
		}
	}
	declared := func(name string) bool { _, ok := d.Variable(name); return ok }
	if v.count("/startup", len(d.Startup), 1, MaxStartupCommands) {
		seen := map[string]bool{}
		for i, s := range d.Startup {
			p := idx("/startup", i)
			if v.label(p+"/label", s.Label, 1, MaxLabelChars) && seen[s.Label] {
				v.fail(p + "/label")
			}
			seen[s.Label] = true
			if d.Shell() {
				v.shellLine(p+"/argv", s.Argv, declared)
				continue
			}
			if !v.count(p+"/argv", len(s.Argv), 1, MaxArgv) {
				continue
			}
			for j, a := range s.Argv {
				ap := idx(p+"/argv", j)
				if IsSplice(a, StartupElement, d.JVM()) {
					continue // the splice, checked by rule 11
				}
				if v.text(ap, a, 0, egg.MaxTemplateBytes) && !ValidTemplate(a, declared) {
					v.fail(ap) // rule 6; SPEC-0004 rule 12 ({{JVM_OPTS}} elsewhere)
				}
			}
			if CheckProgram(s.Argv) != ProgramOK {
				v.fail(p + "/argv/0") // rule 1, § Program rule (D50)
			}
			if d.JVM() {
				v.splice(p+"/argv", s.Argv)
			}
		}
	}
	v.runtime(d)
	v.shellMode(d)
	v.between("/default_port", d.DefaultPort, MinPort, MaxPort)
	v.stop(d.Stop)
	v.between("/stop_timeout_seconds", d.StopTimeoutSeconds, MinTimeoutSeconds, MaxTimeoutSeconds)
	v.between("/startup_timeout_seconds", d.StartupTimeoutSeconds, MinTimeoutSeconds, MaxTimeoutSeconds)
	v.started(d.Started)
	v.configFiles(d.ConfigFiles, declared)
	if in := d.Install; in != nil {
		if !ValidImageRef(in.Image) {
			v.fail("/install/image")
		}
		v.oneOf("/install/shell", in.Shell, Shells)
		if v.text("/install/script", in.Script, 1, MaxScriptBytes) && strings.ContainsRune(in.Script, '\r') {
			v.fail("/install/script") // rule 8
		}
		v.between("/install/timeout_seconds", in.TimeoutSeconds, MinInstallTimeout, MaxInstallTimeout)
		if in.Rootfs != nil {
			v.oneOf("/install/rootfs", *in.Rootfs, Rootfses)
		}
	}
	v.variables(d.Variables, d.Shell() || d.WritableInstaller())
	if v.count("/file_denylist", len(d.FileDenylist), 0, MaxDenylist) {
		for i, e := range d.FileDenylist {
			p := idx("/file_denylist", i)
			if v.text(p, e, 1, MaxDenylistBytes) && hasControl(e) {
				v.fail(p)
			}
		}
		if !DenylistFits(d.FileDenylist) {
			v.fail("/file_denylist")
		}
	}
}

// DenylistFits reports whether a file denylist is within the limits for its
// entries and, as the daemon's compile bound (S-07), for their path segments.
// The latter is an upper estimate, since empty segments and collapsed
// globstars count here too.
func DenylistFits(list []string) bool {
	segments := 0
	for _, e := range list {
		segments += strings.Count(e, "/") + 1
	}
	return len(list) <= MaxDenylist && segments <= MaxDenylistSegments
}

// Java majors of EggImage.java_major (SPEC-0004 § Contract delta).
const (
	MinJavaMajor = 8
	MaxJavaMajor = 99
)

// Template locations of the conformance vectors (SPEC-0004 § Contract
// delta → Templating).
const (
	StartupElement = "startup_element"
	ConfigValue    = "config_value"
)

// IsSplice reports whether element is the {{JVM_OPTS}} splice in a place
// where it is valid: a whole startup argv element of a runtime: jvm egg
// (D20). Everywhere else {{JVM_OPTS}} is an unknown key (rule 12).
func IsSplice(element, location string, jvmEgg bool) bool {
	return jvmEgg && location == StartupElement && element == SpliceJVMOpts
}

// runtime is SPEC-0004 rule 10: runtime is jvm or absent, and runtime =
// jvm ⇔ every image has java_major (8–99).
func (v *validator) runtime(d Definition) {
	if d.Runtime != nil && *d.Runtime != RuntimeJVM {
		v.fail("/runtime")
	}
	for i, im := range d.Images {
		p := idx("/images", i) + "/java_major"
		switch {
		case d.JVM() && im.JavaMajor == nil:
			v.fail(p)
		case !d.JVM() && im.JavaMajor != nil:
			v.fail(p)
		case im.JavaMajor != nil:
			v.between(p, *im.JavaMajor, MinJavaMajor, MaxJavaMajor)
		}
	}
}

// splice is SPEC-0004 rule 11 (D20, D59, D85) for one startup command of a
// runtime: jvm egg: exactly one element equal to {{JVM_OPTS}}, at index ≥ 1,
// with only "-…" elements between argv[0] and it; no element (template)
// matches the planner-owned list.
func (v *validator) splice(p string, argv []string) {
	at := -1
	for j, a := range argv {
		ap := idx(p, j)
		switch {
		case a == SpliceJVMOpts && at >= 0:
			v.fail(ap) // a second splice
		case a == SpliceJVMOpts && j == 0:
			v.fail(ap)
		case a == SpliceJVMOpts:
			at = j
		case jvm.PlannerOwned(a):
			v.fail(ap)
		}
	}
	if at < 0 {
		v.fail(p)
		return
	}
	for j := 1; j < at; j++ {
		if !strings.HasPrefix(argv[j], "-") {
			v.fail(idx(p, j))
		}
	}
}

// ValidConsoleLine is the console line rule: 1–2048 bytes of UTF-8 without
// U+0000–U+001F or U+007F.
func ValidConsoleLine(s string) bool {
	return len(s) >= 1 && len(s) <= MaxStopCommandBytes && utf8.ValidString(s) && !hasControl(s)
}

func (v *validator) stop(s Stop) {
	if !v.oneOf("/stop/kind", s.Kind, StopKinds) {
		return
	}
	switch s.Kind {
	case StopSignal:
		if s.Signal == nil || !slices.Contains(StopSignals, *s.Signal) {
			v.fail("/stop/signal")
		}
		if s.Command != nil {
			v.fail("/stop/command")
		}
	case StopNative:
		if s.Signal != nil {
			v.fail("/stop/signal")
		}
		if s.Command != nil {
			v.fail("/stop/command")
		}
	case StopCommand:
		if s.Command == nil || !ValidConsoleLine(*s.Command) {
			v.fail("/stop/command")
		}
		if s.Signal != nil {
			v.fail("/stop/signal")
		}
	}
}

func (v *validator) started(s Started) {
	if v.count("/started/substrings", len(s.Substrings), 0, MaxStartedEntries) {
		for i, sub := range s.Substrings {
			v.text(idx("/started/substrings", i), sub, 1, MaxStartedBytes)
		}
	}
	if v.count("/started/regexes", len(s.Regexes), 0, MaxStartedEntries) {
		for i, re := range s.Regexes {
			v.regex(idx("/started/regexes", i), re)
		}
	}
	if len(s.Substrings)+len(s.Regexes) == 0 {
		v.fail("/started") // rule 3
	}
}

// ValidConfigPath is rule 4 for one config file path.
func ValidConfigPath(p string) bool {
	if p == "" || len(p) > MaxConfigPathBytes || !utf8.ValidString(p) || hasControl(p) ||
		strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\\\x00") ||
		strings.Contains(p, "{{") || strings.Contains(p, "${") {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) > MaxPathComponents {
		return false
	}
	for _, c := range parts {
		if c == "" || c == "." || c == ".." {
			return false
		}
	}
	return true
}

var placeholderRe = regexp.MustCompile(`(?s)` + regexp.QuoteMeta(egg.PlaceholderOpen) + `.*?` + regexp.QuoteMeta(egg.PlaceholderClose))

// ValidConfigPathTemplate is rule 4 for a file name with placeholders
// (path_template): each placeholder stands for one path segment or a part of
// one, and the text around them is a valid path. The daemon checks the values
// (S-12).
func ValidConfigPathTemplate(p string, declared func(string) bool) bool {
	return len(p) <= MaxConfigPathBytes && ValidTemplate(p, declared) &&
		ValidConfigPath(placeholderRe.ReplaceAllLiteralString(p, "x"))
}

// ValidEditKey checks a key for its parser (rule 4).
func ValidEditKey(parser, key string) bool {
	if key == "" || len(key) > MaxEditKeyBytes || !utf8.ValidString(key) || hasControl(key) {
		return false
	}
	switch parser {
	case "properties", "file":
		return true
	case "ini":
		return validINIKey(key)
	}
	k, ok := parseEditKey(key)
	switch {
	case !ok:
		return false
	case parser == "yaml":
		return k.validYAML()
	case parser == "xml":
		return k.validXML()
	case parser == "toml":
		return k.validTOML()
	default:
		return true
	}
}

func (v *validator) configFiles(files []ConfigFile, declared func(string) bool) {
	if !v.count("/config_files", len(files), 0, MaxConfigFiles) {
		return
	}
	seen := map[string]bool{}
	total := 0
	for i, f := range files {
		p := idx("/config_files", i)
		validPath := ValidConfigPath(f.Path)
		if f.PathTemplate {
			validPath = ValidConfigPathTemplate(f.Path, declared)
		}
		if !validPath || seen[f.Path] {
			v.fail(p + "/path")
		}
		seen[f.Path] = true
		parserOK := v.oneOf(p+"/parser", f.Parser, Parsers)
		if !v.count(p+"/edits", len(f.Edits), 1, MaxEditsPerFile) {
			continue
		}
		total += len(f.Edits)
		for j, e := range f.Edits {
			ep := idx(p+"/edits", j)
			if parserOK && !ValidEditKey(f.Parser, e.Key) && !v.kept[storedKey{f.Path, f.Parser, e.Key}] {
				v.fail(ep + "/key")
			}
			if v.text(ep+"/value", e.Value, 0, egg.MaxTemplateBytes) && !ValidTemplate(e.Value, declared) {
				v.fail(ep + "/value")
			}
			v.oneOf(ep+"/type", e.Type, EditTypes)
			if e.WhenCurrentEquals != nil {
				v.text(ep+"/when_current_equals", *e.WhenCurrentEquals, 0, MaxWhenBytes)
			}
			if e.WhenCurrentMatches != nil && (e.WhenCurrentEquals != nil || !v.conditions[*e.WhenCurrentMatches] && v.patterns.CheckEdit(*e.WhenCurrentMatches) != nil) {
				v.fail(ep + "/when_current_matches")
			}
		}
	}
	if total > MaxEditsTotal {
		v.fail("/config_files")
	}
}

// Reserved reports whether env is a reserved environment name.
func Reserved(env string) bool { return slices.Contains(egg.ReservedEnv(), env) }

// ValidEnvName is the env_name pattern.
func ValidEnvName(env string) bool { return envNameRe.MatchString(env) }

// ShellReserved reports whether env changes how a shell starts or expands
// (D66). An egg in shell mode or with a writable installer declares no such
// variable; every other egg may.
func ShellReserved(env string) bool { return slices.Contains(egg.ShellReservedEnv(), env) }

func (v *validator) variables(vars []Variable, shell bool) {
	if !v.count("/variables", len(vars), 0, MaxVariables) {
		return
	}
	envs, names := map[string]bool{}, map[string]bool{}
	for i, vr := range vars {
		p := idx("/variables", i)
		if !ValidEnvName(vr.EnvName) || Reserved(vr.EnvName) || shell && ShellReserved(vr.EnvName) || envs[vr.EnvName] {
			v.fail(p + "/env_name")
		}
		envs[vr.EnvName] = true
		if v.label(p+"/name", vr.Name, 1, MaxVarNameChars) && names[vr.Name] {
			v.fail(p + "/name")
		}
		names[vr.Name] = true
		v.text(p+"/description", vr.Description, 0, MaxVarDescBytes)
		v.oneOf(p+"/user_access", vr.UserAccess, UserAccess)
		v.rules(p+"/rules", vr.Rules)
		// A default may break the variable's rules, as many community eggs
		// have it (a required token without a default): the value is checked
		// when a server gets it. It must be storable text (D19).
		if !ValidValueText(vr.Default) {
			v.fail(p + "/default")
		}
	}
}

// rules checks rule 5.
func (v *validator) rules(p string, r Rules) {
	if !v.oneOf(p+"/type", r.Type, VariableTypes) {
		return
	}
	lengths := func(allowed bool) {
		for _, f := range []struct {
			name string
			val  *int64
		}{{"min_length", r.MinLength}, {"max_length", r.MaxLength}} {
			switch {
			case f.val == nil:
			case !allowed || *f.val < 0 || *f.val > MaxLengthBound:
				v.fail(p + "/" + f.name)
			}
		}
	}
	numbers := func(allowed bool) {
		for _, f := range []struct {
			name string
			val  *int64
		}{{"minimum", r.Minimum}, {"maximum", r.Maximum}} {
			if f.val != nil && (!allowed || *f.val > MaxSafeInteger || *f.val < -MaxSafeInteger) {
				v.fail(p + "/" + f.name)
			}
		}
	}
	literals := func(allowed bool) {
		for _, f := range []struct {
			name string
			val  *string
		}{{"true_value", r.TrueValue}, {"false_value", r.FalseValue}} {
			switch {
			case f.val == nil:
				if allowed {
					v.fail(p + "/" + f.name)
				}
			case !allowed:
				v.fail(p + "/" + f.name)
			default:
				if v.text(p+"/"+f.name, *f.val, 1, MaxLiteralBytes) && hasControl(*f.val) {
					v.fail(p + "/" + f.name)
				}
			}
		}
	}
	patterns := func(allowed bool) {
		if len(r.Patterns) > 0 && !allowed {
			v.fail(p + "/patterns")
			return
		}
		if v.count(p+"/patterns", len(r.Patterns), 0, MaxPatterns) {
			for i, pat := range r.Patterns {
				v.regex(idx(p+"/patterns", i), pat)
			}
		}
	}
	values := func(allowed bool) {
		if !allowed {
			if len(r.Values) > 0 {
				v.fail(p + "/values")
			}
			return
		}
		if v.count(p+"/values", len(r.Values), 1, MaxEnumValues) {
			seen := map[string]bool{}
			for i, val := range r.Values {
				vp := idx(p+"/values", i)
				if v.text(vp, val, 0, MaxEnumValueBytes) && (seen[val] || hasControl(val)) {
					v.fail(vp)
				}
				seen[val] = true
			}
		}
	}
	switch r.Type {
	case "string":
		lengths(true)
		numbers(false)
		literals(false)
		patterns(true)
		values(false)
		if r.MinLength != nil && r.MaxLength != nil && *r.MinLength > *r.MaxLength {
			v.fail(p + "/min_length")
		}
	case "integer":
		lengths(false)
		numbers(true)
		literals(false)
		patterns(false)
		values(false)
		if r.Minimum != nil && r.Maximum != nil && *r.Minimum > *r.Maximum {
			v.fail(p + "/minimum")
		}
	case "boolean":
		lengths(false)
		numbers(false)
		literals(true)
		patterns(false)
		values(false)
		if r.TrueValue != nil && r.FalseValue != nil && *r.TrueValue == *r.FalseValue {
			v.fail(p + "/false_value")
		}
	case "enum":
		lengths(false)
		numbers(false)
		literals(false)
		patterns(false)
		values(true)
	}
}
