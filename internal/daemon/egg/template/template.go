// Package template is the daemon's only egg template renderer (SPEC-0002
// § Behavior 2, D2, S-05, S-16).
//
// A template is scanned once, left to right. "{{" starts a placeholder that
// ends at the next "}}"; the text between must be an allowlisted key of the
// generated contract (gen/egg). Each placeholder is replaced by its value,
// which is written to the output and never scanned again. There is no escape
// syntax, no function, no include and no second pass.
//
// The context is built only from the ServerSpec fields (SPEC-0005 adds the
// primary allocation of ServerSpec.ports), the Halvo bridge
// gateway address and the heap of the JVM planner (NewContext); it never
// contains daemon configuration, keys, tokens or the process environment.
//
// SPEC-0004 D20/D59: the startup splice {{JVM_OPTS}} is valid only as a whole
// startup argv element of an egg with runtime jvm. RenderArgv replaces that
// element with the trusted planner flags (WithSplice), one argv element per
// flag; the flags are copied verbatim and never scanned again (S-05). Anywhere
// else — a config value, inside a longer element, an egg without runtime —
// the splice is not a key and fails as unknown_key.
//
// SPEC-0002 D65: the startup line of a shell-mode egg (RenderShell) goes
// through the same single pass, but no variable value enters it: {{var.X}}
// becomes the literal text {{X}}, which the image's entrypoint resolves from
// the container's environment. Every other value must match the pattern of the
// location, so the line is the egg author's text and nothing else.
package template

