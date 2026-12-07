package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

const validError = "  - code: not_found\n    type: urn:halvo:problem:not_found\n    status: 404\n    title: Resource not found\n"
const validPermission = "  - key: server.console.read\n    group: console\n    action: read\n    scope: server\n    description_en: Read the console.\n    description_de: Konsole lesen.\n    grantable_to: [subuser, admin_role, api_key]\n"

func TestGenerateErrors(t *testing.T) {
	tests := []struct{ name, input, wantError string }{
		{"valid", "errors:\n" + validError, ""},
		{"duplicate code", "errors:\n" + validError + validError, "duplicate error code"},
		{"unknown field", "errors:\n" + validError + "    typo: true\n", "typo"},
		{"unknown root", "errors:\n" + validError + "extra: true\n", "extra"},
		{"invalid status", "errors:\n" + strings.ReplaceAll(validError, "404", "999"), "invalid HTTP error status"},
		{"success status", "errors:\n" + strings.ReplaceAll(validError, "404", "200"), "invalid HTTP error status"},
		{"unassigned status", "errors:\n" + strings.ReplaceAll(validError, "404", "499"), "invalid HTTP error status"},
		{"missing status", "errors:\n" + strings.ReplaceAll(validError, "    status: 404\n", ""), "invalid HTTP error status"},
		{"invalid code", "errors:\n" + strings.ReplaceAll(validError, "not_found", "not-found"), "invalid error code"},
		{"reserved identifier", "errors:\n" + strings.ReplaceAll(validError, "not_found", "code"), "conflicts with a generated Go identifier"},
		{"invalid problem type", "errors:\n" + strings.ReplaceAll(validError, "urn:halvo:problem:not_found", "not_found"), "invalid problem type"},
		{"missing title", "errors:\n" + strings.ReplaceAll(validError, "Resource not found", "''"), "missing title"},
		{"empty", "errors: []\n", "empty"},
		{"null", "null\n", "string scalar"},
		{"second document", "errors:\n" + validError + "---\nerrors: []\n", "decode catalog"},
		{"duplicate YAML key", "errors:\n" + validError + "    code: internal\n", "duplicate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { checkGeneration(t, generateErrors, tt.input, tt.wantError) })
	}
}

func TestGeneratePermissions(t *testing.T) {
	tests := []struct{ name, input, wantError string }{
		{"valid", "permissions:\n" + validPermission, ""},
		{"duplicate key", "permissions:\n" + validPermission + validPermission, "duplicate permission key"},
		{"unknown field", "permissions:\n" + validPermission + "    typo: true\n", "typo"},
		{"unknown root", "permissions:\n" + validPermission + "extra: true\n", "extra"},
		{"root sequence", "- permissions: []\n", "decode catalog"},
		{"root scalar", "permissions: text\n", "decode catalog"},
		{"second document", "permissions:\n" + validPermission + "---\npermissions: []\n", "decode catalog"},
		{"duplicate YAML key", "permissions:\n" + validPermission + "    key: admin.nodes.manage\n", "duplicate"},
		{"invalid scope", "permissions:\n" + strings.ReplaceAll(validPermission, "scope: server", "scope: user"), "invalid scope"},
		{"mismatched scope", "permissions:\n" + strings.ReplaceAll(validPermission, "scope: server", "scope: admin"), "invalid scope"},
		{"missing scope", "permissions:\n" + strings.ReplaceAll(validPermission, "    scope: server\n", ""), "invalid scope"},
		{"invalid key", "permissions:\n" + strings.ReplaceAll(validPermission, "server.console.read", "server.console-read"), "invalid permission key"},
		{"invalid group", "permissions:\n" + strings.ReplaceAll(validPermission, "group: console", "group: other"), "invalid group/action"},
		{"invalid action", "permissions:\n" + strings.ReplaceAll(validPermission, "action: read", "action: 'Read!'"), "invalid group/action"},
		{"missing English", "permissions:\n" + strings.ReplaceAll(validPermission, "Read the console.", "''"), "missing localized description"},
		{"missing German", "permissions:\n" + strings.ReplaceAll(validPermission, "Konsole lesen.", "''"), "missing localized description"},
		{"invalid grant", "permissions:\n" + strings.ReplaceAll(validPermission, "subuser, admin_role, api_key", "owner"), "invalid grant target"},
		{"duplicate grant", "permissions:\n" + strings.ReplaceAll(validPermission, "subuser, admin_role, api_key", "subuser, subuser"), "duplicate grant target"},
		{"empty grants", "permissions:\n" + strings.ReplaceAll(validPermission, "subuser, admin_role, api_key", ""), "missing grantable_to"},
		{"admin subuser", "permissions:\n" + strings.ReplaceAll(strings.ReplaceAll(validPermission, "server.console.read", "admin.console.read"), "scope: server", "scope: admin"), "cannot be granted to a subuser"},
		{"empty", "permissions: []\n", "empty"},
		{"identifier collision", "permissions:\n" +
			strings.ReplaceAll(strings.ReplaceAll(validPermission, "console.read", "console.read_key"), "action: read", "action: read_key") +
			strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(validPermission, "console.read", "console_read.key"), "group: console", "group: console_read"), "action: read", "action: key"), "duplicate Go identifier"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { checkGeneration(t, generatePermissions, tt.input, tt.wantError) })
	}
}

