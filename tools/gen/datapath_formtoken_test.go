package main

import (
	"strings"
	"testing"
)

// formAuthOn turns operationID into a form-authenticated operation like
// downloadFile: security: [], x-halvo-token-in-body: token and a form body.
func formAuthOn(t *testing.T, text, operationID, bodySchema string) string {
	t.Helper()
	text = inOperation(t, text, operationID, "      security:\n        - dataPathToken: []\n", "      security: []\n")
	text = inOperation(t, text, operationID, "      x-halvo-route-class: rest\n", "      x-halvo-route-class: rest\n      x-halvo-token-in-body: token\n")
	return inOperation(t, text, operationID, "          application/json:\n            schema:\n              $ref: '#/components/schemas/"+bodySchema+"'\n",
		"          application/x-www-form-urlencoded:\n            schema:\n              $ref: '#/components/schemas/DownloadForm'\n")
}

// TASK-0021 review finding 2 (D8, D30): the form-token exception is
// downloadFile's alone; every other operation uses bearer security, and
// downloadFile cannot switch to bearer.
func TestDaemonFormTokenOnlyForDownload(t *testing.T) {
	base := daemonContractText(t)
	for _, c := range []struct{ name, text, want string }{
		{"form auth on createDirectory", formAuthOn(t, base, "createDirectory", "DirectoryRequest"), "allowed only for downloadFile"},
		{"form auth on moveEntries", formAuthOn(t, base, "moveEntries", "MoveRequest"), "allowed only for downloadFile"},
		{"downloadFile with bearer", inOperation(t, inOperation(t, base, "downloadFile", "      security: []\n", "      security:\n        - dataPathToken: []\n"),
			"downloadFile", "      x-halvo-token-in-body: token\n", ""), "downloadFile must carry its token in the form body"},
		{"downloadFile with another field", inOperation(t, base, "downloadFile", "x-halvo-token-in-body: token\n", "x-halvo-token-in-body: path\n"), "x-halvo-token-in-body must be token"},
		{"downloadFile at another path", replaceOnce(t, base, "  /api/servers/{server_id}/fs/download:\n", "  /api/servers/{server_id}/fs/fetch:\n"), "allowed only for downloadFile"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := validateDaemonText(t, c.text)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}
