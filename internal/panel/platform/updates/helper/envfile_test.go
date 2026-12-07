package helper

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/envfile"
)

// SPEC-0012 D42, S-07 (TASK-0114 AC-6), SPEC-0014 D52 (TASK-0135):
// update.env goes through the shared bounded parser and file checks
// (envfile.ReadFile); its refusals match ErrEnvFile and envfile.ErrInvalid.
func TestLoadConfigGrammar(t *testing.T) {
	load := func(content string) (Config, error) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "update.env")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadConfig(p, os.Getuid())
	}
	c, err := load("# root helper\n\n" + KeyBaseURL + "=\"https://releases.example.com\"\r\n" + KeyDatabase + "='halvo'\n")
	if err != nil || c.BaseURL != "https://releases.example.com" || c.Database != "halvo" {
		t.Fatalf("valid file: %+v %v", c, err)
	}
	var many strings.Builder
	for i := range envfile.MaxKeys + 1 {
		many.WriteString("K" + strings.Repeat("A", i%10) + string(rune('A'+i%26)) + string(rune('A'+i/26)) + "=1\n")
	}
	base := KeyBaseURL + "=https://r.example.com\n"
	for name, in := range map[string]string{
		"oversize":          base + "A=" + strings.Repeat("x", envfile.MaxBytes) + "\n",
		"too many keys":     many.String(),
		"duplicate":         base + base,
		"no equals":         base + "JUSTAKEY\n",
		"export prefix":     "export " + base,
		"unterminated":      base + KeyDatabase + "=\"open\n",
		"bare whitespace":   base + KeyDatabase + "=two words\n",
		"control character": base + KeyDatabase + "=x\x01y\n",
		"not utf-8":         base + KeyDatabase + "=\xff\n",
		// The shared grammar is systemd's strict subset (TASK-0131): what
		// systemd would expand or unescape is refused, not taken literally.
		"dollar":    base + KeyDatabase + "=\"$HOME\"\n",
		"expansion": base + KeyDatabase + "=${B}\n",
		"backslash": base + KeyDatabase + "=x\\y\n",
	} {
		// The size bound is the file reader's; every other refusal is
		// the parser's.
		if _, err := load(in); !errors.Is(err, ErrEnvFile) || (name != "oversize" && !errors.Is(err, envfile.ErrInvalid)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
