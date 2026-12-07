package secret_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/secret"
)

// leaks reports whether out contains canary in any rendering fmt can produce
// for its bytes: the text, decimal byte lists, hex byte lists and hex dumps.
func leaks(out, canary string) bool {
	b := []byte(canary)
	dec := strings.Trim(fmt.Sprintf("%d", b), "[]") // "67 65 78 ..."
	goHex := strings.Trim(fmt.Sprintf("%#v", b)[len("[]byte{"):], "}")
	forms := []string{canary, dec, goHex, fmt.Sprintf("%x", b), fmt.Sprintf("%X", b), fmt.Sprintf("% x", b)}
	for _, f := range forms {
		if strings.Contains(out, f) {
			return true
		}
	}
	return false
}

type unexportedHolder struct {
	name string
	s    secret.Secret
}

type nested struct {
	inner struct{ holder unexportedHolder }
	list  []unexportedHolder
	m     map[string]secret.Secret
	ptr   *secret.Secret
}

type exportedHolder struct {
	Name string
	S    secret.Secret
}

// TestSecretInUnexportedFields is the B1 regression test (security review
// of TASK-0012): fmt does not call formatting methods on unexported struct
// fields, so the value must not be reachable from the Secret's own fields.
func TestSecretInUnexportedFields(t *testing.T) {
	const canary = "CANARY-b1-9f3d"
	s := secret.New(canary)
	values := map[string]any{
		"anonymous unexported": struct{ s secret.Secret }{s},
		"named unexported":     unexportedHolder{"x", s},
		"pointer to holder":    &unexportedHolder{"x", s},
		"exported field":       exportedHolder{"x", s},
		"nested": nested{
			inner: struct{ holder unexportedHolder }{unexportedHolder{"x", s}},
			list:  []unexportedHolder{{"x", s}},
			m:     map[string]secret.Secret{"k": s},
			ptr:   &s,
		},
		"slice of secrets": []secret.Secret{s},
		"from bytes":       struct{ s secret.Secret }{secret.FromBytes([]byte(canary))},
	}
	verbs := []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%T"}
	for name, v := range values {
		for _, verb := range verbs {
			if out := fmt.Sprintf(verb, v); leaks(out, canary) {
				t.Errorf("%s with %s leaks: %s", name, verb, out)
			}
		}
		if out := fmt.Errorf("wrapped %+v: %w", v, errors.New("cause")).Error(); leaks(out, canary) {
			t.Errorf("%s in an error leaks: %s", name, out)
		}
		var buf bytes.Buffer
		slog.New(slog.NewTextHandler(&buf, nil)).Info("m", "v", v)
		slog.New(slog.NewJSONHandler(&buf, nil)).Info("m", "v", v)
		if leaks(buf.String(), canary) {
			t.Errorf("%s in slog leaks: %s", name, buf.String())
		}
		if b, err := json.Marshal(v); err == nil && leaks(string(b), canary) {
			t.Errorf("%s in JSON leaks: %s", name, b)
		}
	}
	if s.Reveal() != canary {
		t.Fatal("Reveal no longer returns the value")
	}
}