func TestStrictScalarAndUnicodeRejection(t *testing.T) {
	tests := []struct {
		name, root, entry, old, value, want string
		generate                            func(io.Reader) ([]byte, error)
	}{
		{"boolean code", "errors", validError, "code: not_found", "code: true", "string scalar", generateErrors},
		{"binary code", "errors", validError, "code: not_found", "code: !!binary Zm9v", "string scalar", generateErrors},
		{"numeric title", "errors", validError, "title: Resource not found", "title: 123", "string scalar", generateErrors},
		{"float status", "errors", validError, "status: 404", "status: 404.0", "decimal integer", generateErrors},
		{"hex status", "errors", validError, "status: 404", "status: 0x194", "decimal integer", generateErrors},
		{"quoted status", "errors", validError, "status: 404", "status: '404'", "decimal integer", generateErrors},
		{"octal status", "errors", validError, "status: 404", "status: 0624", "decimal integer", generateErrors},
		{"control title", "errors", validError, "title: Resource not found", "title: \"bad\\0title\"", "control or formatting", generateErrors},
		{"bidi title", "errors", validError, "title: Resource not found", "title: \"bad\\u202Etitle\"", "control or formatting", generateErrors},
		{"format title", "errors", validError, "title: Resource not found", "title: \"bad\\u200Btitle\"", "control or formatting", generateErrors},
		{"numeric key", "permissions", validPermission, "key: server.console.read", "key: 123", "string scalar", generatePermissions},
		{"boolean group", "permissions", validPermission, "group: console", "group: true", "string scalar", generatePermissions},
		{"numeric action", "permissions", validPermission, "action: read", "action: 123", "string scalar", generatePermissions},
		{"boolean scope", "permissions", validPermission, "scope: server", "scope: true", "string scalar", generatePermissions},
		{"numeric English", "permissions", validPermission, "description_en: Read the console.", "description_en: 123", "string scalar", generatePermissions},
		{"binary German", "permissions", validPermission, "description_de: Konsole lesen.", "description_de: !!binary Zm9v", "string scalar", generatePermissions},
		{"numeric grant", "permissions", validPermission, "[subuser, admin_role, api_key]", "[123]", "string scalar", generatePermissions},
		{"control description", "permissions", validPermission, "description_de: Konsole lesen.", "description_de: \"bad\\0description\"", "control or formatting", generatePermissions},
		{"bidi description", "permissions", validPermission, "description_en: Read the console.", "description_en: \"bad\\u202Edescription\"", "control or formatting", generatePermissions},
		{"format description", "permissions", validPermission, "description_en: Read the console.", "description_en: \"bad\\u200Bdescription\"", "control or formatting", generatePermissions},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkGeneration(t, tt.generate, tt.root+":\n"+strings.ReplaceAll(tt.entry, tt.old, tt.value), tt.want)
		})
	}
	for _, tt := range []struct {
		root, entry string
		generate    func(io.Reader) ([]byte, error)
	}{
		{"errors", validError, generateErrors}, {"permissions", validPermission, generatePermissions},
	} {
		t.Run(tt.root, func(t *testing.T) {
			checkGeneration(t, tt.generate, tt.root+": &catalog\n"+tt.entry, "anchors")
			checkGeneration(t, tt.generate, tt.root+":\n"+tt.entry+"    <<: {extra: text}\n", "merge keys")
			checkGeneration(t, tt.generate, tt.root+":\n"+strings.Replace(tt.entry, "  - ", "  - &entry ", 1)+"  - *entry\n", "anchors")
			checkGeneration(t, tt.generate, tt.root+": *missing\n", "decode catalog")
		})
	}
}

