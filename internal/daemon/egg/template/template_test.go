package template

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

func vectorContext(v egg.Vector) Context {
	c := Context{Vars: v.Context.Vars}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	num := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	c.ServerID = str(v.Context.ServerId)
	c.MemoryMiB = num(v.Context.ServerMemoryMib)
	c.HeapMiB = num(v.Context.ServerHeapMib)
	c.BridgeHost = str(v.Context.ServerBridgeHost)
	c.Runtime = v.Runtime
	c.Splices = v.Context.Splices
	c.CPUPercent = num(v.Context.ServerCpuPercent)
	c.DiskMiB = num(v.Context.ServerDiskMib)
	c.ContainerPort = num(v.Context.ServerContainerPort)
	c.IP = str(v.Context.ServerIp)
	c.PrimaryIP = str(v.Context.ServerPrimaryIp)
	c.PrimaryPort = num(v.Context.ServerPrimaryPort)
	c.GatewayIPv4 = str(v.Context.NodeGatewayIpv4)
	return c
}

// conformanceVectors are every generated set (SPEC-0004 D79): the
// SPEC-0002/0003 vectors, the SPEC-0004 resource and splice vectors and
// the SPEC-0005 primary allocation vectors (AC-27).
func conformanceVectors() []egg.Vector {
	return append(append(egg.Vectors(), egg.ResourceVectors()...), egg.NetworkVectors()...)
}

// AC-22, SPEC-0004 AC-18 and D79: every conformance vector of the generated
// contract passes, the existing set (egg.Vectors) and the SPEC-0004 set
// (egg.ResourceVectors) alike.
// AC: SPEC-0004 AC-18
// AC: SPEC-0004 AC-22
func TestConformanceVectors(t *testing.T) {
	if len(egg.Vectors()) == 0 || len(egg.ResourceVectors()) == 0 || len(egg.NetworkVectors()) == 0 {
		t.Fatal("no vectors")
	}
	for _, v := range conformanceVectors() {
		t.Run(v.Name, func(t *testing.T) {
			location := v.Location
			if location == "" {
				location = LocationConfigValue
			}
			out, err := RenderElement(v.Template, location, vectorContext(v))
			if v.Error != "" {
				var e *Error
				if !errors.As(err, &e) || e.Kind != v.Error {
					t.Fatalf("Render error = %v, want %s", err, v.Error)
				}
				if !errors.Is(err, ErrInvalid) || out != nil {
					t.Fatalf("negative vector produced %q, %v", out, err)
				}
				if location == LocationConfigValue {
					if verr := Validate(v.Template, v.Context.Vars); verr == nil && v.Error != egg.ErrorTooLong {
						t.Fatalf("Validate accepted a %s vector", v.Error)
					}
				} else if verr := ValidateStartup([]string{"java", v.Template}, v.Context.Vars, v.Runtime); verr == nil && v.Error != egg.ErrorTooLong {
					t.Fatalf("ValidateStartup accepted a %s vector", v.Error)
				}
				return
			}
			if err != nil {
				t.Fatalf("Render = %q, %v", out, err)
			}
			if v.Elements != nil {
				if !slices.Equal(out, v.Elements) {
					t.Fatalf("splice = %q, want %q", out, v.Elements)
				}
				if err = ValidateStartup([]string{"java", v.Template}, v.Context.Vars, v.Runtime); err != nil {
					t.Fatalf("ValidateStartup rejected a positive splice vector: %v", err)
				}
				return
			}
			if len(out) != 1 || out[0] != v.Output {
				t.Fatalf("Render = %q; want %q", out, v.Output)
			}
			if err = Validate(v.Template, v.Context.Vars); err != nil {
				t.Fatalf("Validate rejected a positive vector: %v", err)
			}
		})
	}
}

// AC-22, S-05: values are written once and never scanned again.
// AC: SPEC-0002 AC-22
func TestSinglePass(t *testing.T) {
	c := Context{ServerID: "srv_x", Vars: map[string]string{"A": "{{server.id}}", "B": "{{var.A}}", "C": "{{"}}
	for template, want := range map[string]string{
		"{{var.A}}":            "{{server.id}}",
		"{{var.B}}":            "{{var.A}}",
		"{{var.C}}server.id}}": "{{server.id}}",
		"{{var.C}}{{var.A}}":   "{{{{server.id}}",
	} {
		got, err := Render(template, c)
		if err != nil || got != want {
			t.Fatalf("Render(%q) = %q, %v; want %q", template, got, err, want)
		}
	}
}

