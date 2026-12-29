//go:build linux || darwin

package sftp

import "sync"

// streamSize is the size of the file a write handle makes. A setstat uses it
// inside the read-only gate, where it must not wait for the mutex of the handle:
// WriteAt and Close hold that one when they enter the gate. Nothing waits while
// it holds mu, and both values change together, so a size that was answered with
// success is the one the handle publishes.
type streamSize struct {
	mu sync.Mutex
	// written is the size so far, or the decided one; it never falls.
	written int64
	// keep is where the kept rest of the replaced file ends for a handle without
	// TRUNC and APPEND (its size, or less after a setstat), -1 for any other
	// handle and once the rest is decided.
	keep int64
}

func (s *streamSize) set(written, keep int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written, s.keep = written, keep
}

// reach records the end of the bytes written so far.
func (s *streamSize) reach(end int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written = max(s.written, end)
}

// kept returns where the kept rest ends, -1 for none.
func (s *streamSize) kept() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keep
}

// decide ends the choice of the kept rest and returns where it ends. That is the
// size from now on, although its bytes are still to be copied.
func (s *streamSize) decide() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	to := s.keep
	s.written, s.keep = max(s.written, to), -1
	return to
}

// settle is decide for a rest that ends at size, and reports false, and changes
// nothing, when a setstat made it shorter.
func (s *streamSize) settle(size int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keep >= 0 && s.keep != size {
		return false
	}
	s.written, s.keep = max(s.written, s.keep), -1
	return true
}

// cut records the size a setstat of the path asks for (D57). The bytes written
// so far cannot be cut and nothing is filled up, so it succeeds for the size the
// file has now and for one that only cuts the kept rest.
func (s *streamSize) cut(size int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if size == max(s.written, s.keep) {
		return true
	}
	if size < s.written || size > s.keep {
		return false
	}
	s.keep = size
	return true
}
