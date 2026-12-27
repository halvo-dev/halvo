package platform

import (
	"context"
	"log/slog"
	"math"
	"regexp"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/logredact"
)

// The log tail of the diagnostics bundle (TASK-0581, S-13). It is no copy of
// the log: tail keeps the last records of the running daemon in memory, and
// only what an allowlist knows to be harmless. A log line can hold a file
// name, an address or the text of any error, so the allowlist decides per
// value, not per line:
//
//   - The message of a record that Halvo's own code wrote. These are constant
//     texts (TestLogMessagesAreConstant), apart from computedMessages. A
//     library's message is left out.
//   - Numbers, booleans, times and durations.
//   - Text only as one of logValues: a Halvo ID, a catalog error code, a word
//     from Halvo's code, or the known cause inside an error (logCauses).
//
// Everything else is written as [redacted] behind its key. The console of a
// server, the output of a child process and the names of a tenant's files are
// attributes at most, never messages, so they cannot pass.
const (
	logTailRecords = 500 // CollectDiagnostics.log_lines ≤ 500
	logTailLine    = 1024
)

const halvoCode = "github.com/halvo/halvo/"

// computedMessages are the functions whose messages are not all constant,
// with what each may write. The message about a changed certificate names the
// panel, and it does not match.
var computedMessages = map[string]*regexp.Regexp{
	halvoCode + "internal/daemon/link.(*Client).Run":           plainWords,
	halvoCode + "internal/daemon/activity.(*Recorder).logLoss": plainWords,
}

var (
	plainWords = regexp.MustCompile(`^[A-Za-z ,;]{1,200}$`)
	logKey     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	codeWord   = regexp.MustCompile(`^[A-Za-z][A-Za-z_-]{0,63}$`)
	// versionText is a version of Halvo, Docker, containerd, runc or a kernel;
	// dev is a local build of Halvo.
	versionText = regexp.MustCompile(`^(dev|v?[0-9]+(\.[0-9A-Za-z_~+-]+){0,8})$`)
)

// logValues are the attributes whose text can pass, with what decides it.
var logValues = map[string]func(string) (string, bool){
	"error":         logCause,
	"runtime_error": logCause,
	"error_code":    func(s string) (string, bool) { _, ok := apierrors.Describe(apierrors.Code(s)); return s, ok },
	"retry_in":      func(s string) (string, bool) { _, err := time.ParseDuration(s); return s, err == nil },
	"version":       matching(versionText),
	// Words of Halvo's code: which command, which step of it.
	"action": matching(codeWord),
	"phase":  matching(codeWord),
	"step":   matching(codeWord),
}

func matching(r *regexp.Regexp) func(string) (string, bool) {
	return func(s string) (string, bool) { return s, r.MatchString(s) }
}

// logCauses are the causes a log line may name. An error text can hold a path,
// a URL or a server's output around them, so only the words found here are
// written, never the text itself.
var logCauses = []string{
	"permission denied", "operation not permitted", "read-only file system", "no space left on device", "disk quota exceeded",
	"input/output error", "too many open files", "cannot allocate memory", "no such file or directory", "file exists",
	"device or resource busy", "structure needs cleaning", "connection refused", "connection reset by peer", "broken pipe",
	"network is unreachable", "no route to host", "address already in use", "no such host", "i/o timeout",
	"context deadline exceeded", "context canceled", "TLS handshake timeout", "certificate has expired",
	"certificate signed by unknown authority", "certificate is valid for", "Cannot connect to the Docker daemon",
	"No such container", "No such image", "toomanyrequests", "unauthorized", "manifest unknown", "database is locked",
	"database disk image is malformed", "incomplete envelope", "unexpected EOF",
}

func logCause(text string) (string, bool) {
	var found []string
	for _, cause := range logCauses {
		if strings.Contains(text, cause) {
			found = append(found, cause)
		}
	}
	return strings.Join(found, "; "), found != nil
}

// logTail keeps the last records of the log for the diagnostics bundle.
type logTail struct {
	mu    sync.Mutex
	lines []string // a ring once it is full
	next  int
}

func (t *logTail) add(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.lines) < logTailRecords {
		t.lines = append(t.lines, line)
		return
	}
	t.lines[t.next] = line
	t.next = (t.next + 1) % logTailRecords
}

