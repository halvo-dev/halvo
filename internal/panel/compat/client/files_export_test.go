package client

import "github.com/halvo/halvo/internal/panel/compat/core"

// NodeFiles is the File API of the nodes, which a test can replace.
type NodeFiles = nodeFiles

// NewWithFiles is New with another File API.
func NewWithFiles(services *core.Services, files NodeFiles) *Handler {
	h := New(services, nil, func() bool { return false })
	h.files = files
	return h
}
