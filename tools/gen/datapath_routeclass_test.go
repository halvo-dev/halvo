package main

import (
	"strings"
	"testing"
)

// referencedStream moves readContent's 200 response into
// components.responses and sets its route class.
func referencedStream(t *testing.T, class string) string {
	t.Helper()
	text := daemonContractText(t)
	start := strings.Index(text, "operationId: readContent\n")
	from := strings.Index(text[start:], "        '200':\n          description: The file content.\n") + start
	to := strings.Index(text[from:], "        default:\n") + from
	inline := text[from:to]
	text = text[:from] + "        '200':\n          $ref: '#/components/responses/FileStream'\n" + text[to:]
	response := strings.ReplaceAll(strings.TrimPrefix(inline, "        '200':\n"), "\n    ", "\n")
	response = strings.TrimPrefix(response, "    ")
	text = replaceOnce(t, text, "  responses:\n    Problem:\n", "  responses:\n    FileStream:\n"+response+"    Problem:\n")
	return inOperation(t, text, "readContent", "x-halvo-route-class: transfer\n", "x-halvo-route-class: "+class+"\n")
}

// TASK-0021 review finding 3 (D40): a referenced octet-stream response is a
// stream too; references are resolved before the route class is checked.
func TestDaemonRouteClassResolvesResponseReferences(t *testing.T) {
	if _, err := validateDaemonText(t, referencedStream(t, "transfer")); err != nil {
		t.Fatalf("referenced stream with transfer: %v", err)
	}
	if _, err := validateDaemonText(t, referencedStream(t, "rest")); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("referenced stream with rest: %v", err)
	}
	for name, ref := range map[string]string{
		"unknown response":   "'#/components/responses/Missing'",
		"non-local response": "'other.yaml#/components/responses/FileStream'",
		"schema reference":   "'#/components/schemas/Entry'",
	} {
		t.Run(name, func(t *testing.T) {
			text := replaceOnce(t, referencedStream(t, "transfer"), "$ref: '#/components/responses/FileStream'", "$ref: "+ref)
			if _, err := validateDaemonText(t, text); err == nil || !strings.Contains(err.Error(), "response reference") {
				t.Fatalf("error = %v", err)
			}
		})
	}
	nested := replaceOnce(t, referencedStream(t, "transfer"), "    FileStream:\n      description: The file content.\n", "    FileStream:\n      $ref: '#/components/responses/Problem'\n      description: The file content.\n")
	if _, err := validateDaemonText(t, nested); err == nil || !strings.Contains(err.Error(), "response reference") {
		t.Fatalf("nested response reference: %v", err)
	}
}
