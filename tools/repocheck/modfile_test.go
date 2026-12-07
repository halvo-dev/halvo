package main

import (
	"strings"
	"testing"
)

// TestScopeModFileBypasses is the S4 regression test (security review of
// TASK-0012): spellings and directives that the line-based parser missed.
// AC: SPEC-0001 AC-04
func TestScopeModFileBypasses(t *testing.T) {
	tk := task{ID: "TASK-0042", NewDependencies: []string{"example.com/approved v1.0.0 (MIT)"}}
	base := "module m\n\ngo 1.27.0\n"
	cases := map[string]struct {
		mod  string
		want string
	}{
		"tab after require": {
			mod:  base + "\nrequire\t(\n\texample.com/unapproved v1.0.0\n)\n",
			want: "new dependency example.com/unapproved",
		},
		"spaces before paren": {
			mod:  base + "\nrequire   (\n\texample.com/unapproved v1.0.0\n)\n",
			want: "new dependency example.com/unapproved",
		},
		"replace to an unlisted module": {
			mod:  base + "\nrequire example.com/approved v1.0.0\n\nreplace example.com/approved => example.com/unapproved v1.0.0\n",
			want: "replacement example.com/unapproved",
		},
		"replace to a local directory": {
			mod:  base + "\nrequire example.com/approved v1.0.0\n\nreplace example.com/approved => ./vendor/approved\n",
			want: "local directory",
		},
		"unparsable file": {
			mod:  base + "\nrequire (\n\texample.com/unapproved\n",
			want: "cannot parse",
		},
	}
	for name, c := range cases {
		got := checkNewDependencies(tk, "tools/gen/toolchain.mod", base, c.mod)
		if len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), c.want) {
			t.Errorf("%s: problems = %v, want one containing %q", name, got, c.want)
		}
	}

	// Listed modules and listed replacements pass; an unchanged replace in
	// the base passes as well.
	ok := base + "\nrequire\t(\n\texample.com/approved v1.0.0\n)\n\nreplace example.com/old => example.com/approved v1.0.0\n"
	if got := checkNewDependencies(tk, "go.mod", base, ok); len(got) != 0 {
		t.Errorf("listed module and replacement: %v", got)
	}
	withReplace := base + "\nreplace example.com/x => example.com/y v1.0.0\n"
	if got := checkNewDependencies(tk, "go.mod", withReplace, withReplace); len(got) != 0 {
		t.Errorf("unchanged replace: %v", got)
	}
	if got := checkNewDependencies(tk, "go.mod", "not a mod file (", base); len(got) == 0 {
		t.Error("unparsable base file accepted")
	}
}