// AC-46 (renderer part), D34: one argv element per template whatever the
// value contains; nothing is split or quoted.
// AC: SPEC-0002 AC-46
func TestArgvOneElementPerTemplate(t *testing.T) {
	hostile := []string{"a b", "'", "\"", "$(id)", "`id`", "${HOME}", "*", "\\", "x;y|z&", "ü😀", "", " leading", "-Xmx1G --evil"}
	for _, value := range hostile {
		c := Context{Vars: map[string]string{"V": value}}
		argv, err := RenderArgv([]string{"java", "{{var.V}}", "-D{{var.V}}=1"}, c)
		if err != nil || len(argv) != 3 || argv[0] != "java" || argv[1] != value || argv[2] != "-D"+value+"=1" {
			t.Fatalf("value %q: argv %q, %v", value, argv, err)
		}
	}
	for _, v := range conformanceVectors() {
		if v.Error != "" || v.Elements != nil {
			continue
		}
		argv, err := RenderArgv([]string{v.Template}, vectorContext(v))
		if err != nil || len(argv) != 1 || argv[0] != v.Output {
			t.Fatalf("%s: %q, %v", v.Name, argv, err)
		}
	}
	if _, err := RenderArgv([]string{"ok", "{{nope}}"}, Context{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid element accepted: %v", err)
	}
}

func TestNewContextUsesOnlyTheSpec(t *testing.T) {
	spec := &daemonv1.ServerSpec{ServerId: "srv_01jd5m3w9q8k7c6v5b4n3x2z1a", ContainerPort: 25565, Environment: map[string]string{"JAR": "server.jar"}, Limits: &daemonv1.ServerLimits{MemoryBytes: 1024 << 20, CpuPercent: 200, DiskBytes: 10240 << 20, Pids: 512}}
	c := NewContext(spec, "172.29.0.1", 256)
	got, err := Render("{{server.id}} {{server.memory_mib}} {{server.cpu_percent}} {{server.disk_mib}} {{server.container_port}} {{server.ip}} {{node.gateway_ipv4}} {{var.JAR}} {{server.heap_mib}} {{server.bridge_host}}", c)
	want := "srv_01jd5m3w9q8k7c6v5b4n3x2z1a 1024 200 10240 25565 0.0.0.0 172.29.0.1 server.jar 256 srv-01jd5m3w9q8k7c6v5b4n3x2z1a"
	if err != nil || got != want {
		t.Fatalf("got %q, %v", got, err)
	}
	spec.Environment["JAR"] = "changed"
	if c.Vars["JAR"] != "server.jar" {
		t.Fatal("context aliases the spec environment")
	}
	if _, err = Render("{{var.UNDECLARED}}", c); !errors.Is(err, ErrInvalid) {
		t.Fatal("undeclared variable rendered")
	}
}

// SPEC-0005 AC-27, D6: server.primary_ip and server.primary_port come from
// the spec's primary binding, parsed into canonical text; without a primary
// (or with a malformed one) they render "" and 0; values holding the keys
// stay literal (single pass, S-05).
// AC: SPEC-0005 AC-27
func TestPrimaryAllocationKeys(t *testing.T) {
	spec := &daemonv1.ServerSpec{ServerId: "srv_01jd5m3w9q8k7c6v5b4n3x2z1a", ContainerPort: 25565, Environment: map[string]string{"MOTD": "{{server.primary_port}}", "ADDR": "{{server.primary_ip}}:{{var.MOTD}}"},
		Ports: []*daemonv1.PortBinding{{HostIp: "127.0.0.2", HostPort: 25570, ContainerPort: 25570}, {HostIp: "2001:db8::5", HostPort: 25566, ContainerPort: 25565, Primary: true}}}
	c := NewContext(spec, "172.29.0.1", 256)
	for template, want := range map[string]string{
		"{{server.primary_ip}}":                           "2001:db8::5",
		"{{server.primary_port}}":                         "25566",
		"{{server.container_port}}":                       "25565",
		"[{{server.primary_ip}}]:{{server.primary_port}}": "[2001:db8::5]:25566",
		"{{var.MOTD}}":                                    "{{server.primary_port}}",
		"{{var.ADDR}}":                                    "{{server.primary_ip}}:{{var.MOTD}}",
		"-Dport={{server.primary_port}} {{var.MOTD}}":     "-Dport=25566 {{server.primary_port}}",
	} {
		if got, err := Render(template, c); err != nil || got != want {
			t.Errorf("Render(%q) = %q, %v; want %q", template, got, err, want)
		}
	}
	for name, ports := range map[string][]*daemonv1.PortBinding{
		"none":          nil,
		"no primary":    {{HostIp: "203.0.113.5", HostPort: 25570, ContainerPort: 25570}},
		"malformed ip":  {{HostIp: "{{server.id}}", HostPort: 25566, ContainerPort: 25565, Primary: true}},
		"zone":          {{HostIp: "fe80::1%eth0", HostPort: 25566, ContainerPort: 25565, Primary: true}},
		"port overflow": {{HostIp: "203.0.113.5", HostPort: 70000, ContainerPort: 25565, Primary: true}},
	} {
		spec.Ports = ports
		got, err := Render("{{server.primary_ip}}|{{server.primary_port}}", NewContext(spec, "172.29.0.1", 256))
		if err != nil || got != "|0" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	if err := Validate("{{server.primary_ip}}:{{server.primary_port}}", nil); err != nil {
		t.Fatal(err)
	}
}

func TestErrorDoesNotRenderInput(t *testing.T) {
	_, err := Render("{{secret-value}}", Context{})
	if err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("error leaks the template: %v", err)
	}
}

const canary = "CANARY-7f3a9c1e-not-reachable"

// hostileTemplates try to reach daemon state through names other daemons or
// template engines expose (Wings CVE-2026-52855, T-C03).
var hostileTemplates = []string{
	"{{config.token}}", "{{config.docker.interface}}", "{{env.HOME}}", "{{env.HALVO_CANARY}}", "{{node.key}}", "{{node.private_key}}",
	"{{server.build.env.HALVO_CANARY}}", "{{.Token}}", "{{ .Env.HALVO_CANARY }}", "${HALVO_CANARY}", "$HALVO_CANARY", "{{var.HALVO_CANARY}}",
	"{{server.id}}{{var.A}}", "{{var.A}}{{var.A}}", "{{env.{{var.A}}}}", "{{{{var.A}}}}", "{{var.{{var.A}}}}", "%HALVO_CANARY%",
	"{{signing_keys}}", "{{journal}}", "{{node.gateway_ipv4}}", "{{server.ip}}",
	"{{server.primary_ip}}", "{{server.primary_port}}", "{{server.primary_ip}}{{var.A}}", "{{server.primary_{{var.A}}}}",
}

// reference is an independent single-pass reading used by the fuzzer: it
// finds placeholders with a regular expression instead of the scanner.
var placeholder = regexp.MustCompile(`(?s)\{\{(.*?)\}\}`)

func reference(template string, c Context) (string, egg.ErrorKind) {
	return referenceAt(template, c, false)
}

// literalValue is the value of an allowlisted key that is no variable.
func literalValue(key string, c Context) string {
	switch key {
	case "server.id":
		return c.ServerID
	case "server.memory_mib":
		return strconv.FormatInt(c.MemoryMiB, 10)
	case "server.heap_mib":
		return strconv.FormatInt(c.HeapMiB, 10)
	case "server.bridge_host":
		return c.BridgeHost
	case "server.cpu_percent":
		return strconv.FormatInt(c.CPUPercent, 10)
	case "server.disk_mib":
		return strconv.FormatInt(c.DiskMiB, 10)
	case "server.container_port":
		return strconv.FormatInt(c.ContainerPort, 10)
	case "server.ip":
		return c.IP
	case "server.primary_ip":
		return c.PrimaryIP
	case "server.primary_port":
		return strconv.FormatInt(c.PrimaryPort, 10)
	case "node.gateway_ipv4":
		return c.GatewayIPv4
	}
	return ""
}

// shellValue is D65's rule for a literal value, written out independently of
// the generated pattern.
func shellValue(v string) bool {
	for _, r := range v {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._:-", r) {
			return false
		}
	}
	return len(v) <= 255
}

