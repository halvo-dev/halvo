package format

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Decode reads an EggDefinition from a decoded JSON tree (jsonbody values:
// jsonbody.Object, []any, string, json.Number, bool, nil) strictly: every
// member is required, unknown members, wrong types, fractional or
// out-of-range integers are field errors with a JSON Pointer below prefix.
// Bounds and rules are the validator's job (Validate).
func Decode(prefix string, v any) (Definition, []problem.FieldError) {
	d := &decoder{}
	def := d.definition(prefix, v)
	return def.normalized(), d.errs
}

type decoder struct {
	errs []problem.FieldError
}

func (d *decoder) fail(ptr string) {
	d.errs = append(d.errs, problem.Field(ptr, apierrors.ValidationFailed))
}

func idx(prefix string, i int) string { return prefix + "/" + strconv.Itoa(i) }

func (d *decoder) object(ptr string, v any, keys ...string) (jsonbody.Object, bool) {
	o, ok := v.(jsonbody.Object)
	if !ok {
		d.fail(ptr)
		return nil, false
	}
	// Unknown members in sorted order: the errors (and import issues) are
	// deterministic for the same input.
	for _, k := range slices.Sorted(maps.Keys(o)) {
		if !slices.Contains(keys, k) {
			d.fail(jsonbody.Pointer(ptr, k))
		}
	}
	return o, true
}

func (d *decoder) member(ptr string, o jsonbody.Object, key string) (any, string, bool) {
	p := jsonbody.Pointer(ptr, key)
	v, ok := o[key]
	if !ok {
		d.fail(p)
		return nil, p, false
	}
	return v, p, true
}

func (d *decoder) str(ptr string, o jsonbody.Object, key string) string {
	v, p, ok := d.member(ptr, o, key)
	if !ok {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		d.fail(p)
	}
	return s
}

func (d *decoder) nstr(ptr string, o jsonbody.Object, key string) *string {
	v, p, ok := d.member(ptr, o, key)
	if !ok || v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		d.fail(p)
		return nil
	}
	return &s
}

// ostr decodes a member that is optional and not nullable; the validator
// checks its enum.
func (d *decoder) ostr(ptr string, o jsonbody.Object, key string) *string {
	v, present := o[key]
	if !present {
		return nil
	}
	if v == nil {
		d.fail(jsonbody.Pointer(ptr, key))
		return nil
	}
	return d.nstr(ptr, o, key)
}

// onstr decodes a member that is optional and nullable.
func (d *decoder) onstr(ptr string, o jsonbody.Object, key string) *string {
	if _, present := o[key]; !present {
		return nil
	}
	return d.nstr(ptr, o, key)
}

func (d *decoder) boolean(ptr string, o jsonbody.Object, key string) bool {
	v, p, ok := d.member(ptr, o, key)
	if !ok {
		return false
	}
	b, ok := v.(bool)
	if !ok {
		d.fail(p)
	}
	return b
}

// toInt converts a JSON number that is an integer within ±(2^53 − 1).
func toInt(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil || i > MaxSafeInteger || i < -MaxSafeInteger {
		return 0, false
	}
	return i, true
}

func (d *decoder) integer(ptr string, o jsonbody.Object, key string) int64 {
	v, p, ok := d.member(ptr, o, key)
	if !ok {
		return 0
	}
	i, ok := toInt(v)
	if !ok {
		d.fail(p)
	}
	return i
}

func (d *decoder) ninteger(ptr string, o jsonbody.Object, key string) *int64 {
	v, p, ok := d.member(ptr, o, key)
	if !ok || v == nil {
		return nil
	}
	i, ok := toInt(v)
	if !ok {
		d.fail(p)
		return nil
	}
	return &i
}

func (d *decoder) array(ptr string, o jsonbody.Object, key string) ([]any, string) {
	v, p, ok := d.member(ptr, o, key)
	if !ok {
		return nil, p
	}
	a, ok := v.([]any)
	if !ok {
		d.fail(p)
		return nil, p
	}
	return a, p
}

func (d *decoder) strings(ptr string, o jsonbody.Object, key string) []string {
	a, p := d.array(ptr, o, key)
	out := make([]string, 0, len(a))
	for i, e := range a {
		s, ok := e.(string)
		if !ok {
			d.fail(idx(p, i))
			continue
		}
		out = append(out, s)
	}
	return out
}

