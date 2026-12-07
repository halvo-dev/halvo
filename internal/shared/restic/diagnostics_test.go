package restic

import (
	"errors"
	"strings"
	"testing"
)

func TestDiagnosticCountingAndBounds(t *testing.T) {
	d := &diagnosticWriter{cancel: func() {}}
	for _, text := range []string{`{"message_type":"error","item":"/data/a","during":"scan"}` + "\n", `{"message_type":"error","item":"/data/a","during":"archival"}` + "\n", `path "/missing" does not exist, skipping` + "\n", fixturePassword + "\n"} {
		if _, e := d.Write([]byte(text)); e != nil {
			t.Fatal(e)
		}
	}
	if len(d.items) != 2 {
		t.Fatal(len(d.items))
	}
	canceled := false
	d = &diagnosticWriter{cancel: func() { canceled = true }}
	if _, e := d.Write([]byte(strings.Repeat("x", MaxLineBytes+1))); !errors.Is(e, ErrBounds) || !canceled {
		t.Fatal(e, canceled)
	}
	d = &diagnosticWriter{cancel: func() {}, bytes: MaxTotalBytes}
	if _, e := d.Write([]byte("x")); !errors.Is(e, ErrBounds) {
		t.Fatal(e)
	}
	d = &diagnosticWriter{cancel: func() {}, lines: MaxLines}
	if _, e := d.Write([]byte("\n")); !errors.Is(e, ErrBounds) {
		t.Fatal(e)
	}
}
