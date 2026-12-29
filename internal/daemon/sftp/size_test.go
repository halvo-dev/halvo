//go:build linux || darwin

package sftp

import "testing"

// TestStreamSize: once the size of a handle is decided, a setstat gets only
// that one, also while the bytes up to it are still being copied.
// Task: TASK-0683 AC-01
func TestStreamSize(t *testing.T) {
	accepts := func(t *testing.T, s *streamSize, want int64) {
		t.Helper()
		for _, n := range []int64{0, 3, 5, 7} {
			if s.cut(n) != (n == want) {
				t.Errorf("size %d: accepted %v", n, n != want)
			}
		}
	}
	for name, decide := range map[string]func(*streamSize) bool{
		"decide": func(s *streamSize) bool { return s.decide() == 5 },
		"settle": func(s *streamSize) bool { return !s.settle(7) && s.settle(5) },
	} {
		t.Run(name, func(t *testing.T) {
			var s streamSize
			s.set(0, 7)
			s.reach(2)
			if !s.cut(5) || s.kept() != 5 || !decide(&s) || s.kept() != -1 {
				t.Fatalf("size %d, %d", s.written, s.keep)
			}
			accepts(t, &s, 5)
			s.reach(3) // the first bytes of the copy
			accepts(t, &s, 5)
		})
	}
	var s streamSize
	s.set(-1, -1)
	accepts(t, &s, -1) // the kind of the handle is not known yet
}
