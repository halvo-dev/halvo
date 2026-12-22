package main

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/egg"
)

func eggContractTexts(t *testing.T) (string, string) {
	t.Helper()
	return contractText(t, templateSource), contractText(t, vectorsSource)
}

func parseEggTexts(templateText, vectorsText string) (*eggContract, error) {
	ctx, cancel := context.WithTimeout(context.Background(), eggContractDeadline)
	defer cancel()
	return parseEggContract(ctx, []byte(templateText), []byte(vectorsText))
}

const fixtureVector = `- name: fixture
  template: "{{server.id}}"
  context: {server: {id: srv_x}}
  expect: {output: srv_x}
`

// TASK-0016 AC-4 (SPEC-0002 AC-02, D52): one broken fixture per rule of the
// template generator.
// AC: SPEC-0002 AC-02
func TestTemplateContractRejects(t *testing.T) {
	template, _ := eggContractTexts(t)
	vector := func(template, context, expect string) string {
		return "- name: fixture\n  template: " + template + "\n  context: " + context + "\n  expect: " + expect + "\n"
	}
	tests := []struct {
		name, template, vectors, want string
	}{
		// template.yaml
		{"key not matching key_pattern", replaceOnce(t, template, "  - {key: server.id, type: string}\n", "  - {key: server.id, type: string}\n  - {key: server.uuid, type: string}\n"), fixtureVector, "does not match key_pattern"},
		{"key without a section", replaceOnce(t, template, "  - {key: server.id, type: string}\n", "  - {key: id, type: string}\n"), fixtureVector, "does not match key_pattern"},
		{"duplicate key", replaceOnce(t, template, "  - {key: server.id, type: string}\n", "  - {key: server.id, type: string}\n  - {key: server.id, type: integer}\n"), fixtureVector, "duplicate key or prefix"},
		{"duplicate prefix", replaceOnce(t, template, "  - {prefix: var., type: string}\n", "  - {prefix: var., type: string}\n  - {prefix: var., type: string}\n"), fixtureVector, "duplicate key or prefix"},
		{"other prefix", replaceOnce(t, template, "  - {prefix: var., type: string}\n", "  - {prefix: env., type: string}\n"), fixtureVector, "the only prefix"},
		{"key and prefix", replaceOnce(t, template, "  - {prefix: var., type: string}\n", "  - {key: server.id, prefix: var., type: string}\n"), fixtureVector, "exactly one of key and prefix"},
		{"unknown key type", replaceOnce(t, template, "{key: server.ip, type: string}", "{key: server.ip, type: address}"), fixtureVector, "type must be string or integer"},
		{"reserved name listed twice", replaceOnce(t, template, "LD_LIBRARY_PATH]", "LD_LIBRARY_PATH, HOME]"), fixtureVector, "HOME is listed twice"},
		{"base name listed twice", replaceOnce(t, template, "base_env: [SERVER_MEMORY,", "base_env: [TZ, SERVER_MEMORY,"), fixtureVector, "TZ is listed twice"},
		{"base name missing from reserved_env", replaceOnce(t, template, "SERVER_PORT, TZ]", "SERVER_PORT, TZ, JAVA_HOME]"), fixtureVector, "JAVA_HOME is missing from reserved_env"},
		{"invalid environment name", replaceOnce(t, template, "LD_LIBRARY_PATH]", "LD_LIBRARY_PATH, lower]"), fixtureVector, "invalid environment name"},
		{"placeholder limit zero", replaceOnce(t, template, "placeholders_per_template: 64", "placeholders_per_template: 0"), fixtureVector, "limits.placeholders_per_template must be between 1"},
		{"template limit negative", replaceOnce(t, template, "template_bytes: 4096", "template_bytes: -1"), fixtureVector, "limits.template_bytes must be between 1"},
		{"rendered limit zero", replaceOnce(t, template, "rendered_bytes: 65536", "rendered_bytes: 0"), fixtureVector, "limits.rendered_bytes must be between 1"},
		{"limit as a string", replaceOnce(t, template, "rendered_bytes: 65536", "rendered_bytes: '65536'"), fixtureVector, "must be an integer"},
		{"hexadecimal limit", replaceOnce(t, template, "rendered_bytes: 65536", "rendered_bytes: 0x10000"), fixtureVector, "canonical decimal"},
		{"missing limit", replaceOnce(t, template, ", rendered_bytes: 65536", ""), fixtureVector, `missing field "rendered_bytes"`},
		{"other delimiters", replaceOnce(t, template, `open: "{{"`, `open: "${"`), fixtureVector, "delimiters must be"},
		{"unanchored key pattern", replaceOnce(t, template, `{0,63})$'`, `{0,63})'`), fixtureVector, "anchored"},
		{"non-portable key pattern", replaceOnce(t, template, `var\.[A-Z_]`, `var\.\pL`), fixtureVector, "key_pattern"},
		{"unknown field", template + "include: other.yaml\n", fixtureVector, `unknown field "include"`},
		{"other version", replaceOnce(t, template, "version: 1\n", "version: 2\n"), fixtureVector, "version must be 1"},
		{"empty keys", replaceOnce(t, template, "keys:\n", "keys: []\nold_keys:\n"), fixtureVector, "unknown field"},
		// template-vectors.yaml
		{"neither output nor error", template, vector(`"x"`, "{}", "{}"), "exactly one of output, elements and error"},
		{"both output and error", template, vector(`"{{"`, "{}", "{output: x, error: syntax}"), "exactly one of output, elements and error"},
		{"unknown error kind", template, vector(`"{{"`, "{}", "{error: invalid}"), "unknown expected error"},
		{"unknown context section", template, vector(`"x"`, "{env: {HOME: /root}}", "{output: x}"), `unknown field "env"`},
		{"unknown server field", template, vector(`"x"`, "{server: {uuid: x}}", "{output: x}"), "context.server.uuid: field outside the allowlist"},
		{"unknown server field in a negative vector", template, vector(`"{{server.uuid}}"`, "{server: {uuid: x}}", "{error: unknown_key}"), "context.server.uuid: field outside the allowlist"},
		{"unknown node field", template, vector(`"x"`, "{node: {key: secret}}", "{output: x}"), "context.node.key: field outside the allowlist"},
		{"invalid variable name", template, vector(`"x"`, "{vars: {lower: x}}", "{output: x}"), "context.vars.lower: field outside the allowlist"},
		{"integer key as text", template, vector(`"x"`, "{server: {memory_mib: '1024'}}", "{output: x}"), "must be an integer"},
		{"string key as integer", template, vector(`"x"`, "{server: {id: 1}}", "{output: x}"), "must be a string"},
		{"positive vector with an unknown key", template, vector(`"{{server.uuid}}"`, "{}", "{output: x}"), `uses the key "server.uuid" outside the allowlist`},
		{"positive vector with a Pterodactyl key", template, vector(`"{{SERVER_MEMORY}}"`, "{}", "{output: x}"), `uses the key "SERVER_MEMORY" outside the allowlist`},
		{"positive vector with an undeclared variable", template, vector(`"{{var.X}}"`, "{}", "{output: x}"), "the template gives undeclared_variable"},
		{"wrong output", template, vector(`"{{server.id}}"`, "{server: {id: srv_x}}", "{output: srv_y}"), "differs from the single-pass rendering"},
		{"second pass in the output", template, vector(`"{{var.A}}"`, "{server: {id: srv_x}, vars: {A: '{{server.id}}'}}", "{output: srv_x}"), "differs from the single-pass rendering"},
		{"negative vector without its defect", template, vector(`"{{server.id}}"`, "{server: {id: srv_x}}", "{error: syntax}"), "expects syntax, but the template gives an output"},
		{"negative vector with another defect", template, vector(`"{{server.uuid}}"`, "{}", "{error: syntax}"), "expects syntax, but the template gives unknown_key"},
		{"context lacks a used value", template, vector(`"{{server.id}}"`, "{}", "{output: x}"), "context lacks a value for server.id"},
		{"duplicate vector name", template, fixtureVector + fixtureVector, "duplicate vector name"},
		{"invalid vector name", template, strings.Replace(fixtureVector, "name: fixture", "name: Fixture One", 1), "invalid vector name"},
		{"missing template", template, strings.Replace(fixtureVector, "  template: \"{{server.id}}\"\n", "", 1), `missing field "template"`},
		{"null output", template, vector(`""`, "{}", "{output: }"), "must be a string or an integer"},
		{"empty vector list", template, "[]\n", "non-empty list"},
		{"control character", template, vector(`"a\u0007b"`, "{}", `{output: "a\u0007b"}`), "control or formatting"},
		{"bidi control", template, vector(`"a\u202eb"`, "{}", `{output: "a\u202eb"}`), "control or formatting"},
		{"explicit tag", template, vector(`!!str x`, "{}", "{output: x}"), "explicit tags"},
		{"boolean scalar", template, vector(`"x"`, "{}", "{output: true}"), "must be a string or an integer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseEggTexts(tt.template, tt.vectors)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

// D52: negative vectors may and must use keys outside the allowlist; one
// accepted fixture each for unknown_key and undeclared_variable.
func TestTemplateContractAcceptsNegativeVectors(t *testing.T) {
	template, _ := eggContractTexts(t)
	for name, vectors := range map[string]string{
		"unknown_key":         "- name: unknown\n  template: \"{{server.uuid}} {{SERVER_MEMORY}}\"\n  context: {}\n  expect: {error: unknown_key}\n",
		"undeclared_variable": "- name: undeclared\n  template: \"{{var.MISSING}}\"\n  context: {vars: {OTHER: x}}\n  expect: {error: undeclared_variable}\n",
	} {
		t.Run(name, func(t *testing.T) {
			contract, err := parseEggTexts(template, vectors)
			if err != nil {
				t.Fatal(err)
			}
			if len(contract.Vectors) != 1 || contract.Vectors[0].Error != name {
				t.Fatalf("vectors = %+v", contract.Vectors)
			}
		})
	}
}

// TASK-0016 AC-4, negative case 4 (S-07): the templating files are bounded by
// TASK-0003's size, depth and deadline bounds. Run by `task attack`.
// AC: SPEC-0002 AC-02
func TestAttackTemplateContract(t *testing.T) {
	template, vectors := eggContractTexts(t)
	bomb := "- &a [x, x]\n- &b [*a, *a]\n- [*b, *b]\n"
	tests := []struct{ name, template, vectors, want string }{
		{"oversized template file", template + "#" + strings.Repeat("x", maxCatalogBytes), vectors, "exceeds"},
		{"oversized vector file", template, vectors + "#" + strings.Repeat("x", maxCatalogBytes), "exceeds"},
		{"deep template file", template + "x: " + strings.Repeat("[", 64) + strings.Repeat("]", 64) + "\n", vectors, "depth"},
		{"deep vector context", template, "- name: deep\n  template: x\n  context: {vars: {A: {b: {c: {d: {e: {f: x}}}}}}}\n  expect: {output: x}\n", "depth"},
		{"alias bomb", template, bomb, "alias"},
		{"anchor", strings.Replace(template, "limits: {", "limits: &l {", 1), vectors, "anchors"},
		{"merge key", template, "- <<: {name: x}\n  template: x\n  context: {}\n  expect: {output: x}\n", "merge"},
		{"duplicate YAML key", template, "- name: a\n  name: b\n  template: x\n  context: {}\n  expect: {output: x}\n", "duplicate"},
		{"second document", template + "---\nversion: 1\n", vectors, "decode"},
		{"invalid UTF-8", template, "- name: x\n  template: \"\xff\"\n  context: {}\n  expect: {output: x}\n", "decode"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := readEggContract(strings.NewReader(tt.template), strings.NewReader(tt.vectors))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
	t.Run("deadline", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := parseEggContract(ctx, []byte(template), []byte(vectors)); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want the expired deadline", err)
		}
	})
	// Codex review of TASK-0016, finding 2: about 96 KiB of accepted input
	// (raised limits, 8 192 copies of a 4 KiB value) allocated 202 MB before
	// too_long was found. The rendering now stays within its budget.
	t.Run("expansion bomb", func(t *testing.T) {
		raised := replaceOnce(t, template, "placeholders_per_template: 64, template_bytes: 4096", "placeholders_per_template: 8192, template_bytes: 131072")
		bomb := "- name: amplify\n  template: " + strconv.Quote(strings.Repeat("{{var.BIG}}", 8192)) +
			"\n  context: {vars: {BIG: " + strconv.Quote(strings.Repeat("x", 4096)) + "}}\n  expect: {error: too_long}\n"
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		contract, err := parseEggTexts(raised, bomb)
		runtime.ReadMemStats(&after)
		if err != nil || contract.Vectors[0].Error != "too_long" {
			t.Fatalf("bomb = %v, %v", contract, err)
		}
		// Input, parse tree and one rendering budget (64 KiB) fit easily in 8 MiB.
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 8<<20 {
			t.Fatalf("validating %d input bytes allocated %d bytes", len(raised)+len(bomb), allocated)
		}
	})
	t.Run("deadline inside the rendering", func(t *testing.T) {
		contract, err := parseEggTexts(eggContractTexts(t))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, _, err := contract.Template.classify(ctx, contract.Vectors[0]); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want the expired deadline", err)
		}
	})
	t.Run("at the size limit", func(t *testing.T) {
		padded := template + "#" + strings.Repeat("x", maxCatalogBytes-len(template)-1)
		if _, err := readEggContract(strings.NewReader(padded), strings.NewReader(vectors)); err != nil {
			t.Fatalf("limit-sized template file rejected: %v", err)
		}
	})
}

// TASK-0016 AC-3, negative case 2 (S-05): the generated allowlist is exactly
// SPEC-0002 § Behavior 2, and gen/egg holds exactly the validated contract.
// AC: SPEC-0002 AC-01
func TestGeneratedEggContract(t *testing.T) {
	want := []egg.Key{
		{Name: "server.id", Type: egg.KeyTypeString},
		{Name: "server.memory_mib", Type: egg.KeyTypeInteger},
		{Name: "server.heap_mib", Type: egg.KeyTypeInteger},
		{Name: "server.bridge_host", Type: egg.KeyTypeString},
		{Name: "server.cpu_percent", Type: egg.KeyTypeInteger},
		{Name: "server.disk_mib", Type: egg.KeyTypeInteger},
		{Name: "server.container_port", Type: egg.KeyTypeInteger},
		{Name: "server.ip", Type: egg.KeyTypeString},
		// SPEC-0005 D6.
		{Name: "server.primary_ip", Type: egg.KeyTypeString},
		{Name: "server.primary_port", Type: egg.KeyTypeInteger},
		{Name: "node.gateway_ipv4", Type: egg.KeyTypeString},
		{Name: "var.", Prefix: true, Type: egg.KeyTypeString},
	}
	if !slices.Equal(egg.Keys(), want) {
		t.Fatalf("keys = %+v", egg.Keys())
	}
	if egg.KeyPattern != `^(server\.(id|memory_mib|heap_mib|cpu_percent|disk_mib|container_port|ip|bridge_host|primary_ip|primary_port)|node\.gateway_ipv4|var\.[A-Z_][A-Z0-9_]{0,63})$` ||
		egg.PlaceholderOpen != "{{" || egg.PlaceholderClose != "}}" ||
		egg.MaxPlaceholdersPerTemplate != 64 || egg.MaxTemplateBytes != 4096 || egg.MaxRenderedBytes != 65536 {
		t.Fatal("grammar or limits differ from SPEC-0002")
	}
	if !slices.Equal(egg.BaseEnv(), []string{"SERVER_MEMORY", "SERVER_IP", "SERVER_PORT", "TZ"}) {
		t.Fatalf("base env = %v", egg.BaseEnv())
	}
	reserved := []string{"STARTUP", "MODIFIED_STARTUP", "SERVER_MEMORY", "SERVER_IP", "SERVER_PORT", "SERVER_UUID", "P_SERVER_UUID",
		"P_SERVER_ALLOCATION_LIMIT", "UUID", "INTERNAL_IP", "ENV", "HOME", "USER", "HOSTNAME", "TERM", "LANG", "PWD", "TZ",
		"TIMEZONE", "PATH", "SHELL", "LD_PRELOAD", "LD_LIBRARY_PATH"}
	if !slices.Equal(egg.ReservedEnv(), reserved) {
		t.Fatalf("reserved env = %v", egg.ReservedEnv())
	}
	mutated := egg.Keys()
	mutated[0].Name = "mutated"
	if egg.Keys()[0].Name != "server.id" {
		t.Fatal("Keys exposes mutable state")
	}

	contract, err := parseEggTexts(eggContractTexts(t))
	if err != nil {
		t.Fatal(err)
	}
	vectors := append(append(append(egg.Vectors(), egg.ResourceVectors()...), egg.NetworkVectors()...), egg.LocationVectors()...)
	if len(vectors) != len(contract.Vectors) {
		t.Fatalf("generated %d vectors, contract has %d", len(vectors), len(contract.Vectors))
	}
	for i, v := range vectors {
		parsed := contract.Vectors[i]
		if v.Name != parsed.Name || v.Template != parsed.Template || v.Output != parsed.Output || string(v.Error) != parsed.Error || !slices.Equal(v.Elements, parsed.Elements) || !equalContext(v.Context, parsed) ||
			(parsed.Spec == "SPEC-0002" && v.Location != parsed.Location) {
			t.Errorf("vector %s differs from the contract file", v.Name)
		}
	}
	vectors[0].Context.Vars["MUTATED"] = "x"
	if _, ok := egg.Vectors()[0].Context.Vars["MUTATED"]; ok {
		t.Fatal("Vectors exposes mutable state")
	}
}

func equalContext(c egg.Context, v templateVector) bool {
	str := func(p *string, key string) bool {
		value, ok := v.Values[key]
		return (p == nil && !ok) || (p != nil && ok && !value.Integer && value.Str == *p)
	}
	num := func(p *int64, key string) bool {
		value, ok := v.Values[key]
		return (p == nil && !ok) || (p != nil && ok && value.Integer && value.Int == *p)
	}
	vars := len(c.Vars) == len(v.Vars)
	for name, value := range v.Vars {
		vars = vars && c.Vars[name] == value
	}
	return vars && len(v.Values) <= 11 && str(c.ServerPrimaryIp, "server.primary_ip") && num(c.ServerPrimaryPort, "server.primary_port") && str(c.ServerBridgeHost, "server.bridge_host") && num(c.ServerHeapMib, "server.heap_mib") && str(c.ServerId, "server.id") && num(c.ServerMemoryMib, "server.memory_mib") &&
		num(c.ServerCpuPercent, "server.cpu_percent") && num(c.ServerDiskMib, "server.disk_mib") &&
		num(c.ServerContainerPort, "server.container_port") && str(c.ServerIp, "server.ip") && str(c.NodeGatewayIpv4, "node.gateway_ipv4")
}

// TASK-0016 AC-3: the vectors cover every case SPEC-0002 § Contract delta →
// Templating lists.
// AC: SPEC-0002 AC-01
func TestTemplateVectorsCoverSPEC0002(t *testing.T) {
	vectors := append(append(egg.Vectors(), egg.ResourceVectors()...), egg.NetworkVectors()...)
	has := func(what string, match func(egg.Vector) bool) {
		t.Helper()
		if !slices.ContainsFunc(vectors, match) {
			t.Errorf("no vector covers %s", what)
		}
	}
	for _, key := range egg.Keys() {
		has("the key "+key.Name, func(v egg.Vector) bool {
			if key.Prefix {
				return v.Error == "" && strings.HasPrefix(v.Template, "{{"+key.Name) && len(v.Context.Vars) > 0
			}
			return v.Error == "" && v.Template == "{{"+key.Name+"}}"
		})
	}
	for name, template := range map[string]string{
		"an unterminated placeholder": "{{server.id", "an open delimiter at the end": "{{",
		"an empty placeholder": "{{}}", "a nested placeholder": "{{server.{{server.id}}}}",
		"a recursion attempt": "{{env.{{X}}}}",
	} {
		has("the syntax error "+name, func(v egg.Vector) bool { return v.Error == egg.ErrorSyntax && v.Template == template })
	}
	has("a lone }} as literal", func(v egg.Vector) bool { return v.Error == "" && strings.Contains(v.Template, " }} ") })
	has("an unknown key", func(v egg.Vector) bool { return v.Error == egg.ErrorUnknownKey && v.Template == "{{server.uuid}}" })
	has("daemon configuration", func(v egg.Vector) bool {
		return v.Error == egg.ErrorUnknownKey && strings.HasPrefix(v.Template, "{{config.")
	})
	has("an undeclared variable", func(v egg.Vector) bool { return v.Error == egg.ErrorUndeclaredVariable })
	for _, hostile := range []string{"{{server.id}}", "}}", "'", `"`, "$(", "`", "${HOME}", "*", " ", `\`} {
		has("a value containing "+hostile, func(v egg.Vector) bool {
			value, ok := v.Context.Vars["A"]
			return ok && v.Template == "{{var.A}}" && v.Output == value && strings.Contains(value, hostile)
		})
	}
	has("a multibyte value", func(v egg.Vector) bool {
		value := v.Context.Vars["A"]
		return v.Template == "{{var.A}}" && v.Output == value && utf8.RuneCountInString(value) < len(value)
	})
	limit := func(what string, size func(egg.Vector) int, max int) {
		has(what+" at the limit", func(v egg.Vector) bool { return v.Error == "" && size(v) == max })
		has(what+" at the limit + 1", func(v egg.Vector) bool { return v.Error == egg.ErrorTooLong && size(v) == max+1 })
	}
	limit("the template bytes", func(v egg.Vector) int { return len(v.Template) }, egg.MaxTemplateBytes)
	limit("the placeholder count", func(v egg.Vector) int { return strings.Count(v.Template, "{{") }, egg.MaxPlaceholdersPerTemplate)
	limit("the rendered bytes", func(v egg.Vector) int {
		if v.Error == "" {
			return len(v.Output)
		}
		return strings.Count(v.Template, "{{var.BIG}}")*len(v.Context.Vars["BIG"]) + len(strings.ReplaceAll(v.Template, "{{var.BIG}}", ""))
	}, egg.MaxRenderedBytes)
}

// TASK-0016 AC-9: FuzzTemplateContract runs with TASK-0003's bounds; wired
// into `task attack` by TASK-0020.
func FuzzTemplateContract(f *testing.F) {
	template := contractTextF(f, templateSource)
	f.Add(template, fixtureVector)
	f.Add(template, "- name: a\n  template: \"{{var.A}}{{\"\n  context: {vars: {A: \"{{var.A}}\"}}\n  expect: {error: syntax}\n")
	f.Add("version: 1\nkeys: &k [*k]\n", "[]")
	f.Fuzz(func(t *testing.T, templateText, vectorsText string) {
		if len(templateText) > maxCatalogBytes+1 || len(vectorsText) > maxCatalogBytes+1 {
			return
		}
		start := time.Now()
		contract, err := readEggContract(strings.NewReader(templateText), strings.NewReader(vectorsText))
		if elapsed := time.Since(start); elapsed > eggContractDeadline {
			t.Fatalf("validation took %v", elapsed)
		}
		if err != nil {
			return
		}
		source, err := renderEggGo(contract)
		if err != nil {
			t.Fatalf("accepted contract does not render: %v", err)
		}
		if _, err := parser.ParseFile(token.NewFileSet(), "egg.go", source, parser.AllErrors); err != nil {
			t.Fatal(err)
		}
		for _, v := range contract.Vectors {
			if v.Error == "" && len(v.Output) > contract.Template.Limits.RenderedBytes {
				t.Fatalf("positive vector %s exceeds the rendered limit", v.Name)
			}
		}
	})
}

func contractTextF(f *testing.F, name string) string {
	f.Helper()
	data, err := readRepositoryFile(name)
	if err != nil {
		f.Fatal(err)
	}
	return data
}
