package tokens

import (
	"errors"
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/datapath"
)

// SPEC-0003 AC-10: the scope enum and the per-scope perm table (D25) are
// exactly the generated contract tables, so signer, verifier and the File API
// generator cannot drift apart.
// AC: SPEC-0003 AC-10
func TestScopesAndPermsMatchTheContract(t *testing.T) {
	var want []Scope
	for _, s := range datapath.Scopes() {
		want = append(want, Scope(s))
	}
	if !slices.Equal(Scopes(), want) {
		t.Fatalf("Scopes() = %v, contract %v", Scopes(), want)
	}
	for _, s := range Scopes() {
		contract, ok := datapath.AllowedPerms(datapath.Scope(s))
		if !ok {
			t.Fatalf("scope %s unknown to the contract", s)
		}
		var cp []string
		for _, p := range contract {
			cp = append(cp, string(p))
		}
		if got := AllowedPerms(s); !slices.Equal(got, cp) && (len(got) != 0 || len(cp) != 0) {
			t.Errorf("AllowedPerms(%s) = %v, contract %v", s, got, cp)
		}
	}
	// SPEC-0014 D60 (TASK-0128): install.read is a scope without perms.
	if !ScopeInstallRead.Valid() || ScopeInstallRead != "install.read" || len(AllowedPerms(ScopeInstallRead)) != 0 {
		t.Errorf("install.read = %v %v", ScopeInstallRead.Valid(), AllowedPerms(ScopeInstallRead))
	}
	if !ScopeConsoleRead.Valid() || ScopeConsoleRead != "console.read" || len(AllowedPerms(ScopeConsoleRead)) != 0 {
		t.Errorf("console.read = %v %v", ScopeConsoleRead.Valid(), AllowedPerms(ScopeConsoleRead))
	}
	for _, removed := range []Scope{"file.upload", "file.download"} {
		if removed.Valid() {
			t.Errorf("removed scope %s is still valid", removed)
		}
	}
	// A fresh slice per call: a caller cannot widen the table.
	a := AllowedPerms(ScopeFilesWrite)
	a[0] = PermConsoleCommand
	if AllowedPerms(ScopeFilesWrite)[0] != PermFilesCreate {
		t.Fatal("AllowedPerms returns shared storage")
	}
}

// Every allowed perm round-trips through signer and verifier in its scope,
// every other perm is rejected by both (D25, S-02).
func TestPermsPerScopeSignerAndVerifier(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	v := f.dataVerifier(t, t0)
	for _, scope := range Scopes() {
		allowed := AllowedPerms(scope)
		req := f.request()
		req.Scope, req.Perms = scope, allowed
		tok, _, err := s.Sign(req, t0)
		if err != nil {
			t.Fatalf("%s: sign all allowed: %v", scope, err)
		}
		c, err := v.Verify(tok.Reveal(), scope, f.serverID)
		if err != nil || !slices.Equal(c.Perms, allowed) {
			t.Fatalf("%s: verify all allowed: %v %v", scope, c.Perms, err)
		}
		for _, p := range Perms() {
			req := f.request()
			req.Scope, req.Perms = scope, []string{p}
			_, _, err := s.Sign(req, t0)
			if slices.Contains(allowed, p) != (err == nil) {
				t.Errorf("%s + %s: sign err = %v", scope, p, err)
			}
		}
	}
	// files.read_content is allowed in files.write (D25 B1).
	req := f.request()
	req.Scope, req.Perms = ScopeFilesWrite, []string{PermFilesArchive, PermFilesReadContent}
	if _, _, err := s.Sign(req, t0); err != nil {
		t.Fatalf("files.write with files.read_content: %v", err)
	}
}

// av and gg: the boundaries 1 and 2^53 − 1 verify and come back unchanged.
func TestVersionClaimsBoundaries(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	v := f.dataVerifier(t, t0)
	for _, ver := range []uint64{1, 2, MaxVersion} {
		req := f.request()
		req.AuthVersion, req.GrantGeneration = ver, MaxVersion+1-ver
		tok, issued, err := s.Sign(req, t0)
		if err != nil {
			t.Fatal(err)
		}
		c, err := v.Verify(tok.Reveal(), ScopeConsole, f.serverID)
		if err != nil || c.AuthVersion != ver || c.GrantGeneration != MaxVersion+1-ver || c.AuthVersion != issued.AuthVersion {
			t.Fatalf("version %d: %+v %v", ver, c, err)
		}
	}
	// There is no optional mode: a token without av or gg never verifies,
	// whatever else is right (D45).
	fx, err := NegativeCases(ScopeFilesWrite)
	if err != nil {
		t.Fatal(err)
	}
	fv, err := NewDataPathVerifier(fx.NodeID, fx.Keys, at(fx.Now))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range fx.Cases {
		if c.Name == "missing-claim:av" || c.Name == "missing-claim:gg" {
			if _, err := fv.Verify(c.Token.Reveal(), ScopeFilesWrite, fx.ServerID); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrExpired) {
				t.Errorf("%s: %v", c.Name, err)
			}
		}
	}
}
