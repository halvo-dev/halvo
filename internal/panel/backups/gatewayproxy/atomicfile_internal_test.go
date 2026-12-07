package gatewayproxy

import "github.com/halvo/halvo/internal/shared/atomicfile"

// writePanelFile writes a gateway file like the panel does.
func writePanelFile(path string, data []byte) error {
	return atomicfile.WriteFile(path, data, panelFile)
}
