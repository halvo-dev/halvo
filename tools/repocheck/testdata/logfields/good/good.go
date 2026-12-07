// Package good holds log calls that the secrets check must accept.
package good

import (
	"context"
	"fmt"
	"log"
	"log/slog"

	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// TokenHeader is a constant, not a credential value.
const TokenHeader = "X-Halvo-Token"

type session struct{ token secret.Secret }

// Token returns the credential as a Secret.
func (s session) Token() secret.Secret { return s.token }

func Calls(logger *slog.Logger, sec secret.Secret, tokenSecret secret.Secret, n int, name string, s session) {
	slog.Info("login", "password", secret.New("x"))
	slog.Info("login", "password", sec)
	fmt.Printf("%v", tokenSecret)
	_ = slog.Any("token", &sec)
	slog.Info("tokens issued", "count", n)
	_ = fmt.Errorf("verify: %w", tokens.ErrInvalid)
	fmt.Println(TokenHeader)
	slog.Info("m", "user", name)
	slog.Info("m", slog.Any("password", sec))
	logger.Info("m", "session_token", s.Token())
	_ = fmt.Sprintf("%d", n)
	log.Printf("%s logged in", name)
	_ = slog.Attr{Key: "user", Value: slog.StringValue(name)}
}

// GoodForms are safe forms next to the review cases.
func GoodForms(tokenSecret secret.Secret, n int, name string) {
	fmt.Println(tokenSecret.Len())
	logf("%d %s", n, name)
	attrs := []any{"count", n}
	slog.Info("m", attrs...)
	slog.LogAttrs(context.Background(), slog.LevelInfo, "m", slog.Attr{Key: "password", Value: slog.AnyValue(tokenSecret)})
	slog.Info("m", []any{"user", name}...)
}

func logf(format string, args ...any) { fmt.Printf(format, args...) }

// UnmutatedSpread is spread twice into log calls and never touched otherwise.
func UnmutatedSpread(n int) {
	attrs := []any{"count", n}
	slog.Info("a", attrs...)
	slog.Warn("b", attrs...)
}
