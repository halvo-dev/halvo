package keys

import (
	"bytes"
	"testing"

	"github.com/halvo/halvo/internal/shared/secret"
)

func TestEnvelopeBindsIdentityAndMaster(t *testing.T) {
	master := secret.FromBytes(bytes.Repeat([]byte{1}, 32))
	plain := secret.New("fixture-secret-for-envelope-test")
	sealed, err := Seal(master, "repository/id/server", plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, plain.RevealBytes()) {
		t.Fatal("plaintext in envelope")
	}
	opened, err := Open(master, "repository/id/server", sealed)
	if err != nil || opened.Reveal() != plain.Reveal() {
		t.Fatalf("roundtrip: %v", err)
	}
	if _, err := Open(master, "repository/other/server", sealed); err == nil {
		t.Fatal("identity not authenticated")
	}
	if _, err := Open(secret.FromBytes(bytes.Repeat([]byte{2}, 32)), "repository/id/server", sealed); err == nil {
		t.Fatal("master key not authenticated")
	}
	sealed[len(sealed)/2] ^= 1
	if _, err := Open(master, "repository/id/server", sealed); err == nil {
		t.Fatal("tampered envelope accepted")
	}
}
