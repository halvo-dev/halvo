package backup

import (
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/daemon/runtime"
)

// TranslateIgnore anchors exclusions to /data so tenant patterns never hide
// /meta/.halvo/server.json. The pinned restic supports leading ! negation.
func TranslateIgnore(request []string, file []byte) ([]byte, error) {
	if len(request) > 1000 || len(file) > 64<<10 || !utf8.Valid(file) {
		return nil, runtime.Failure("backup_ignore_invalid")
	}
	lines := strings.Split(strings.ReplaceAll(string(file), "\r\n", "\n"), "\n")
	if len(lines) > 1001 {
		return nil, runtime.Failure("backup_ignore_invalid")
	}
	var out strings.Builder
	add := func(s string, index int) error {
		if len(s) > 512 || !utf8.ValidString(s) || strings.ContainsAny(s, "\x00\r\n") {
			return fmt.Errorf("ignore line %d: %w", index, runtime.Failure("backup_ignore_invalid"))
		}
		if s == "" || strings.HasPrefix(s, "#") {
			return nil
		}
		neg := ""
		if strings.HasPrefix(s, "!") {
			neg = "!"
			s = s[1:]
		}
		if s == "" {
			return runtime.Failure("backup_ignore_invalid")
		}
		for _, p := range strings.Split(s, "/") {
			if p == ".." {
				return runtime.Failure("backup_ignore_invalid")
			}
			if _, e := path.Match(p, ""); e != nil {
				return fmt.Errorf("ignore line %d: %w", index, runtime.Failure("backup_ignore_invalid"))
			}
		}
		if strings.HasPrefix(s, "/") {
			s = "/data/" + strings.TrimPrefix(s, "/")
		} else if strings.Contains(strings.TrimSuffix(s, "/"), "/") {
			s = "/data/" + s
		} else {
			s = "/data/**/" + s
		}
		// restic v0.19.1 readPatternsFromFiles uses os.Expand with a
		// special $$ -> $ mapping. Escape every dollar in this private file,
		// preserving literal tenant names without exposing credential env.
		out.WriteString(strings.ReplaceAll(neg+s, "$", "$$") + "\n")
		return nil
	}
	for i, s := range request {
		if err := add(s, i+1); err != nil {
			return nil, err
		}
	}
	for i, s := range lines {
		if err := add(s, i+1); err != nil {
			return nil, err
		}
	}
	return []byte(out.String()), nil
}