import (
	"errors"
	"maps"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/halvo/halvo/gen/egg"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// Code is the catalog code of every rejected template (contracts/errors.yaml).
const Code = "template_invalid"

var keyPattern = regexp.MustCompile(egg.KeyPattern)

// Error is a rejected template. It never renders template text or values.
type Error struct{ Kind egg.ErrorKind }

func (e *Error) Error() string { return "template invalid: " + string(e.Kind) }

// ErrInvalid matches every *Error with errors.Is.
var ErrInvalid = errors.New("template invalid")

func (e *Error) Is(target error) bool { return target == ErrInvalid }

func invalid(kind egg.ErrorKind) error { return &Error{Kind: kind} }

// Context is the whole template context (the allowlist of § Behavior 2).
type Context struct {
	ServerID  string
	MemoryMiB int64
	// HeapMiB is the planner heap (server.heap_mib, SERVER_MEMORY; D18).
	HeapMiB int64
	// BridgeHost is the server's alias on the Halvo bridge (D12).
	BridgeHost    string
	CPUPercent    int64
	DiskMiB       int64
	ContainerPort int64
	// IP is always 0.0.0.0 for servers built by NewContext.
	IP string
	// PrimaryIP and PrimaryPort are the primary allocation's host address
	// (canonical text) and host port (SPEC-0005 D6); "" and 0 without one.
	PrimaryIP   string
	PrimaryPort int64
	GatewayIPv4 string
	// Vars holds the declared egg variables by environment name (var.NAME).
	Vars map[string]string
	// Runtime is the egg runtime ("jvm" or "" for none); a splice requires
	// the runtime of its contract entry (egg.Splices).
	Runtime string
	// Splices holds the trusted output of each splice key (WithSplice).
	Splices map[string][]string
}

// RuntimeJVM is the runtime value of a JVM egg (EggDefinition.runtime).
const RuntimeJVM = "jvm"

// Locations of a template (egg.Splice.Location; vectors default to
// LocationConfigValue).
const (
	LocationStartupElement = "startup_element"
	LocationConfigValue    = "config_value"
	LocationStartupShell   = "startup_shell"
)

// BridgeHost is the DNS alias of a server on the Halvo bridge: the validated
// server ID with "_" replaced by "-" (D12, S-12).
func BridgeHost(serverID string) string { return strings.ReplaceAll(serverID, "_", "-") }

// WithSplice returns a copy of c whose splice key renders to flags. The flags
// are trusted planner output (internal/shared/jvm); they are copied.
func (c Context) WithSplice(key string, flags []string) Context {
	out := c
	out.Splices = make(map[string][]string, len(c.Splices)+1)
	maps.Copy(out.Splices, c.Splices)
	out.Splices[key] = append([]string{}, flags...)
	return out
}

// primary returns the primary binding's host address in canonical text and
// its host port, or "" and 0 without a valid primary (SPEC-0005 D6). The
// address is parsed, never copied as text (S-05, S-12).
func primary(spec *daemonv1.ServerSpec) (string, int64) {
	for _, p := range spec.GetPorts() {
		if !p.GetPrimary() {
			continue
		}
		a, err := netip.ParseAddr(p.GetHostIp())
		if err != nil || a.Zone() != "" || p.GetHostPort() < 1 || p.GetHostPort() > 65535 {
			return "", 0
		}
		return a.String(), int64(p.GetHostPort())
	}
	return "", 0
}

// NewContext builds the context from the spec and the bridge gateway only.
// The declared variables are the spec's environment entries, which hold the
// egg variable values (SPEC-0002 § Contract delta).
//
// heapMiB is the planner's heap for the spec (SPEC-0004 D18); the runtime is
// taken from the spec, the splice output is added with WithSplice.
func NewContext(spec *daemonv1.ServerSpec, gatewayIPv4 string, heapMiB int64) Context {
	vars := make(map[string]string, len(spec.GetEnvironment()))
	maps.Copy(vars, spec.GetEnvironment())
	runtime := ""
	if spec.GetRuntime() == daemonv1.EggRuntime_EGG_RUNTIME_JVM {
		runtime = RuntimeJVM
	}
	primaryIP, primaryPort := primary(spec)
	return Context{
		ServerID:      spec.GetServerId(),
		MemoryMiB:     int64(spec.GetLimits().GetMemoryBytes() >> 20),
		HeapMiB:       heapMiB,
		BridgeHost:    BridgeHost(spec.GetServerId()),
		Runtime:       runtime,
		CPUPercent:    int64(spec.GetLimits().GetCpuPercent()),
		DiskMiB:       int64(spec.GetLimits().GetDiskBytes() >> 20),
		ContainerPort: int64(spec.GetContainerPort()),
		IP:            "0.0.0.0",
		PrimaryIP:     primaryIP,
		PrimaryPort:   primaryPort,
		GatewayIPv4:   gatewayIPv4,
		Vars:          vars,
	}
}

// value returns the context value of an allowlisted key that is not a var.
func (c Context) value(key string) (string, bool) {
	switch key {
	case "server.id":
		return c.ServerID, true
	case "server.memory_mib":
		return strconv.FormatInt(c.MemoryMiB, 10), true
	case "server.heap_mib":
		return strconv.FormatInt(c.HeapMiB, 10), true
	case "server.bridge_host":
		return c.BridgeHost, true
	case "server.cpu_percent":
		return strconv.FormatInt(c.CPUPercent, 10), true
	case "server.disk_mib":
		return strconv.FormatInt(c.DiskMiB, 10), true
	case "server.container_port":
		return strconv.FormatInt(c.ContainerPort, 10), true
	case "server.ip":
		return c.IP, true
	case "server.primary_ip":
		return c.PrimaryIP, true
	case "server.primary_port":
		return strconv.FormatInt(c.PrimaryPort, 10), true
	case "node.gateway_ipv4":
		return c.GatewayIPv4, true
	}
	return "", false
}

// Render renders one template in a single pass. Any defect — syntax, an
// unknown key, an undeclared variable or a limit — returns *Error before any
// output is used.
func Render(template string, c Context) (string, error) {
	return scan(template, c, plain, true)
}

// Validate checks a template without a full context: every placeholder must
// be an allowlisted key and every var.NAME a declared variable.
func Validate(template string, declared map[string]string) error {
	_, err := scan(template, Context{Vars: declared}, plain, false)
	return err
}

// RenderShell renders the startup line of a shell-mode egg (location
// startup_shell, SPEC-0002 D65). A declared variable becomes the literal text
// {{NAME}}; its value is never read, so the line is the same for every choice
// of variable values. Every other value must match the location's pattern.
func RenderShell(template string, c Context) (string, error) {
	return scan(template, c, shellLine, true)
}

// ValidateShell checks the startup line of a shell-mode egg without a full
// context, as Validate does for the other locations.
func ValidateShell(template string, declared map[string]string) error {
	_, err := scan(template, Context{Vars: declared}, shellLine, false)
	return err
}

// rules are the substitution rules of a location.
type rules struct {
	// references writes {{NAME}} for a declared var.NAME instead of its value.
	references bool
	// value is the pattern of every substituted value, nil for none.
	value *regexp.Regexp
}

var (
	plain     rules
	shellLine = locationRules(LocationStartupShell)
)

// locationRules returns the generated rules of a special location. A contract
// without the location is a build defect, never a fallback to plain
// substitution, which would put variable values into a shell line.
func locationRules(name string) rules {
	for _, l := range egg.Locations() {
		if l.Name == name {
			return rules{references: l.VariablesAsReferences, value: regexp.MustCompile(l.ValuePattern)}
		}
	}
	panic("template: the contract has no location " + name)
}

// scan is the single pass. Values are written to out and never re-read.
func scan(template string, c Context, r rules, render bool) (string, error) {
	if len(template) > egg.MaxTemplateBytes {
		return "", invalid(egg.ErrorTooLong)
	}
	var out strings.Builder
	overflow := false
	write := func(text string) {
		if !render || overflow {
			return
		}
		if out.Len()+len(text) > egg.MaxRenderedBytes {
			overflow = true
			return
		}
		out.WriteString(text)
	}
	count := 0
	for i := 0; i < len(template); {
		if !strings.HasPrefix(template[i:], egg.PlaceholderOpen) {
			next := strings.Index(template[i:], egg.PlaceholderOpen)
			if next < 0 {
				next = len(template) - i
			}
			write(template[i : i+next])
			i += next
			continue
		}
		rest := template[i+len(egg.PlaceholderOpen):]
		end := strings.Index(rest, egg.PlaceholderClose)
		if end < 0 {
			return "", invalid(egg.ErrorSyntax)
		}
		key := rest[:end]
		if key == "" || strings.Contains(key, egg.PlaceholderOpen) {
			return "", invalid(egg.ErrorSyntax)
		}
		if !keyPattern.MatchString(key) {
			return "", invalid(egg.ErrorUnknownKey)
		}
		if count++; count > egg.MaxPlaceholdersPerTemplate {
			return "", invalid(egg.ErrorTooLong)
		}
		var v string
		pattern := r.value
		if name, ok := strings.CutPrefix(key, "var."); ok {
			var declared bool
			if v, declared = c.Vars[name]; !declared {
				return "", invalid(egg.ErrorUndeclaredVariable)
			}
			if r.references {
				v, pattern = egg.PlaceholderOpen+name+egg.PlaceholderClose, nil
			}
		} else {
			var known bool
			if v, known = c.value(key); !known {
				return "", invalid(egg.ErrorUnknownKey)
			}
		}
		if render && pattern != nil && !pattern.MatchString(v) {
			return "", invalid(egg.ErrorValueInvalid)
		}
		write(v)
		i += len(egg.PlaceholderOpen) + end + len(egg.PlaceholderClose)
	}
	if overflow {
		return "", invalid(egg.ErrorTooLong)
	}
	return out.String(), nil
}

// splice returns the contract entry of a template that is exactly one splice
// placeholder ("{{JVM_OPTS}}"), or nil.
func splice(template string) *egg.Splice {
	key, ok := strings.CutPrefix(template, egg.PlaceholderOpen)
	if !ok {
		return nil
	}
	key, ok = strings.CutSuffix(key, egg.PlaceholderClose)
	if !ok || !splicePattern.MatchString(key) {
		return nil
	}
	for _, s := range egg.Splices() {
		if s.Key == key {
			return &s
		}
	}
	return nil
}

var splicePattern = regexp.MustCompile(egg.SplicePattern)

// RenderElement renders one template at location. A startup element that is
// exactly a splice of the context's runtime renders to the trusted splice
// output (zero or more elements, never scanned); every other template renders
// to exactly one element with Render, where a splice is an unknown key.
func RenderElement(template, location string, c Context) ([]string, error) {
	if location == LocationStartupElement {
		if s := splice(template); s != nil {
			flags, present := c.Splices[s.Key]
			if s.Location != LocationStartupElement || s.RequiresRuntime != c.Runtime || !present {
				return nil, invalid(egg.ErrorUnknownKey)
			}
			return append([]string{}, flags...), nil
		}
	}
	v, err := Render(template, c)
	if err != nil {
		return nil, err
	}
	return []string{v}, nil
}

// RenderArgv renders every startup argv template to exactly one element:
// no splitting, no quoting, no shell (D34). A splice element renders to its
// trusted flags, one element each (SPEC-0004 D20); the result has at most
// MaxRenderedArgv elements.
//
// The splice placement rules of ValidateStartup are enforced here again, so
// a caller that skipped the policy still cannot expand a second splice or one
// after a non-flag element.
func RenderArgv(templates []string, c Context) ([]string, error) {
	out := make([]string, 0, len(templates))
	splices := 0
	for i, t := range templates {
		if splice(t) != nil {
			if splices++; splices > 1 || i == 0 {
				return nil, invalid(egg.ErrorUnknownKey)
			}
			for _, before := range templates[1:i] {
				if !strings.HasPrefix(before, "-") {
					return nil, invalid(egg.ErrorUnknownKey)
				}
			}
		}
		v, err := RenderElement(t, LocationStartupElement, c)
		if err != nil {
			return nil, err
		}
		out = append(out, v...)
		if len(out) > MaxRenderedArgv {
			return nil, invalid(egg.ErrorTooLong)
		}
	}
	return out, nil
}

// MaxRenderedArgv bounds the fully rendered argv (SPEC-0004 § Limits).
const MaxRenderedArgv = 128

// ValidateStartup checks a startup argv against the splice rules (egg rules
// 11 and 12, D20): with runtime jvm exactly one element is exactly the
// splice, at index ≥ 1, preceded only by elements that start with "-" after
// argv[0]; without runtime no element is a splice. Every other element must
// pass Validate, where a splice is an unknown key. The planner-owned flag
// check runs on the fully rendered argv (D59), not here.
func ValidateStartup(templates []string, declared map[string]string, runtime string) error {
	splices := 0
	for i, t := range templates {
		if s := splice(t); s != nil {
			if s.RequiresRuntime != runtime || runtime == "" || i == 0 {
				return invalid(egg.ErrorUnknownKey)
			}
			for _, before := range templates[1:i] {
				if !strings.HasPrefix(before, "-") {
					return invalid(egg.ErrorUnknownKey)
				}
			}
			splices++
			continue
		}
		if err := Validate(t, declared); err != nil {
			return err
		}
	}
	if runtime == RuntimeJVM && splices != 1 {
		return invalid(egg.ErrorUnknownKey)
	}
	return nil
}
