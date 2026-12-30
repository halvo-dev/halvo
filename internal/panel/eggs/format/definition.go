// Package format is the Halvo egg format halvo.egg/v1 on the panel side
// (SPEC-0002 § Behavior 1, § Egg validation rules, § Variable semantics,
// ADR-0012): the typed definition in schema order, its strict decoding from
// a JSON tree, the validator that every write path runs (API create and
// update, import confirm, migration), template validation against the
// generated grammar of gen/egg (D2; the panel never renders a template), the
// program rule of startup commands (D50) and the validation of variable
// values.
//
// A stored definition is canonical JSON: keys in schema order (the field
// order of the types below), no insignificant whitespace, at most
// MaxCanonicalBytes.
package format

import (
	"bytes"
	"encoding/json"
)

// FormatV1 is the only definition format.
const FormatV1 = "halvo.egg/v1"

// FeatureHytale is the Hytale device sign-in (SPEC-0013 D35), the one feature
// that a node before NodeLink v1.13 does not know.
const FeatureHytale = "hytale_oauth"

// Limits of a definition (SPEC-0002 § Contract delta, § Limits).
const (
	MaxCanonicalBytes   = 512 << 10
	MaxNameChars        = 64
	MaxAuthorBytes      = 254
	MaxDescriptionBytes = 4096
	MaxTags             = 16
	MaxFeatures         = 6
	MaxImages           = 16
	MaxLabelChars       = 64
	MaxImageRefBytes    = 255
	MaxStartupCommands  = 16
	MaxArgv             = 64
	MinPort             = 1024
	MaxPort             = 65535
	MaxStopCommandBytes = 2048
	MinTimeoutSeconds   = 1
	MaxTimeoutSeconds   = 600
	MaxStartedEntries   = 8
	MaxStartedBytes     = 1024
	MaxConfigFiles      = 32
	MaxConfigPathBytes  = 255
	MaxPathComponents   = 16
	MaxEditsPerFile     = 128
	MaxEditsTotal       = 512
	MaxEditKeyBytes     = 255
	MaxWhenBytes        = 4096
	MaxScriptBytes      = 256 << 10
	MinInstallTimeout   = 60
	MaxInstallTimeout   = 3600
	MaxVariables        = 64
	MaxEnvNameBytes     = 64
	MaxVarNameChars     = 64
	MaxVarDescBytes     = 1024
	MaxValueBytes       = 4096
	MaxLengthBound      = 4096
	MaxPatterns         = 4
	MaxPatternBytes     = 1024
	MaxLiteralBytes     = 16
	MaxEnumValues       = 256
	MaxEnumValueBytes   = 256
	MaxDenylist         = 128
	MaxDenylistBytes    = 255
	// MaxDenylistSegments bounds the path segments of the whole denylist
	// (the daemon's compile bound, internal/daemon/fs; TASK-0130 note):
	// the panel refuses a longer list, so a node never receives one.
	MaxDenylistSegments = 4096
	// MaxEditKeyDepth bounds the segments of an edit key that is a dot path
	// (SPEC-0014 D17, D35; the daemon's depth of a config file).
	MaxEditKeyDepth = 64
	// MaxValues bounds the values of a JSON document with one definition, as
	// strictjson counts them. The largest valid one has about 35 000.
	MaxValues = 50_000
	// MaxSafeInteger is 2^53 − 1, the bound of every integer of the format.
	MaxSafeInteger = 1<<53 - 1
)

// Enumerations of the format.
var (
	Features      = []string{"eula", "java_version", "gsl_token", "pid_limit", "steam_disk_space", FeatureHytale}
	StopKinds     = []string{StopSignal, StopCommand, StopNative}
	StopSignals   = []string{"SIGTERM", "SIGINT", "SIGABRT", "SIGKILL"}
	Parsers       = []string{"properties", "file", "json", "yaml", "ini", "xml", "toml"} // ini, xml, toml: SPEC-0014 D17, D35
	EditTypes     = []string{"string", "integer", "boolean", "auto"}
	Shells        = []string{"bash", "ash", "sh"}
	StartupModes  = []string{StartupModeArgv, StartupModeShell} // D63
	Rootfses      = []string{RootfsReadOnly, RootfsWritable}    // D68
	UserAccess    = []string{"hidden", "read", "write"}
	VariableTypes = []string{"string", "integer", "boolean", "enum"}
)

