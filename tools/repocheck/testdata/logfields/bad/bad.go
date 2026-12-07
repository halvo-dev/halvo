// Package bad holds log calls that the secrets check must reject. Every
// line marked "want" must produce exactly one problem.
package bad

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"os"

	"github.com/halvo/halvo/internal/shared/secret"
)

type request struct {
	Token string
	User  string
}

type config struct{ PrivateKey []byte }

type user struct{ token string }

func (u user) Token() string { return u.token }

func Calls(ctx context.Context, logger *slog.Logger, pw, tok, k, c, s, x, password, token string, req request, cfg config, passwdBytes []byte, u user, privateKey []byte, key, value string) {
	slog.Info("login", "password", pw)                      // want
	slog.Info("x", "user", req.User, "Token", tok)          // want
	logger.Warn("x", "private_key", k)                      // want
	_ = slog.String("session_cookie", c)                    // want
	_ = slog.Any("secret", s)                               // want
	fmt.Printf("%s", password)                              // want
	_ = fmt.Errorf("bad %v", req.Token)                     // want
	log.Printf("%s", cfg.PrivateKey)                        // want
	_ = fmt.Sprint(string(passwdBytes))                     // want
	_ = slog.Attr{Key: "token", Value: slog.StringValue(x)} // want
	_ = logger.With("cookie", c)                            // want
	_ = slog.Group("g", "password", pw)                     // want
	fmt.Println(u.Token())                                  // want
	log.New(os.Stderr, "", 0).Println(privateKey)           // want
	slog.InfoContext(ctx, "m", "apiToken", tok)             // want
	slog.Info("m", key, value, "token", tok)                // want
	logger.Log(ctx, slog.LevelInfo, "m", "PASSWD", pw)      // want
	_, _ = fmt.Fprintf(os.Stdout, "%s", token)              // want
	slog.Info("m", slog.String("x", req.Token))             // want
}

// ReviewForms holds the call forms from the TASK-0012 security review (S3)
// that the first version of the check let through.
func ReviewForms(ctx context.Context, password string, sec secret.Secret, xs []any) {
	slog.Info("binary", "detail", "pwd="+password) // want
	attrs := []any{"password", password}           // want
	slog.Info("variadic", attrs...)
	emit := slog.Info // want
	emit("alias", "password", password)
	slog.LogAttrs(ctx, slog.LevelInfo, "unkeyed", slog.Attr{"password", slog.StringValue(password)}) // want
	_ = fmt.Sprintf("%s", password+"")                                                               // want
	slog.Info("spread", xs...)                                                                       // want
	logf("%s", password)                                                                             // want
	fmt.Println(sec.Reveal())                                                                        // want
	info := (*slog.Logger).Info                                                                      // want
	_ = info
	more := []any{"user", "x"}
	more = append(more, "token", password)
	slog.Info("appended", more...)                                  // want
	_ = slog.Attr{Key: "detail", Value: slog.StringValue(password)} // want
}

// logf is a log wrapper: its call sites are checked like fmt.Printf.
func logf(format string, args ...any) { fmt.Printf(format, args...) }

// MutatedSpreads are spread slices whose initializer is not what gets
// logged (TASK-0012 security re-review, S3 follow-up).
func MutatedSpreads(raw, password string) {
	viaCopy := []any{"user", "ok"}
	copy(viaCopy, []any{"password", raw})
	slog.Info("copy", viaCopy...) // want

	viaIndex := []any{"user", "ok"}
	viaIndex[1] = password
	slog.Info("index", viaIndex...) // want

	viaAppend := []any{"user", "ok"}
	_ = append(viaAppend[:0], "password", raw)
	slog.Info("append", viaAppend...) // want

	viaAlias := []any{"user", "ok"}
	alias := viaAlias
	alias[1] = password
	slog.Info("alias", viaAlias...) // want

	viaCall := []any{"user", "ok"}
	mutate(viaCall, password)
	slog.Info("call", viaCall...) // want

	viaClosure := []any{"user", "ok"}
	func() { viaClosure[1] = password }()
	slog.Info("closure", viaClosure...) // want
}

func mutate(xs []any, v string) { xs[1] = v }
