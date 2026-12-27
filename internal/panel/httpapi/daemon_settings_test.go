package httpapi_test

import (
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
)

// The matrix calls the daemon settings of a node that takes them, and no
// release negotiates v1.13 yet. Set before the first test, because the tests
// run in parallel.
func init() {
	infra.SupportedContractVersions = append([]string{infra.DaemonSettingsContractVersion}, infra.SupportedContractVersions...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
}