// Stop kinds. StopNative is the container runtime's own stop: the signal the
// image asks for, SIGTERM by default.
const (
	StopSignal  = "signal"
	StopCommand = "command"
	StopNative  = "native"
)

// Definition is an EggDefinition. The field order is the schema order and
// therefore the canonical key order.
type Definition struct {
	Format                string           `json:"format"`
	Name                  string           `json:"name"`
	Author                string           `json:"author"`
	Description           string           `json:"description"`
	Tags                  []string         `json:"tags"`
	Features              []string         `json:"features"`
	Images                []Image          `json:"images"`
	Startup               []StartupCommand `json:"startup"`
	DefaultPort           int64            `json:"default_port"`
	Stop                  Stop             `json:"stop"`
	StopTimeoutSeconds    int64            `json:"stop_timeout_seconds"`
	StartupTimeoutSeconds int64            `json:"startup_timeout_seconds"`
	Started               Started          `json:"started"`
	ConfigFiles           []ConfigFile     `json:"config_files"`
	Install               *Install         `json:"install"`
	Variables             []Variable       `json:"variables"`
	FileDenylist          []string         `json:"file_denylist"`
	// Runtime is "jvm" or absent (SPEC-0004 D20); omitted from the
	// canonical form when absent, so stored SPEC-0002 definitions stay
	// byte-identical.
	Runtime *string `json:"runtime,omitempty"`
	// StartupMode is "argv", "shell" or absent, which means argv (D63). The
	// canonical form has it only for shell, so every argv egg stays
	// byte-identical.
	StartupMode *string `json:"startup_mode,omitempty"`
}

// Startup modes (D63) and installer root filesystems (D68).
const (
	StartupModeArgv  = "argv"
	StartupModeShell = "shell"
	RootfsReadOnly   = "read_only"
	RootfsWritable   = "writable"
)

// Shell reports whether d is in shell mode: every startup command is one line
// that the image's own entrypoint runs through a shell in the container (D63,
// D64). It is never tokenized, and no variable value is ever part of it (D65).
func (d Definition) Shell() bool { return d.StartupMode != nil && *d.StartupMode == StartupModeShell }

// WritableInstaller reports whether the installer has its own writable
// container layer (D68).
func (d Definition) WritableInstaller() bool {
	return d.Install != nil && d.Install.Rootfs != nil && *d.Install.Rootfs == RootfsWritable
}

// RuntimeJVM is the only runtime value (SPEC-0004 D20).
const RuntimeJVM = "jvm"

// JVM reports whether d declares runtime: jvm.
func (d Definition) JVM() bool { return d.Runtime != nil && *d.Runtime == RuntimeJVM }

// SpliceJVMOpts is the whole startup element the planner's flags replace
// (SPEC-0004 D20).
const SpliceJVMOpts = "{{JVM_OPTS}}"

// Image is a labeled image reference.
type Image struct {
	Label string `json:"label"`
	Ref   string `json:"ref"`
	// JavaMajor is required on every image iff the egg has runtime: jvm
	// (SPEC-0004 D20, rule 10); omitted when absent.
	JavaMajor *int64 `json:"java_major,omitempty"`
}

// StartupCommand is a labeled argv of templates (D34). In shell mode Argv has
// exactly one element, the startup line (D63).
type StartupCommand struct {
	Label string   `json:"label"`
	Argv  []string `json:"argv"`
}

// Stop is a signal, a stdin command or the runtime's own stop, which has
// neither.
type Stop struct {
	Kind    string  `json:"kind"`
	Signal  *string `json:"signal"`
	Command *string `json:"command"`
}

// Started is the started detection.
type Started struct {
	Substrings []string `json:"substrings"`
	Regexes    []string `json:"regexes"`
	StripAnsi  bool     `json:"strip_ansi"`
}

// ConfigFile is one config file patched before every start.
type ConfigFile struct {
	Path   string `json:"path"`
	Parser string `json:"parser"`
	Create bool   `json:"create"`
	// PathTemplate makes Path a template (location config_path). The canonical
	// form has it only when it is true.
	PathTemplate bool         `json:"path_template,omitempty"`
	Edits        []ConfigEdit `json:"edits"`
}

