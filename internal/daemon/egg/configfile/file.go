package configfile

import (
	"bytes"
	"context"
	"strings"
)

// applyFile implements the `file` parser: every line that starts with the
// key (a non-empty prefix) is replaced by the rendered value; no such line →
// the value is appended as a line. The snapshot value of a key, for
// when_current_equals, is the first matching line without its ending.
func applyFile(ctx context.Context, content []byte, edits []Edit) ([]byte, error) {
	lines := physicalLines(content)
	newline := ""
	for _, l := range lines {
		if newline = lineEnding(l); newline != "" {
			break
		}
	}
	if newline == "" {
		newline = "\n"
	}
	snapshot := func(prefix string) (string, bool) {
		for _, l := range lines {
			body := strings.TrimRight(string(l), "\r\n")
			if strings.HasPrefix(body, prefix) {
				return body, true
			}
		}
		return "", false
	}
	chosen, err := winners(ctx, edits, func(e Edit) string { return e.Key }, snapshot)
	if err != nil {
		return nil, err
	}
	for _, edit := range chosen {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if edit.Key == "" {
			return nil, fail("empty key")
		}
		// A value with a line break would inject further lines.
		if strings.ContainsAny(edit.Value, "\r\n") {
			return nil, fail("value contains a line break")
		}
		found := false
		for i, l := range lines {
			if bytes.HasPrefix(l, []byte(edit.Key)) {
				found = true
				lines[i] = []byte(edit.Value + lineEnding(l))
			}
		}
		if !found {
			if n := len(lines); n > 0 && lineEnding(lines[n-1]) == "" {
				lines[n-1] = append(append([]byte{}, lines[n-1]...), newline...)
			}
			lines = append(lines, []byte(edit.Value+newline))
		}
	}
	return bytes.Join(lines, nil), nil
}
