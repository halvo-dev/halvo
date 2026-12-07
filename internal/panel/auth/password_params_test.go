package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0001 § Limits: production hashes use Argon2id with m = 19 MiB, t = 2,
// p = 1, a 16-byte salt and a 32-byte key. Test panels use a cheaper hasher
// (paneltest.FastHasher); this pins the production defaults.
func TestProductionArgon2idParameters(t *testing.T) {
	if argonMemoryKiB != 19*1024 || argonTime != 2 || argonThreads != 1 || argonSaltLen != 16 || argonKeyLen != 32 {
		t.Fatalf("production Argon2id parameters changed: m=%d t=%d p=%d salt=%d key=%d",
			argonMemoryKiB, argonTime, argonThreads, argonSaltLen, argonKeyLen)
	}
	const prefix = "$argon2id$v=19$m=19456,t=2,p=1$"
	h, err := Argon2id{}.Hash(secret.New("correct horse battery staple"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, prefix) {
		t.Fatalf("Argon2id hash %q, want prefix %q", h, prefix)
	}
	p, err := parsePHC(h)
	if err != nil || len(p.salt) != 16 || len(p.key) != 32 {
		t.Fatalf("parsed %+v, %v", p, err)
	}
	// A service without an injected hasher (production: cli.Std and
	// app.Options leave it nil) uses Argon2id, also for the dummy hash.
	s, err := NewService(nil, clock.NewManual(time.Unix(0, 0)), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.hasher.(Argon2id); !ok {
		t.Fatalf("default hasher %T, want Argon2id", s.hasher)
	}
	if !strings.HasPrefix(s.dummyHash, prefix) {
		t.Fatalf("dummy hash %q, want prefix %q", s.dummyHash, prefix)
	}
}
