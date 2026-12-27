package platform

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"path/filepath"
	"reflect"
	"regexp"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/logredact"
	"github.com/halvo/halvo/internal/shared/secret"
)

func followedLog(t *testing.T) (*slog.Logger, *logTail) {
	t.Helper()
	tail := &logTail{}
	return slog.New(tailHandler{Handler: slog.NewTextHandler(io.Discard, nil), tail: tail}), tail
}

// Only the constant message, numbers and the text an allowlist knows pass;
// a planted secret does not, wherever it is in the line.
//
// Task: TASK-0581 AC-02
func TestLogTailDropsPlantedSecrets(t *testing.T) {
	const planted = "hunter2-planted"
	log, tail := followedLog(t)
	server, command := ids.New(ids.Server), ids.New(ids.Command)

	log.Error("backup failed", "server_id", server, "error", "open /srv/"+planted+": permission denied", "error_code", "storage_failed")
	log.Info("typed error", "error", fmt.Errorf("dial %s: %w", planted, context.DeadlineExceeded))
	log.Info("unknown error", "error", errors.New(planted))
	log.Info("numbers", "count", 3, "ok", true, "took", 2*time.Second, "at", time.Unix(0, 0), "ratio", 0.5, "nan", math.NaN())
	log.Info("text", "path", planted, "client_ip", "192.0.2.7", "server_id", planted, "error_code", planted, "action", planted+"1", "name", server)
	log.Info("console output of a server", "line", planted, "password", secret.New(planted), "env", map[string]string{"A": planted}, "stringer", stringerValue(planted))
	log.With("command_id", command, "token", planted).Info("with")
	log.With(planted, 1, "a key with spaces "+planted, 2).Info("keys")
	log.WithGroup(planted).Info("group", "count", 7)
	log.Info("nested", slog.Group("group", "path", planted))
	log.Info("valuer", "error", hidden(planted))
	// A message that is not Halvo's: another package, or a computed one.
	foreign := slog.NewRecord(time.Now(), slog.LevelInfo, planted, 0)
	_ = log.Handler().Handle(t.Context(), foreign)

	var got []string
	for _, line := range tail.last(100) {
		at, rest, _ := strings.Cut(line, " ")
		if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
			t.Error(line, err)
		}
		got = append(got, rest)
	}
	want := []string{
		`ERROR "backup failed" server_id=` + server + ` error="permission denied" error_code=storage_failed`,
		`INFO "typed error" error="context deadline exceeded"`,
		`INFO "unknown error" error=[redacted]`,
		`INFO "numbers" count=3 ok=true took=2s at=1970-01-01T00:00:00Z ratio=0.5 nan=[redacted]`,
		`INFO "text" path=[redacted] client_ip=[redacted] server_id=[redacted] error_code=[redacted] action=[redacted] name=[redacted]`,
		`INFO "console output of a server" line=[redacted] password=[redacted] env=[redacted] stringer=[redacted]`,
		`INFO "with" command_id=` + command + ` token=[redacted]`,
		`INFO "keys"`,
		`INFO "group" count=[redacted]`,
		`INFO "nested" group=[redacted]`,
		`INFO "valuer" error=[redacted]`,
		`INFO [redacted]`,
	}
	for i := range max(len(got), len(want)) {
		if i >= len(got) || i >= len(want) || got[i] != want[i] {
			t.Fatalf("line %d:\n got %q\nwant %q", i, got[min(i, len(got)-1)], want[min(i, len(want)-1)])
		}
	}
	if strings.Contains(strings.Join(got, "\n"), planted) {
		t.Fatal("a planted secret is in the tail")
	}
}

type stringerValue string

func (n stringerValue) String() string { return string(n) }

type hidden string

func (h hidden) LogValue() slog.Value { return slog.StringValue(string(h)) }

// Task: TASK-0581 AC-02
func TestLogTailIsBounded(t *testing.T) {
	log, tail := followedLog(t)
	if got := tail.last(5); len(got) != 0 {
		t.Fatal(got)
	}
	for i := range logTailRecords + 7 {
		log.Info("entry", "n", i)
	}
	got := tail.last(3)
	if len(got) != 3 || !strings.HasSuffix(got[0], " n=504") || !strings.HasSuffix(got[2], " n=506") {
		t.Fatal(got)
	}
	if got = tail.last(10 * logTailRecords); len(got) != logTailRecords || !strings.HasSuffix(got[0], " n=7") {
		t.Fatal(len(got), got[0])
	}
	log.Info(strings.Repeat("long ", 1000), "n", 1)
	if got = tail.last(1); len(got[0]) != logTailLine {
		t.Fatal(len(got[0]))
	}
	// A cut never leaves half a character: the panel takes only UTF-8.
	for _, prefix := range []string{"", "a"} {
		log.Info(prefix + strings.Repeat("ü", logTailLine))
		if got = tail.last(1); !utf8.ValidString(got[0]) || len(got[0]) < logTailLine-1 {
			t.Errorf("%d bytes, valid %t", len(got[0]), utf8.ValidString(got[0]))
		}
	}
}