func (d *decoder) definition(ptr string, v any) Definition {
	var def Definition
	o, ok := d.object(ptr, v, "format", "name", "author", "description", "tags", "features", "images", "startup",
		"default_port", "stop", "stop_timeout_seconds", "startup_timeout_seconds", "started", "config_files",
		"install", "variables", "file_denylist", "runtime", "startup_mode")
	if !ok {
		return def
	}
	def.Format = d.str(ptr, o, "format")
	def.Name = d.str(ptr, o, "name")
	def.Author = d.str(ptr, o, "author")
	def.Description = d.str(ptr, o, "description")
	def.Tags = d.strings(ptr, o, "tags")
	def.Features = d.strings(ptr, o, "features")
	images, p := d.array(ptr, o, "images")
	for i, e := range images {
		ip := idx(p, i)
		if io, ok := d.object(ip, e, "label", "ref", "java_major"); ok {
			im := Image{Label: d.str(ip, io, "label"), Ref: d.str(ip, io, "ref")}
			if _, present := io["java_major"]; present {
				// Optional and not nullable (SPEC-0004 § Contract delta).
				if v := d.ninteger(ip, io, "java_major"); v != nil {
					im.JavaMajor = v
				} else if io["java_major"] == nil {
					d.fail(jsonbody.Pointer(ip, "java_major"))
				}
			}
			def.Images = append(def.Images, im)
		}
	}
	startup, p := d.array(ptr, o, "startup")
	for i, e := range startup {
		sp := idx(p, i)
		if so, ok := d.object(sp, e, "label", "argv"); ok {
			def.Startup = append(def.Startup, StartupCommand{Label: d.str(sp, so, "label"), Argv: d.strings(sp, so, "argv")})
		}
	}
	def.DefaultPort = d.integer(ptr, o, "default_port")
	if v, sp, ok := d.member(ptr, o, "stop"); ok {
		if so, ok := d.object(sp, v, "kind", "signal", "command"); ok {
			def.Stop = Stop{Kind: d.str(sp, so, "kind"), Signal: d.nstr(sp, so, "signal"), Command: d.nstr(sp, so, "command")}
		}
	}
	def.StopTimeoutSeconds = d.integer(ptr, o, "stop_timeout_seconds")
	def.StartupTimeoutSeconds = d.integer(ptr, o, "startup_timeout_seconds")
	if v, sp, ok := d.member(ptr, o, "started"); ok {
		if so, ok := d.object(sp, v, "substrings", "regexes", "strip_ansi"); ok {
			def.Started = Started{Substrings: d.strings(sp, so, "substrings"), Regexes: d.strings(sp, so, "regexes"), StripAnsi: d.boolean(sp, so, "strip_ansi")}
		}
	}
	files, p := d.array(ptr, o, "config_files")
	for i, e := range files {
		def.ConfigFiles = append(def.ConfigFiles, d.configFile(idx(p, i), e))
	}
	if v, ip, ok := d.member(ptr, o, "install"); ok && v != nil {
		if io, ok := d.object(ip, v, "image", "shell", "script", "timeout_seconds", "rootfs"); ok {
			def.Install = &Install{Image: d.str(ip, io, "image"), Shell: d.str(ip, io, "shell"),
				Script: d.str(ip, io, "script"), TimeoutSeconds: d.integer(ip, io, "timeout_seconds"),
				Rootfs: d.ostr(ip, io, "rootfs")}
		}
	}
	vars, p := d.array(ptr, o, "variables")
	for i, e := range vars {
		def.Variables = append(def.Variables, d.variable(idx(p, i), e))
	}
	def.FileDenylist = d.strings(ptr, o, "file_denylist")
	def.Runtime = d.ostr(ptr, o, "runtime")
	def.StartupMode = d.ostr(ptr, o, "startup_mode")
	return def
}

func (d *decoder) configFile(ptr string, v any) ConfigFile {
	var f ConfigFile
	o, ok := d.object(ptr, v, "path", "parser", "create", "path_template", "edits")
	if !ok {
		return f
	}
	f.Path = d.str(ptr, o, "path")
	f.Parser = d.str(ptr, o, "parser")
	f.Create = d.boolean(ptr, o, "create")
	if _, present := o["path_template"]; present {
		f.PathTemplate = d.boolean(ptr, o, "path_template")
	}
	edits, p := d.array(ptr, o, "edits")
	for i, e := range edits {
		ep := idx(p, i)
		if eo, ok := d.object(ep, e, "key", "value", "type", "when_current_equals", "when_current_matches"); ok {
			f.Edits = append(f.Edits, ConfigEdit{Key: d.str(ep, eo, "key"), Value: d.str(ep, eo, "value"),
				Type: d.str(ep, eo, "type"), WhenCurrentEquals: d.nstr(ep, eo, "when_current_equals"),
				WhenCurrentMatches: d.onstr(ep, eo, "when_current_matches")})
		}
	}
	return f
}

func (d *decoder) variable(ptr string, v any) Variable {
	var vr Variable
	o, ok := d.object(ptr, v, "env_name", "name", "description", "default", "user_access", "rules")
	if !ok {
		return vr
	}
	vr.EnvName = d.str(ptr, o, "env_name")
	vr.Name = d.str(ptr, o, "name")
	vr.Description = d.str(ptr, o, "description")
	vr.Default = d.str(ptr, o, "default")
	vr.UserAccess = d.str(ptr, o, "user_access")
	if rv, rp, ok := d.member(ptr, o, "rules"); ok {
		if ro, ok := d.object(rp, rv, "type", "required", "min_length", "max_length", "patterns", "minimum",
			"maximum", "true_value", "false_value", "values"); ok {
			vr.Rules = Rules{
				Type: d.str(rp, ro, "type"), Required: d.boolean(rp, ro, "required"),
				MinLength: d.ninteger(rp, ro, "min_length"), MaxLength: d.ninteger(rp, ro, "max_length"),
				Patterns: d.strings(rp, ro, "patterns"),
				Minimum:  d.ninteger(rp, ro, "minimum"), Maximum: d.ninteger(rp, ro, "maximum"),
				TrueValue: d.nstr(rp, ro, "true_value"), FalseValue: d.nstr(rp, ro, "false_value"),
				Values: d.strings(rp, ro, "values"),
			}
		}
	}
	return vr
}

// DecodeJSON decodes and validates a definition from JSON text (strict:
// duplicate members and trailing data are errors). It is the path of a
// halvo.egg/v1 import and of tests.
func DecodeJSON(data []byte) (Definition, []problem.FieldError, error) {
	obj, err := jsonbody.ParseUpTo(data, MaxValues)
	if err != nil {
		return Definition{}, nil, fmt.Errorf("format: %w", err)
	}
	def, errs := Decode("", obj)
	if len(errs) > 0 {
		return def, errs, nil
	}
	return def, Validate(def), nil
}
