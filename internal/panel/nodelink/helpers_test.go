package nodelink_test

import (
	"io"
	"sync/atomic"
)

// readFlag records whether the server read the request body.
type readFlag struct {
	read *atomic.Bool
	body io.ReadCloser
}

func (r readFlag) Read(p []byte) (int, error) {
	r.read.Store(true)
	return r.body.Read(p)
}

func (r readFlag) Close() error { return r.body.Close() }
