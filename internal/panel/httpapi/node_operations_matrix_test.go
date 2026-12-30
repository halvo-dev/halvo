package httpapi_test

import (
	"net/http"
	"strings"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// admittedNodeOperations are the operations of TASK-0581 with the outcome of
// an admitted caller in the matrix: its node has no stream, so nothing starts
// and there is no run to read. What they do on a connected node is tested in
// internal/panel/infra/http.
var admittedNodeOperations = map[string]string{
	"getNodeDockerDiskUsage":   "404",
	"startNodeDockerDiskUsage": "status 409",
	"getNodeImagePrune":        "404",
	"startNodeImagePrune":      "status 409",
	"getNodeDiagnostics":       "404",
	"createNodeDiagnostics":    "status 409",
	"downloadNodeDiagnostics":  "404",
}

func init() {
	for _, op := range []string{"startNodeImagePrune", "createNodeDiagnostics", "downloadNodeDiagnostics"} {
		matrixNoOp[op] = "the matrix node has no stream and no run"
	}
}

// admitted is the outcome of a caller that rule admits.
func admitted(rule permissions.Rule) string {
	if out, ok := admittedNodeOperations[rule.OperationID]; ok {
		return out
	}
	return "allow"
}

// nodeOperationRequests builds one request per operation. A new bundle needs
// a sudo ticket (account_mutation), so it runs on a sudo session of the caller.
func (w *world) nodeOperationRequests() map[string]func(string, paneltest.User) paneltest.Request {
	node := "/api/application/nodes/" + w.nodeID
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for op := range admittedNodeOperations {
		rule := permissions.OperationRules(op)[0]
		requests[op] = func(c string, u paneltest.User) paneltest.Request {
			req := paneltest.Request{Method: rule.Method, Path: node + rule.Path[len("/api/application/nodes/{node_id}"):], Cookie: c}
			if rule.Method == http.MethodPost {
				req.Body = map[string]any{}
			}
			if class, _ := permissions.OperationClass(op); class == permissions.ClassAccountMutation && c != "" {
				w.resetRates()
				req.Cookie = w.mfaSudo(u)
			}
			if op == "uploadNodeDiagnostics" {
				req.Body = map[string]any{"content_sha256": strings.Repeat("0", 64)}
			}
			return req
		}
	}
	return requests
}
