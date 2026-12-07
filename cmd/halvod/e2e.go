//go:build halvo_e2e

package main

import "github.com/halvo/halvo/internal/daemon/platform"

// The self-update test node and its release host (SPEC-0012 AC-05); they
// exist only in halvo_e2e builds.
func init() {
	testCommands["e2e-update-node"] = platform.E2EUpdateNode
	testCommands["e2e-file-server"] = platform.E2EFileServer
}