// referenceAt reads the template at the default location or, with shell, as
// the startup line of a shell-mode egg (SPEC-0002 D65).
func referenceAt(template string, c Context, shell bool) (string, egg.ErrorKind) {
	if len(template) > egg.MaxTemplateBytes {
		return "", egg.ErrorTooLong
	}
	var out strings.Builder
	last, count := 0, 0
	for _, m := range placeholder.FindAllStringSubmatchIndex(template, -1) {
		literal := template[last:m[0]]
		if strings.Contains(literal, "{{") {
			return "", egg.ErrorSyntax
		}
		out.WriteString(literal)
		key := template[m[2]:m[3]]
		if key == "" || strings.Contains(key, "{{") {
			return "", egg.ErrorSyntax
		}
		if !keyPattern.MatchString(key) {
			return "", egg.ErrorUnknownKey
		}
		count++
		if count > egg.MaxPlaceholdersPerTemplate {
			return "", egg.ErrorTooLong
		}
		switch {
		case strings.HasPrefix(key, "var."):
			v, ok := c.Vars[key[4:]]
			if !ok {
				return "", egg.ErrorUndeclaredVariable
			}
			if shell {
				v = "{{" + key[4:] + "}}"
			}
			out.WriteString(v)
		default:
			v := literalValue(key, c)
			if shell && !shellValue(v) {
				return "", egg.ErrorValueInvalid
			}
			out.WriteString(v)
		}
		last = m[1]
	}
	tail := template[last:]
	if strings.Contains(tail, "{{") {
		return "", egg.ErrorSyntax
	}
	out.WriteString(tail)
	if out.Len() > egg.MaxRenderedBytes {
		return "", egg.ErrorTooLong
	}
	return out.String(), ""
}

