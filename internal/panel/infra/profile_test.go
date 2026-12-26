package infra

import (
	"strings"
	"testing"
)

// Task: TASK-0536 AC-01
func TestCanonicalSftpAlias(t *testing.T) {
	label := strings.Repeat("a", 63)
	for alias, want := range map[string]string{
		"sftp.example.test": "sftp.example.test", "SFTP-1": "SFTP-1", "sftp.example.test.": "sftp.example.test.",
		"192.0.2.7": "192.0.2.7", "2001:DB8:0::7": "2001:db8::7", "1.example.test": "1.example.test",
		label + "." + label + "." + label + "." + label[:61]: label + "." + label + "." + label + "." + label[:61],
	} {
		if got, ok := canonicalAlias(alias); !ok || got != want {
			t.Errorf("%q: %q %v, want %q", alias, got, ok, want)
		}
	}
	for _, alias := range []string{"", ".", " ", "a b", "sftp.example.test:2022", "[2001:db8::7]", "fe80::1%eth0", "https://example.test", "example..test",
		"-a.test", "a-.test", "a_b.test", "192.0.2", "192.0.2.256", "sftp@example.test", "a\n", "sftp.exämple.test", label + "a", strings.Repeat("a.", 127)} {
		if got, ok := canonicalAlias(alias); ok {
			t.Errorf("%q accepted as %q", alias, got)
		}
	}
}
