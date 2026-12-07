package logs

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/logredact"
)

// truncatedMsgBytes bounds the message kept in a truncated record.
const truncatedMsgBytes = 4 << 10

// LineWriter writes complete JSON records of at most MaxLineBytes
// (newline included) to w: a longer record is replaced by one with its
// time, level and message (cut to 4 KiB) and "truncated": true (D34). It
// expects one record per Write, which slog.JSONHandler guarantees.
type LineWriter struct {
	mu sync.Mutex
	w  io.Writer
}

// NewLineWriter returns the bounded writer.
func NewLineWriter(w io.Writer) *LineWriter { return &LineWriter{w: w} }

// Write implements io.Writer.
func (l *LineWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(p) <= MaxLineBytes {
		return l.w.Write(p)
	}
	if _, err := l.w.Write(Truncate(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Truncate is the replacement record of an oversize record.
func Truncate(p []byte) []byte {
	var rec struct {
		Time  json.RawMessage `json:"time"`
		Level json.RawMessage `json:"level"`
		Msg   string          `json:"msg"`
	}
	_ = json.Unmarshal(p, &rec)
	msg := rec.Msg
	if len(msg) > truncatedMsgBytes {
		msg = msg[:truncatedMsgBytes]
		for !utf8.ValidString(msg) {
			msg = msg[:len(msg)-1]
		}
	}
	out := map[string]any{"msg": msg, "truncated": true}
	if len(rec.Time) > 0 && json.Valid(rec.Time) {
		out["time"] = rec.Time
	}
	if len(rec.Level) > 0 && json.Valid(rec.Level) {
		out["level"] = rec.Level
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out) // map keys sorted; Encode ends with a newline
	return buf.Bytes()
}

// NewFileHandler is the JSON handler of the daily files: records are
// redacted by r and go through the bounded LineWriter into f at level.
func NewFileHandler(f io.Writer, level slog.Leveler, r *logredact.Redactor) slog.Handler {
	return logredact.NewJSONHandler(NewLineWriter(f), level, r)
}