func checkGeneration(t *testing.T, generate func(io.Reader) ([]byte, error), input, wantError string) {
	t.Helper()
	output, err := generate(strings.NewReader(input))
	if wantError != "" {
		if err == nil || !strings.Contains(err.Error(), wantError) {
			t.Fatalf("error = %v, want %q", err, wantError)
		}
		if output != nil {
			t.Fatal("invalid catalog produced output")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(output, []byte("// Code generated ")) || !bytes.Contains(output, []byte("DO NOT EDIT.")) {
		t.Fatal("missing generated header")
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "generated.go", output, parser.AllErrors); err != nil {
		t.Fatal(err)
	}
	second, err := generate(strings.NewReader(input))
	if err != nil || !bytes.Equal(output, second) {
		t.Fatalf("generation is not deterministic: %v", err)
	}
}

func TestCatalogOrderDoesNotAffectOutput(t *testing.T) {
	for _, tt := range []struct {
		name, root, first, second string
		generate                  func(io.Reader) ([]byte, error)
	}{
		{"errors", "errors:\n", validError, strings.ReplaceAll(validError, "not_found", "internal"), generateErrors},
		{"permissions", "permissions:\n", validPermission, strings.ReplaceAll(strings.ReplaceAll(validPermission, "console.read", "power.start"), "group: console\n    action: read", "group: power\n    action: start"), generatePermissions},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, err := tt.generate(strings.NewReader(tt.root + tt.first + tt.second))
			if err != nil {
				t.Fatal(err)
			}
			b, err := tt.generate(strings.NewReader(tt.root + tt.second + tt.first))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(a, b) {
				t.Fatal("catalog reordering changed output")
			}
		})
	}
}

func TestAttackCatalogLimits(t *testing.T) {
	for _, tt := range []struct {
		root     string
		generate func(io.Reader) ([]byte, error)
	}{
		{"errors", generateErrors}, {"permissions", generatePermissions},
	} {
		checkGeneration(t, tt.generate, strings.Repeat(" ", maxCatalogBytes+1), "exceeds")
		checkGeneration(t, tt.generate, tt.root+": "+strings.Repeat("[", 64)+"0"+strings.Repeat("]", 64), "depth")
		checkGeneration(t, tt.generate, tt.root+": &loop [*loop]", "anchors")
	}
}

func TestCatalogSizeBoundary(t *testing.T) {
	for _, tt := range []struct {
		input    string
		generate func(io.Reader) ([]byte, error)
	}{
		{"errors:\n" + validError, generateErrors}, {"permissions:\n" + validPermission, generatePermissions},
	} {
		input := tt.input + "#" + strings.Repeat("x", maxCatalogBytes-len(tt.input)-1)
		if _, err := tt.generate(strings.NewReader(input)); err != nil {
			t.Fatalf("limit-sized catalog rejected: %v", err)
		}
		if _, err := tt.generate(strings.NewReader(input + "x")); err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("oversized catalog error = %v", err)
		}
	}
}

