package restic

import (
	"crypto/sha256"
	"strings"
)

// diagnosticWriter keeps only hashes of unreadable paths. Restic 0.19.1 sends
// JSON file errors to stderr, while missing top-level sources use a text line.
// Neither diagnostic text nor repository credentials can leave this type.
type diagnosticWriter struct {
	line         []byte
	bytes, lines int
	items        map[[32]byte]struct{}
	err          error
	cancel       func()
}

func (d *diagnosticWriter) Write(p []byte) (int, error) {
	for i, b := range p {
		d.bytes++
		if d.bytes > MaxTotalBytes || len(d.line) >= MaxLineBytes && b != '\n' {
			d.err = ErrBounds
			d.cancel()
			return i, d.err
		}
		if b == '\n' {
			d.lines++
			if d.lines > MaxLines {
				d.err = ErrBounds
				d.cancel()
				return i, d.err
			}
			d.record()
			d.line = d.line[:0]
		} else {
			d.line = append(d.line, b)
		}
	}
	return len(p), nil
}
func (d *diagnosticWriter) record() {
	if len(d.line) == 0 {
		return
	}
	var event struct {
		MessageType string `json:"message_type"`
		Item        string `json:"item"`
	}
	item := ""
	if safeJSON(d.line, &event) == nil && event.MessageType == "error" {
		item = event.Item
	} else if strings.HasSuffix(string(d.line), " does not exist, skipping") || strings.HasSuffix(string(d.line), " cannot be accessed, skipping") {
		item = string(d.line)
	}
	if item != "" {
		if d.items == nil {
			d.items = make(map[[32]byte]struct{})
		}
		d.items[sha256.Sum256([]byte(item))] = struct{}{}
	}
}