// ConfigEdit is one edit of a config file.
type ConfigEdit struct {
	Key               string  `json:"key"`
	Value             string  `json:"value"`
	Type              string  `json:"type"`
	WhenCurrentEquals *string `json:"when_current_equals"`
	// WhenCurrentMatches is a regular expression instead of WhenCurrentEquals:
	// every match in the current value is replaced by Value, in which $1, ${1}
	// and ${name} are its groups. The canonical form has it only when it is
	// set.
	WhenCurrentMatches *string `json:"when_current_matches,omitempty"`
}

// Install is the install script.
type Install struct {
	Image          string `json:"image"`
	Shell          string `json:"shell"`
	Script         string `json:"script"`
	TimeoutSeconds int64  `json:"timeout_seconds"`
	// Rootfs is "read_only", "writable" or absent, which means read_only
	// (D68). The canonical form has it only for writable.
	Rootfs *string `json:"rootfs,omitempty"`
}

// Variable is an egg variable.
type Variable struct {
	EnvName     string `json:"env_name"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Default     string `json:"default"`
	UserAccess  string `json:"user_access"`
	Rules       Rules  `json:"rules"`
}

// Rules are the structured variable rules (D5).
type Rules struct {
	Type       string   `json:"type"`
	Required   bool     `json:"required"`
	MinLength  *int64   `json:"min_length"`
	MaxLength  *int64   `json:"max_length"`
	Patterns   []string `json:"patterns"`
	Minimum    *int64   `json:"minimum"`
	Maximum    *int64   `json:"maximum"`
	TrueValue  *string  `json:"true_value"`
	FalseValue *string  `json:"false_value"`
	Values     []string `json:"values"`
}

// Canonical renders d as canonical JSON (schema key order, no whitespace,
// no HTML escaping). Nil slices render as [].
func Canonical(d Definition) ([]byte, error) {
	d = d.normalized()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ParseCanonical decodes a stored definition (trusted: it passed the
// validator before it was written).
func ParseCanonical(data []byte) (Definition, error) {
	var d Definition
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return Definition{}, err
	}
	return d.normalized(), nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// normalized replaces nil slices by empty ones, so the JSON form never has
// null where the schema has an array, and drops the defaults of the optional
// members startup_mode and rootfs (D63, D68).
func (d Definition) normalized() Definition {
	d.Tags = nonNil(d.Tags)
	d.Features = nonNil(d.Features)
	d.Images = nonNil(d.Images)
	d.Startup = nonNil(d.Startup)
	for i := range d.Startup {
		d.Startup[i].Argv = nonNil(d.Startup[i].Argv)
	}
	d.Started.Substrings = nonNil(d.Started.Substrings)
	d.Started.Regexes = nonNil(d.Started.Regexes)
	d.ConfigFiles = nonNil(d.ConfigFiles)
	for i := range d.ConfigFiles {
		d.ConfigFiles[i].Edits = nonNil(d.ConfigFiles[i].Edits)
	}
	d.Variables = nonNil(d.Variables)
	for i := range d.Variables {
		d.Variables[i].Rules.Patterns = nonNil(d.Variables[i].Rules.Patterns)
		d.Variables[i].Rules.Values = nonNil(d.Variables[i].Rules.Values)
	}
	d.FileDenylist = nonNil(d.FileDenylist)
	if d.StartupMode != nil && *d.StartupMode == StartupModeArgv {
		d.StartupMode = nil
	}
	if d.Install != nil && d.Install.Rootfs != nil && *d.Install.Rootfs == RootfsReadOnly {
		in := *d.Install // the caller's value stays unchanged
		in.Rootfs = nil
		d.Install = &in
	}
	return d
}

// Clone returns a deep copy of d.
func (d Definition) Clone() Definition {
	b, err := Canonical(d)
	if err != nil {
		return d
	}
	c, err := ParseCanonical(b)
	if err != nil {
		return d
	}
	return c
}

// Variable returns the variable named env, if declared.
func (d Definition) Variable(env string) (Variable, bool) {
	for _, v := range d.Variables {
		if v.EnvName == env {
			return v, true
		}
	}
	return Variable{}, false
}