type readyWriter struct {
	ready chan struct{}
	once  sync.Once
}

func (w *readyWriter) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte("ready")) {
		w.once.Do(func() { close(w.ready) })
	}
	return len(data), nil
}

func blockingChild(ctx context.Context, executable string) *exec.Cmd {
	return exec.CommandContext(ctx, executable, "-test.run=^TestCatalogBlockingChild$")
}

func TestCatalogProcessDeadline(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	input, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := input.Close(); err != nil {
			t.Error(err)
		}
		if err := hold.Close(); err != nil {
			t.Error(err)
		}
	})
	ready := &readyWriter{ready: make(chan struct{})}
	done := make(chan error, 1)
	var child *exec.Cmd
	go func() {
		done <- command(2*time.Second, func(ctx context.Context) *exec.Cmd {
			child = blockingChild(ctx, self)
			child.Env = append(os.Environ(), "HALVO_GEN_TEST_CHILD=1")
			child.Stdin, child.Stdout = input, ready
			return child
		})
	}()
	select {
	case <-ready.ready:
	case err := <-done:
		t.Fatalf("child did not start: %v", err)
	}
	err = <-done
	var exit *exec.ExitError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &exit) {
		t.Fatalf("running child error = %v", err)
	}
	if child.ProcessState == nil || child.ProcessState.Success() {
		t.Fatal("deadline did not terminate the running child")
	}
	if err := child.Process.Signal(os.Interrupt); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("child was not reaped: %v", err)
	}
	if child.WaitDelay == 0 {
		t.Fatal("process wait is not bounded")
	}
}

func TestCatalogBlockingChild(t *testing.T) {
	if os.Getenv("HALVO_GEN_TEST_CHILD") != "1" {
		return
	}
	if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func TestCatalogReadFailure(t *testing.T) {
	for _, generate := range []func(io.Reader) ([]byte, error){generateErrors, generatePermissions} {
		if _, err := generate(brokenReader{}); err == nil || !strings.Contains(err.Error(), "read catalog") {
			t.Fatalf("error = %v", err)
		}
	}
}

func FuzzCatalogs(f *testing.F) {
	f.Add("errors:\n" + validError)
	f.Add("permissions:\n" + validPermission)
	f.Add("errors: &loop [*loop]")
	f.Add(contractTextF(f, jvmSource))
	f.Add(contractTextF(f, "contracts/activity.yaml"))
	f.Add(contractTextF(f, "contracts/settings.yaml"))
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > maxCatalogBytes+1 {
			return
		}
		for _, generate := range []func(io.Reader) ([]byte, error){generateErrors, generatePermissions} {
			out, err := generate(strings.NewReader(input))
			if err == nil {
				if _, err := parser.ParseFile(token.NewFileSet(), "generated.go", out, parser.AllErrors); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, render := range []func() ([]byte, error){
			func() ([]byte, error) {
				c, err := parseActivityCatalog(strings.NewReader(input))
				if err != nil {
					return nil, err
				}
				return renderActivityGo(c.Events, c.NotRecorded)
			},
			func() ([]byte, error) {
				c, err := parseSettings(strings.NewReader(input))
				if err != nil {
					return nil, err
				}
				return renderSettingsGo(c)
			},
		} {
			if out, err := render(); err == nil {
				if _, err := parser.ParseFile(token.NewFileSet(), "catalog.go", out, parser.AllErrors); err != nil {
					t.Fatal(err)
				}
			}
		}
		if c, err := parseJVMContract(strings.NewReader(input)); err == nil {
			out, err := renderJVMGo(c)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parser.ParseFile(token.NewFileSet(), "jvm.go", out, parser.AllErrors); err != nil {
				t.Fatal(err)
			}
		}
	})
}
