//go:build linux || darwin

package archive

import (
	"context"
	"fmt"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// ErrIdle is the cause of an operation that made no progress.
var ErrIdle = errIdle

// TestServer is a server directory for the tests of package archive_test.
type TestServer struct{ *env }

// NewTestServer returns an empty server directory.
func NewTestServer(t testing.TB) TestServer { t.Helper(); return TestServer{newEnv(t, 0)} }

// Unpack stores data as a file and extracts it into dest, or merges it when
// merge is set. It returns what is in dest after a success: "/" for a
// directory, else the start of the checksum, with "x" for a program. A failed
// operation must leave nothing behind.
func (s TestServer) Unpack(ctx context.Context, t testing.TB, data []byte, dest string, merge bool, lim Limits) (map[string]string, Result, error) {
	t.Helper()
	s.n++
	src := fmt.Sprintf("archive-%d", s.n)
	s.put(t, src, data)
	staging, err := s.root.CreateStaging(context.Background(), fmt.Sprintf("extract-%d", s.n))
	must(t, err)
	var res Result
	if merge {
		res, err = Merge(ctx, s.root, src, dest, staging, lim, func() error { return nil }, nil)
	} else {
		res, err = Extract(ctx, s.root, src, dest, staging, lim, nil)
	}
	if err != nil || merge {
		s.cleanup(t, staging)
	}
	if err != nil {
		return nil, res, err
	}
	out := map[string]string{}
	for name, n := range s.tree(t, dest) {
		switch {
		case n.dir:
			out[name] = "/"
		case n.exec:
			out[name] = fmt.Sprintf("x%x", n.sum[:4])
		default:
			out[name] = fmt.Sprintf("%x", n.sum[:4])
		}
	}
	return out, res, nil
}

// Open stores data as a file and opens it.
func (s TestServer) Open(t testing.TB, data []byte) *fs.Reader {
	t.Helper()
	s.put(t, "opened", data)
	r, err := s.root.Open(context.Background(), "opened", 0)
	must(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// Put stores data as the file name.
func (s TestServer) Put(t testing.TB, name, data string) { t.Helper(); s.put(t, name, []byte(data)) }

// SetDenylist sets the denylist of the server.
func (s TestServer) SetDenylist(t testing.TB, patterns ...string) {
	t.Helper()
	deny(t, s.env, patterns...)
}