// A message is shown only when Halvo's own code logged it: a library may put
// anything into its messages. A function of Halvo that computes its message
// shows it only in the listed form.
//
// Task: TASK-0581 AC-02
func TestLogTailDropsForeignMessages(t *testing.T) {
	const self = halvoCode + "internal/daemon/platform.TestLogTailDropsForeignMessages"
	var here [1]uintptr
	goruntime.Callers(1, here[:])
	library := reflect.ValueOf(strings.Repeat).Pointer() + 1
	computedMessages[self] = regexp.MustCompile(`^[0-9]+ lost$`)
	defer delete(computedMessages, self)
	for _, c := range []struct {
		pc            uintptr
		message, want string
	}{
		{here[0], "5 lost", `"5 lost"`},
		{here[0], "planted lost", logredact.Redacted},
		{library, "5 lost", logredact.Redacted},
		{0, "5 lost", logredact.Redacted},
	} {
		tail := &logTail{}
		record := slog.NewRecord(time.Now(), slog.LevelInfo, c.message, c.pc)
		if err := (tailHandler{Handler: slog.DiscardHandler, tail: tail}).Handle(t.Context(), record); err != nil {
			t.Fatal(err)
		}
		if got := tail.last(1); !strings.HasSuffix(got[0], " INFO "+c.want) {
			t.Errorf("%q becomes %q, want %s", c.message, got[0], c.want)
		}
	}
}

// The tail sees the records of loggers taken from the default one, and the
// log itself stays what it was. A process without a log of its own keeps
// slog's: wrapping that one would never return.
//
// Task: TASK-0581 AC-02
func TestLogTailFollowsTheDefaultLogger(t *testing.T) {
	before := slog.Default()
	defer slog.SetDefault(before)
	if before.Handler() == builtinLog {
		(&logTail{}).followLog()()
		if slog.Default() != before {
			t.Fatal("slog's own log was replaced")
		}
	}
	var out strings.Builder
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelWarn})))
	mine := slog.Default()
	tail := &logTail{}
	undo := tail.followLog()
	slog.Info("below the level")
	slog.Default().With("path", "/a").Warn("kept", "file", "b")
	undo()
	if got := tail.last(10); len(got) != 1 || !strings.HasSuffix(got[0], `WARN "kept" path=[redacted] file=[redacted]`) {
		t.Fatal(got)
	}
	if !strings.Contains(out.String(), "msg=kept path=/a file=b") || slog.Default() != mine {
		t.Fatal(out.String())
	}
}

// The log tail shows the message of every record that Halvo's code writes. So
// each message and each key in the code that runs in halvod has to be a
// constant; the functions that compute a message are in computedMessages.
//
// Task: TASK-0581 AC-02
func TestLogMessagesAreConstant(t *testing.T) {
	const root = "../../.."
	computed := map[string]bool{}
	calls := 0
	for _, dir := range []string{"internal/daemon", "internal/shared", "cmd/halvod"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			files := token.NewFileSet()
			file, err := parser.ParseFile(files, path, nil, 0)
			if err != nil {
				return err
			}
			pkg, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				name := halvoCode + filepath.ToSlash(pkg) + "." + functionName(decl)
				ast.Inspect(decl, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					message, keys, ok := logCall(call)
					if !ok {
						return true
					}
					calls++
					if message != nil && !constantText(message) {
						computed[name] = true
					}
					for _, key := range keys {
						if !constantText(key) {
							t.Errorf("%s: the key of a log attribute is no constant", files.Position(key.Pos()))
						}
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls < 200 {
		t.Fatal("found only", calls, "log calls")
	}
	if got, want := slices.Sorted(maps.Keys(computed)), slices.Sorted(maps.Keys(computedMessages)); !slices.Equal(got, want) {
		t.Fatalf("functions with a computed log message:\n got %q\nwant %q", got, want)
	}
}

// functionName is the name of a declared function as the runtime writes it.
func functionName(d ast.Decl) string {
	f, ok := d.(*ast.FuncDecl)
	if !ok {
		return ""
	}
	if f.Recv == nil {
		return f.Name.Name
	}
	switch r := f.Recv.List[0].Type.(type) {
	case *ast.StarExpr:
		if id, ok := r.X.(*ast.Ident); ok {
			return "(*" + id.Name + ")." + f.Name.Name
		}
	case *ast.Ident:
		return r.Name + "." + f.Name.Name
	}
	return "?." + f.Name.Name
}

// logCall returns the message and the keys of a call to a slog logger. It goes
// by the names of the methods.
func logCall(call *ast.CallExpr) (message ast.Expr, keys []ast.Expr, ok bool) {
	f, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, nil, false
	}
	if x, ok := f.X.(*ast.Ident); ok && (x.Name == "http" || x.Name == "t") {
		return nil, nil, false // http.Error, testing.T.Error
	}
	first := 0
	switch f.Sel.Name {
	case "Debug", "Info", "Warn", "Error":
	case "DebugContext", "InfoContext", "WarnContext", "ErrorContext":
		first = 1
	case "Log", "LogAttrs":
		first = 2
	case "With":
		if len(call.Args) < 2 {
			return nil, nil, false
		}
		first = -1
	default:
		return nil, nil, false
	}
	if len(call.Args) <= first {
		return nil, nil, false // err.Error()
	}
	if x, ok := call.Args[0].(*ast.Ident); ok && x.Name == "ctx" && first < 1 {
		return nil, nil, false // Docker's Info(ctx, …)
	}
	if first >= 0 {
		message = call.Args[first]
	}
	for i := first + 1; i < len(call.Args); i++ {
		if attr, ok := call.Args[i].(*ast.CallExpr); ok {
			keys = append(keys, attr.Args[0]) // slog.String(key, …)
			continue
		}
		keys = append(keys, call.Args[i])
		i++
	}
	return message, keys, true
}

func constantText(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.BasicLit:
		_, err := strconv.Unquote(e.Value)
		return e.Kind == token.STRING && err == nil
	case *ast.BinaryExpr:
		return constantText(e.X) && constantText(e.Y)
	}
	return false
}