func TestReferenceAgreesWithVectors(t *testing.T) {
	for _, v := range conformanceVectors() {
		if v.Location == LocationStartupElement {
			continue // splice vectors: RenderElement, not the scalar reference
		}
		out, kind := reference(v.Template, vectorContext(v))
		if kind != v.Error || out != v.Output {
			t.Fatalf("%s: reference %q %q", v.Name, out, kind)
		}
	}
}

// AC-22, AC-34: FuzzRender checks the renderer against the reference single
// pass, the one-element argv rule, and that no canary escapes into output.
// AC: SPEC-0002 AC-22
// AC: SPEC-0002 AC-34
func FuzzRender(f *testing.F) {
	for _, v := range conformanceVectors() {
		f.Add(v.Template, "{{server.id}}")
	}
	for _, seed := range hostileTemplates {
		f.Add(seed, "$(id) {{var.A}}")
	}
	f.Fuzz(func(t *testing.T, template, value string) {
		c := Context{ServerID: "srv_x", MemoryMiB: 1024, HeapMiB: 256, BridgeHost: "srv-x", CPUPercent: 100, DiskMiB: 4096, ContainerPort: 25565, IP: "0.0.0.0", PrimaryIP: "203.0.113.5", PrimaryPort: 25566, GatewayIPv4: "172.29.0.1", Vars: map[string]string{"A": value, "B": "b"}}
		got, err := Render(template, c)
		want, kind := reference(template, c)
		if kind != "" {
			var e *Error
			if !errors.As(err, &e) || e.Kind != kind {
				// Two defects may be reported in either order only when both
				// exist; the reference reports the first by position, as does
				// the scanner, so the classes must agree.
				t.Fatalf("Render(%q) error %v, reference %s", template, err, kind)
			}
			return
		}
		if err != nil || got != want {
			t.Fatalf("Render(%q) = %q, %v; reference %q", template, got, err, want)
		}
		argv, err := RenderArgv([]string{template}, c)
		if err != nil || len(argv) != 1 {
			t.Fatalf("argv %q, %v", argv, err)
		}
		if strings.Contains(got, canary) && !strings.Contains(template, canary) && !strings.Contains(value, canary) {
			t.Fatalf("canary escaped into %q", got)
		}
	})
}

