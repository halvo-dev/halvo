package network

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nft says where a script fails, and not that the kernel has no module for the
// rule there. The error names the module.
func TestNFTNamesTheMissingModule(t *testing.T) {
	script, err := Ruleset(config())
	if err != nil {
		t.Fatal(err)
	}
	line := func(part string) int {
		before, _, ok := strings.Cut(script, part)
		if !ok {
			t.Fatalf("no %q in the script", part)
		}
		return strings.Count(before, "\n") + 1
	}
	refuse := func(at int, said string) error {
		// The message of nft 1.0.9 on a kernel without nft_fib_inet.
		said = fmt.Sprintf("/dev/stdin:%d:20-33: Error: %s\n\t\tiifname \"halvo0\" fib saddr type { local, anycast, broadcast } drop\n\t\t                 ^^^^^^^^^^^^^^\n", at, said)
		path := filepath.Join(t.TempDir(), "nft")
		if err := os.WriteFile(path, []byte("#!/bin/sh\ncat >/dev/null\ncat >&2 <<'END'\n"+said+"END\nexit 1\n"), 0o700); err != nil { //nolint:gosec // a program for the test
			t.Fatal(err)
		}
		return ExecNFT{Path: path}.Apply(context.Background(), script)
	}
	const missing, module = "Could not process rule: No such file or directory", "nft_fib_inet"
	for _, tc := range []struct {
		name, said string
		at         int
		named      bool
	}{
		{"the rule with fib", missing, line(" fib saddr"), true},
		{"another rule", missing, line(" ct state"), false},
		{"another reason", "Could not process rule: Operation not permitted", line(" fib saddr"), false},
		{"no such line", missing, 1000, false},
	} {
		err := refuse(tc.at, tc.said)
		if err == nil || strings.Contains(err.Error(), module) != tc.named || !strings.Contains(err.Error(), tc.said) || strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
