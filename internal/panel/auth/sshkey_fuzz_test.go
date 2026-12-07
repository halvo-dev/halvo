package auth_test

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// FuzzSshKeyParse is SPEC-0009 AC-12 (SSH key, TASK-0151; S-07):
// ParseSSHKey never panics, refuses with ssh_key_invalid and one reason of
// the closed set (never the input), and accepts only a single line of at
// most 16 KiB without options whose key is of a D21 type; an accepted
// key's fingerprint is the independently computed SHA-256 of its blob,
// the blob re-parses through the wire form to the same key, and its
// canonical line (type and base64, no comment) re-parses to itself.
//
// Direct run: go test ./internal/panel/auth -run '^$' -fuzz '^FuzzSshKeyParse$' -fuzztime=30s
// AC: SPEC-0009 AC-12
func FuzzSshKeyParse(f *testing.F) {
	for typ, k := range sshTestKeys(f) {
		line := keyLine(typ, k.Blob, "me@example.test")
		f.Add(line)
		f.Add(keyLine(typ, k.Blob, ""))
		f.Add("restrict " + line)
		f.Add(", " + line)
		f.Add(",,, " + line)
		f.Add(",\t" + line)
		f.Add(line[:len(line)/2])
		f.Add(strings.Replace(line, typ, "ssh-rsa", 1))
	}
	f.Add(keyLine("ssh-rsa", rsaBlob(2047), ""))
	f.Add(keyLine("ssh-rsa", rsaBlob(16385), ""))
	f.Add(keyLine("ssh-dss", dsaBlob(), ""))
	f.Add("")
	f.Add("ssh-ed25519 \n")
	f.Add(strings.Repeat("A", auth.MaxSSHKeyLineBytes+1))
	f.Fuzz(func(t *testing.T, in string) {
		p, err := auth.ParseSSHKey(in)
		if err != nil {
			var pe *problem.Error
			if !errors.As(err, &pe) || pe.Code != apierrors.SshKeyInvalid || !slices.Contains(sshReasons, pe.Detail) {
				t.Fatalf("refusal %v of %q is not a fixed ssh_key_invalid reason", err, in)
			}
			if p.Type != "" || p.Blob != nil || p.Fingerprint != "" {
				t.Fatal("a refusal carries a key")
			}
			return
		}
		if len(in) > auth.MaxSSHKeyLineBytes || strings.ContainsAny(in, "\r\n\x00") {
			t.Fatalf("accepted an unbounded or multi-line input of %d bytes", len(in))
		}
		if !slices.Contains(auth.SSHKeyTypes(), p.Type) {
			t.Fatalf("accepted type %q", p.Type)
		}
		// No options: the first field is the declared type.
		if fields := strings.Fields(in); len(fields) < 2 || fields[0] != p.Type {
			t.Fatalf("accepted %q with type %q", in, p.Type)
		}
		sum := sha256.Sum256(p.Blob)
		if p.Fingerprint != "SHA256:"+base64.RawStdEncoding.EncodeToString(sum[:]) || !fingerprintPattern.MatchString(p.Fingerprint) {
			t.Fatalf("fingerprint %q of %q", p.Fingerprint, in)
		}
		wire, err := auth.ParseSSHKeyWire(p.Type, p.Blob)
		if err != nil || wire.Fingerprint != p.Fingerprint || wire.Type != p.Type {
			t.Fatalf("wire re-parse of %q: %+v %v", in, wire, err)
		}
		again, err := auth.ParseSSHKey(keyLine(p.Type, p.Blob, ""))
		if err != nil || again.Fingerprint != p.Fingerprint || string(again.Blob) != string(p.Blob) {
			t.Fatalf("canonical re-parse of %q: %+v %v", in, again, err)
		}
	})
}
