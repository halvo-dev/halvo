package paneltest_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/secret"
)

const fastPrefix = "$argon2id$v=19$m=8,t=1,p=1$"

func TestFastHasherRoundTrip(t *testing.T) {
	pw := secret.New("correct horse battery staple")
	h, err := paneltest.FastHasher{}.Hash(pw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, fastPrefix) {
		t.Fatalf("hash %q, want prefix %q", h, fastPrefix)
	}
	if ok, err := (paneltest.FastHasher{}).Verify(pw, h); err != nil || !ok {
		t.Fatalf("verify own hash: %v %v", ok, err)
	}
	if ok, err := (paneltest.FastHasher{}).Verify(secret.New("wrong horse battery staple"), h); err != nil || ok {
		t.Fatalf("verify wrong password: %v %v", ok, err)
	}
	prod, err := auth.Argon2id{}.Hash(pw)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := (paneltest.FastHasher{}).Verify(pw, prod); err != nil || !ok {
		t.Fatalf("verify production hash: %v %v", ok, err)
	}
}

// The production verifier reads the parameters stored per hash (SPEC-0001
// § Limits), so it accepts a FastHasher hash. That is the intended PHC
// behavior, not a hole: the cheap parameters can only reach a database
// through FastHasher, which no production binary links (next test).
func TestProductionVerifierAcceptsStoredFastParameters(t *testing.T) {
	pw := secret.New("correct horse battery staple")
	h, err := paneltest.FastHasher{}.Hash(pw)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := (auth.Argon2id{}).Verify(pw, h); err != nil || !ok {
		t.Fatalf("auth.Argon2id verify of a FastHasher hash: %v %v", ok, err)
	}
}

// FastHasher lives in paneltest; the panel and daemon binaries must never
// depend on it.
func TestProductionBinariesDoNotLinkPaneltest(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "github.com/halvo/halvo/cmd/...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.HasPrefix(line, "github.com/halvo/halvo/internal/panel/paneltest") {
			t.Fatalf("a production binary depends on %s", line)
		}
	}
}

// A test panel hashes with FastHasher unless a test injects another hasher.
func TestNewDefaultsToFastHasher(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("fast", false)
	var h string
	if err := p.Pool.QueryRow(context.Background(), "SELECT password_hash FROM auth.users WHERE id = $1", u.ID).Scan(&h); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, fastPrefix) {
		t.Fatalf("password hash %q, want prefix %q", h, fastPrefix)
	}
	if p.Login(u) == "" {
		t.Fatal("login with the fast hash set no session")
	}
	prod := paneltest.New(t, paneltest.Options{Hasher: auth.Argon2id{}})
	u2 := prod.CreateUser("slow", false)
	if err := prod.Pool.QueryRow(context.Background(), "SELECT password_hash FROM auth.users WHERE id = $1", u2.ID).Scan(&h); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("injected Argon2id: password hash %q", h)
	}
}
