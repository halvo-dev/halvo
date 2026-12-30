package logredact_test

import (
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/logredact"
	"github.com/halvo/halvo/internal/shared/secret"
)

// BenchmarkString measures what every string of a log record costs.
func BenchmarkString(b *testing.B) {
	r := logredact.New()
	for _, v := range []string{"a-database-password", "a-smtp-password-1", "turnstile-secret-0xDEADBEEF"} {
		r.Add(secret.New(v))
	}
	for name, s := range map[string]string{
		"message": "node_01hx3y4z5a6b7c8d9e0f1g2h3j settings delivered",
		"line":    `{"time":"2026-12-28T20:10:29.643Z","level":"INFO","msg":"HTTP request","method":"GET","path":"/api/client/servers","status":200,"duration_ms":12,"request_id":"01HX3Y4Z5A6B7C8D9E0F1G2H3J","ip":"192.0.2.10"}`,
		"url":     `Get "https://panel.example.com:8443/api/application/servers?limit=100&cursor=abc": context deadline exceeded`,
		"nested":  `{"level":"WARN","msg":"Answer","body":"{\"id\":12,\"state\":\"ok\",\"items\":[{\"name\":\"a\"},{\"name\":\"b\"}]}"}`,
		"64KiB":   strings.Repeat("the quick brown fox jumps over the lazy dog, again. ", 1260),
	} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(s)))
			for b.Loop() {
				r.String(s)
			}
		})
	}
}