// shellVectors are the generated vectors of the location startup_shell.
func shellVectors(t testing.TB) []egg.Vector {
	var out []egg.Vector
	for _, v := range egg.LocationVectors() {
		if v.Location == LocationStartupShell {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		t.Fatal("no startup_shell vectors")
	}
	return out
}

// AC-55, D65: every startup_shell vector passes, in the renderer, in the
// policy check and in the reference that the fuzzer uses.
//
// Task: TASK-0555 AC-02
// AC: SPEC-0002 AC-55
func TestShellVectors(t *testing.T) {
	for _, v := range shellVectors(t) {
		t.Run(v.Name, func(t *testing.T) {
			c := vectorContext(v)
			got, err := RenderShell(v.Template, c)
			verr := ValidateShell(v.Template, v.Context.Vars)
			if out, kind := referenceAt(v.Template, c, true); kind != v.Error || out != v.Output {
				t.Fatalf("reference %q %q", out, kind)
			}
			if v.Error == "" {
				if err != nil || got != v.Output || verr != nil {
					t.Fatalf("RenderShell = %q, %v; ValidateShell %v; want %q", got, err, verr, v.Output)
				}
				return
			}
			var e *Error
			if !errors.As(err, &e) || e.Kind != v.Error || got != "" {
				t.Fatalf("RenderShell = %q, %v; want %s", got, err, v.Error)
			}
			// A value is known only at the start of the server.
			if wantErr := v.Error != egg.ErrorValueInvalid; (verr != nil) != wantErr {
				t.Fatalf("ValidateShell = %v, want an error: %v", verr, wantErr)
			}
		})
	}
}

// D65: the splice of the JVM planner is no key of a shell line, whatever the
// context holds, and the default location still substitutes values.
//
// Task: TASK-0555 AC-02
// AC: SPEC-0002 AC-55
func TestShellLineHasNoSplice(t *testing.T) {
	c := Context{Runtime: RuntimeJVM, Vars: map[string]string{"A": "a b"}}.WithSplice("JVM_OPTS", []string{"-Xmx1G"})
	for _, line := range []string{"{{JVM_OPTS}}", "java {{JVM_OPTS}}"} {
		if got, err := RenderShell(line, c); !errors.Is(err, ErrInvalid) {
			t.Errorf("RenderShell(%q) = %q, %v", line, got, err)
		}
		if err := ValidateShell(line, nil); !errors.Is(err, ErrInvalid) {
			t.Errorf("ValidateShell(%q) = %v", line, err)
		}
	}
	if got, err := Render("{{var.A}}", c); err != nil || got != "a b" {
		t.Errorf("Render = %q, %v", got, err)
	}
}

// AC-55, S-05: FuzzRenderShell renders one line with two unrelated sets of
// variable values. The output is byte-identical, equals the single-pass
// reference and holds no value that the line does not spell out itself.
//
// Task: TASK-0555 AC-02
// AC: SPEC-0002 AC-55
func FuzzRenderShell(f *testing.F) {
	for _, v := range shellVectors(f) {
		f.Add(v.Template, "$(touch /home/container/pwned)", "`id`", "203.0.113.5")
	}
	for _, seed := range hostileTemplates {
		f.Add(seed, "{{server.id}}", "{{var.A}}", "$(id)")
	}
	f.Fuzz(func(t *testing.T, template, one, two, host string) {
		c := Context{ServerID: "srv_x", MemoryMiB: 1024, HeapMiB: 256, BridgeHost: host, CPUPercent: 100, DiskMiB: 4096, ContainerPort: 25565, IP: "0.0.0.0", PrimaryIP: "2001:db8::5", PrimaryPort: 25566, GatewayIPv4: "172.29.0.1", Vars: map[string]string{"A": one, "B": two}}
		got, err := RenderShell(template, c)
		want, kind := referenceAt(template, c, true)
		if kind != "" {
			var e *Error
			if !errors.As(err, &e) || e.Kind != kind || got != "" {
				t.Fatalf("RenderShell(%q) = %q, %v, reference %s", template, got, err, kind)
			}
		} else if err != nil || got != want {
			t.Fatalf("RenderShell(%q) = %q, %v; reference %q", template, got, err, want)
		}
		c.Vars = map[string]string{"A": two + canary, "B": one + canary}
		again, againErr := RenderShell(template, c)
		if again != got || (againErr == nil) != (err == nil) {
			t.Fatalf("RenderShell(%q) depends on the variable values: %q, %v and %q, %v", template, got, err, again, againErr)
		}
		if strings.Contains(again, canary) && !strings.Contains(template, canary) && !strings.Contains(host, canary) {
			t.Fatalf("a value reached the line %q", again)
		}
		if verr := ValidateShell(template, c.Vars); err == nil && verr != nil {
			t.Fatalf("ValidateShell(%q) = %v for a line that renders", template, verr)
		}
	})
}
