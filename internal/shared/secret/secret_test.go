package secret_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/secret"
)

const value = "hunter2-correct-horse"

// AC: SPEC-0001 AC-03
func TestSecretNeverRendersItsValue(t *testing.T) {
	s := secret.New(value)
	type wrapper struct {
		Token  secret.Secret
		Ptr    *secret.Secret
		Inline secret.Secret `json:"inline"`
	}
	w := wrapper{Token: s, Ptr: &s, Inline: s}

	outputs := map[string]string{
		"String":   s.String(),
		"GoString": s.GoString(),
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%10s", "%-10v", "%T"} {
		outputs["Sprintf "+verb] = fmt.Sprintf(verb, s)
		outputs["Sprintf ptr "+verb] = fmt.Sprintf(verb, &s)
		outputs["Sprintf struct "+verb] = fmt.Sprintf(verb, w)
	}
	outputs["Sprint"] = fmt.Sprint(s, &s, w)
	outputs["Errorf"] = fmt.Errorf("login failed for %v: %w", s, errors.New("x")).Error()

	for name, out := range outputs {
		if strings.Contains(out, value) || strings.Contains(out, fmt.Sprintf("%x", value)) {
			t.Errorf("%s leaks the value: %q", name, out)
		}
	}
	for _, name := range []string{"String", "GoString", "Sprintf %v", "Sprintf %#v", "Sprintf %x", "Sprintf ptr %v"} {
		if outputs[name] != secret.Redacted {
			t.Errorf("%s = %q, want %q", name, outputs[name], secret.Redacted)
		}
	}
}

// AC: SPEC-0001 AC-03
func TestSecretInLogsAndJSON(t *testing.T) {
	s := secret.New(value)

	var buf bytes.Buffer
	for _, h := range []slog.Handler{slog.NewJSONHandler(&buf, nil), slog.NewTextHandler(&buf, nil)} {
		l := slog.New(h)
		l.Info("login", "password", s, slog.Any("token", s), slog.Group("g", "key", &s))
	}
	log.New(&buf, "", 0).Printf("token=%v %s", s, s)
	if strings.Contains(buf.String(), value) {
		t.Fatalf("log output leaks the value:\n%s", buf.String())
	}
	if got := strings.Count(buf.String(), secret.Redacted); got != 8 {
		t.Errorf("log output has %d placeholders, want 8:\n%s", got, buf.String())
	}

	data, err := json.Marshal(map[string]any{"a": s, "b": &s, "c": []secret.Secret{s}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"a":"[redacted]","b":"[redacted]","c":["[redacted]"]}`; string(data) != want {
		t.Errorf("json = %s, want %s", data, want)
	}
	text, err := s.MarshalText()
	if err != nil || string(text) != secret.Redacted {
		t.Errorf("MarshalText = %q, %v", text, err)
	}
	if v := s.LogValue(); v.String() != secret.Redacted {
		t.Errorf("LogValue = %q", v.String())
	}
}

func TestSecretExplicitRead(t *testing.T) {
	s := secret.New(value)
	if s.Reveal() != value {
		t.Fatalf("Reveal = %q", s.Reveal())
	}
	if s.Len() != len(value) || s.IsZero() {
		t.Fatalf("Len/IsZero wrong")
	}
	if !(secret.Secret{}).IsZero() {
		t.Fatal("zero value is not empty")
	}

	raw := []byte("key-bytes")
	b := secret.FromBytes(raw)
	raw[0] = 'X'
	if b.Reveal() != "key-bytes" {
		t.Fatal("FromBytes does not copy")
	}
	out := b.RevealBytes()
	out[0] = 'Y'
	if b.Reveal() != "key-bytes" {
		t.Fatal("RevealBytes does not copy")
	}

	if !s.Equal(secret.New(value)) || s.Equal(secret.New(value+"x")) || s.Equal(secret.Secret{}) {
		t.Fatal("Equal is wrong")
	}
}

func TestSecretUnmarshal(t *testing.T) {
	var req struct {
		Password secret.Secret `json:"password"`
	}
	if err := json.Unmarshal([]byte(`{"password":"`+value+`"}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.Password.Reveal() != value {
		t.Fatalf("decoded %q", req.Password.Reveal())
	}
	for _, bad := range []string{`{"password":1}`, `{"password":{}}`, `{"password":["x"]}`} {
		if err := json.Unmarshal([]byte(bad), &req); err == nil {
			t.Errorf("Unmarshal(%s): expected error", bad)
		}
	}
	var s secret.Secret
	if err := s.UnmarshalText([]byte(value)); err != nil || s.Reveal() != value {
		t.Fatalf("UnmarshalText = %q, %v", s.Reveal(), err)
	}
}