// last returns the last n lines, oldest first.
func (t *logTail) last(n int) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	all := slices.Concat(t.lines[t.next:], t.lines[:t.next])
	return all[max(len(all)-n, 0):]
}

// builtinLog is the log of a process that set none up. It cannot be wrapped:
// slog.SetDefault would route its output back into the wrapper.
var builtinLog = slog.Default().Handler()

// followLog makes every record of the default logger pass the tail, on its
// way to where it went before; the returned function undoes it.
func (t *logTail) followLog() (undo func()) {
	previous := slog.Default()
	if previous.Handler() == builtinLog {
		return func() {}
	}
	slog.SetDefault(slog.New(tailHandler{Handler: previous.Handler(), tail: t}))
	return func() { slog.SetDefault(previous) }
}

// tailHandler hands every record on and adds its harmless part to the tail.
type tailHandler struct {
	slog.Handler
	tail *logTail
	// attrs are the attributes of With, already written; grouped is set
	// below WithGroup, where a key no longer says what a value is.
	attrs   string
	grouped bool
}

func (h tailHandler) Handle(ctx context.Context, r slog.Record) error {
	line := []byte(r.Time.UTC().Format("2006-01-02T15:04:05.000Z") + " " + r.Level.String() + " " + logMessage(r) + h.attrs)
	r.Attrs(func(a slog.Attr) bool {
		line = h.append(line, a)
		return len(line) < logTailLine
	})
	h.tail.add(strings.ToValidUTF8(string(line[:min(len(line), logTailLine)]), ""))
	return h.Handler.Handle(ctx, r)
}

func (h tailHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	line := []byte(h.attrs)
	for _, a := range attrs {
		line = h.append(line, a)
	}
	h.attrs, h.Handler = string(line), h.Handler.WithAttrs(attrs)
	return h
}

func (h tailHandler) WithGroup(name string) slog.Handler {
	h.grouped, h.Handler = true, h.Handler.WithGroup(name)
	return h
}

// append writes " key=value". A key that is no plain word is left out with its
// value: Halvo's code has none, so it would be data.
func (h tailHandler) append(line []byte, a slog.Attr) []byte {
	if !logKey.MatchString(a.Key) {
		return line
	}
	value, ok := "", false
	if !h.grouped {
		value, ok = logValue(a.Key, a.Value.Resolve())
	}
	if !ok {
		value = logredact.Redacted
	}
	return append(line, " "+a.Key+"="+value...)
}

// logMessage is the message of a record of Halvo's own code.
func logMessage(r slog.Record) string {
	if r.PC != 0 {
		frame, _ := goruntime.CallersFrames([]uintptr{r.PC}).Next()
		// A closure is named after the function it is in.
		function, _, _ := strings.Cut(frame.Function, ".func")
		allowed, computed := computedMessages[function]
		if strings.HasPrefix(function, halvoCode) && (!computed || allowed.MatchString(r.Message)) {
			return strconv.Quote(r.Message)
		}
	}
	return logredact.Redacted
}

func logValue(key string, v slog.Value) (string, bool) {
	text := ""
	switch v.Kind() {
	case slog.KindBool, slog.KindInt64, slog.KindUint64, slog.KindDuration:
		return v.String(), true
	case slog.KindFloat64:
		return v.String(), !math.IsNaN(v.Float64())
	case slog.KindTime:
		return v.Time().UTC().Format(time.RFC3339), true
	case slog.KindString:
		text = v.String()
	case slog.KindAny:
		err, ok := v.Any().(error)
		if !ok || key != "error" {
			return "", false
		}
		text = err.Error()
	default:
		return "", false
	}
	if strings.HasSuffix(key, "_id") && halvoID(text) {
		return text, true
	}
	allowed := logValues[key]
	if allowed == nil {
		return "", false
	}
	value, ok := allowed(text)
	if ok && strings.Contains(value, " ") {
		value = strconv.Quote(value)
	}
	return value, ok
}

// halvoID reports whether s is an ID that Halvo made: a known prefix and a
// UUID, nothing a user can choose.
func halvoID(s string) bool {
	prefix, _, _ := strings.Cut(s, "_")
	return ids.Valid(ids.Prefix(prefix), s)
}
