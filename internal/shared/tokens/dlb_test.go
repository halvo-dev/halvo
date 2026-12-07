package tokens

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0014 AC-02 (TASK-0129): the denylist-bypass claim dlb (D36, D66).

// handClaims is a data-path claim set for scope that only the panel key of
// f has to sign; tests change single members to prove one binding at a time.
func (f fixture) handClaims(scope Scope, iat time.Time) map[string]any {
	i := iat.Unix()
	return map[string]any{
		"iss": PanelIssuer, "aud": f.nodeID, "sub": f.userID, "srv": f.serverID,
		"scope": string(scope), "perms": AllowedPerms(scope), "av": 1, "gg": 1,
		"iat": i, "nbf": i, "exp": i + int64(DataPathLifetime/time.Second), "jti": newJTI(),
	}
}

func (f fixture) handSign(t testing.TB, c map[string]any) string {
	t.Helper()
	key, err := privateKey(f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	return compact(mustJSON(map[string]any{"alg": algEdDSA, "typ": TypeDataPath, "kid": f.kid}), mustJSON(c), key)
}

func (f fixture) bypassRequest(scope Scope) DataPathRequest {
	req := f.request()
	req.Scope, req.Perms, req.DenylistBypass = scope, AllowedPerms(scope), true
	return req
}

func TestDenylistBypassAllowedScopes(t *testing.T) {
	for _, s := range Scopes() {
		want := s == ScopeFilesRead || s == ScopeFilesWrite
		if got := DenylistBypassAllowed(s); got != want {
			t.Errorf("DenylistBypassAllowed(%s) = %v, want %v", s, got, want)
		}
	}
	for _, s := range []Scope{"", "files", "files.*", "file.download", "FILES.READ"} {
		if DenylistBypassAllowed(s) {
			t.Errorf("DenylistBypassAllowed(%q) = true", s)
		}
	}
}

// The claim is absent by default: a token without it has exactly the claim
// names it had before dlb existed and verifies with DenylistBypass false.
func TestDenylistBypassAbsentByDefault(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	old := []string{"aud", "av", "exp", "gg", "iat", "iss", "jti", "nbf", "perms", "scope", "srv", "sub"}
	for _, scope := range Scopes() {
		req := f.request()
		req.Scope, req.Perms = scope, AllowedPerms(scope)
		tok, issued, err := s.Sign(req, t0)
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		raw := tok.Reveal()
		if got := keys(decodeSegment(t, raw, 1)); !reflect.DeepEqual(got, old) {
			t.Errorf("%s: claim names = %v, want %v", scope, got, old)
		}
		if issued.DenylistBypass {
			t.Errorf("%s: issued DenylistBypass without a request", scope)
		}
		got, err := f.dataVerifier(t, t0).Verify(raw, scope, f.serverID)
		if err != nil || got.DenylistBypass {
			t.Errorf("%s: verify = %+v, %v", scope, got, err)
		}
		// A token in the pre-dlb wire form (hand-built, no dlb member) still
		// verifies unchanged.
		hand, err := f.dataVerifier(t, t0).Verify(f.handSign(t, f.handClaims(scope, t0)), scope, f.serverID)
		if err != nil || hand.DenylistBypass {
			t.Errorf("%s: pre-dlb token = %+v, %v", scope, hand, err)
		}
	}
}

// dlb: true is signed on files.read and files.write and verified there.
func TestDenylistBypassSignedAndVerified(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []Scope{ScopeFilesRead, ScopeFilesWrite} {
		tok, issued, err := s.Sign(f.bypassRequest(scope), t0)
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		raw := tok.Reveal()
		cl := decodeSegment(t, raw, 1)
		if cl["dlb"] != true {
			t.Fatalf("%s: dlb = %#v, want true", scope, cl["dlb"])
		}
		if !issued.DenylistBypass {
			t.Fatalf("%s: issued claims lack DenylistBypass", scope)
		}
		got, err := f.dataVerifier(t, t0).Verify(raw, scope, f.serverID)
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		if !reflect.DeepEqual(got, issued) {
			t.Fatalf("%s: verified %+v != issued %+v", scope, got, issued)
		}
	}
}

// The signer refuses dlb on every scope but files.read and files.write.
func TestDenylistBypassRefusedAtSign(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range Scopes() {
		if DenylistBypassAllowed(scope) {
			continue
		}
		tok, c, err := s.Sign(f.bypassRequest(scope), t0)
		if err == nil || !strings.Contains(err.Error(), "DenylistBypass") {
			t.Errorf("%s: signed a dlb token (err = %v)", scope, err)
		}
		if tok.Len() != 0 || !reflect.DeepEqual(c, DataPathClaims{}) {
			t.Errorf("%s: returned a token or claims on refusal", scope)
		}
	}
}

// The verifier refuses dlb on every other scope, even validly signed by the
// panel key, and reports it as invalid, never as merely expired.
func TestDenylistBypassRefusedAtVerify(t *testing.T) {
	f := newFixture(t)
	v := f.dataVerifier(t, t0)
	for _, scope := range Scopes() {
		if DenylistBypassAllowed(scope) {
			continue
		}
		c := f.handClaims(scope, t0)
		if _, err := v.Verify(f.handSign(t, c), scope, f.serverID); err != nil {
			t.Fatalf("%s: control rejected: %v", scope, err)
		}
		c["dlb"] = true
		if _, err := v.Verify(f.handSign(t, c), scope, f.serverID); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: dlb accepted (err = %v)", scope, err)
		}
		old := f.handClaims(scope, t0.Add(-2*time.Hour))
		old["dlb"] = true
		_, err := v.Verify(f.handSign(t, old), scope, f.serverID)
		if !errors.Is(err, ErrInvalid) || errors.Is(err, ErrExpired) {
			t.Errorf("%s: expired dlb token: err = %v, want invalid and not expired", scope, err)
		}
	}
}

// dlb is only the literal true; every other encoding is rejected on the
// scopes where true is accepted, and the member is covered by the signature.
func TestDenylistBypassWireForm(t *testing.T) {
	f := newFixture(t)
	v := f.dataVerifier(t, t0)
	key, err := privateKey(f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	header := mustJSON(map[string]any{"alg": algEdDSA, "typ": TypeDataPath, "kid": f.kid})
	for _, scope := range []Scope{ScopeFilesRead, ScopeFilesWrite} {
		for name, value := range map[string]any{
			"false": false, "null": nil, "string": "true", "number": 1, "zero": 0,
			"array": []bool{true}, "object": map[string]bool{"dlb": true}, "empty-string": "",
		} {
			c := f.handClaims(scope, t0)
			c["dlb"] = value
			if _, err := v.Verify(f.handSign(t, c), scope, f.serverID); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: dlb %s accepted (err = %v)", scope, name, err)
			}
		}
		base := f.handClaims(scope, t0)
		body := string(mustJSON(base))
		for name, payload := range map[string]string{
			"duplicate":       body[:len(body)-1] + `,"dlb":true,"dlb":true}`,
			"duplicate-false": body[:len(body)-1] + `,"dlb":true,"dlb":false}`,
			"case-variant":    body[:len(body)-1] + `,"DLB":true}`,
			"case-variant-2":  body[:len(body)-1] + `,"Dlb":true}`,
			"padded-name":     body[:len(body)-1] + `,"dlb ":true}`,
			// The duplicate check runs on the decoded name, so an escaped
			// spelling of dlb next to a plain one is still a duplicate.
			"escaped-duplicate":       body[:len(body)-1] + `,"\u0064lb":true,"dlb":true}`,
			"escaped-duplicate-false": body[:len(body)-1] + `,"dlb":true,"\u0064lb":false}`,
		} {
			if _, err := v.Verify(compact(header, []byte(payload), key), scope, f.serverID); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: %s accepted (err = %v)", scope, name, err)
			}
		}

		// A lone escaped spelling decodes to dlb in both decoders and is the
		// same claim: accepted, with the bypass set.
		escaped := body[:len(body)-1] + `,"\u0064lb":true}`
		got, err := v.Verify(compact(header, []byte(escaped), key), scope, f.serverID)
		if err != nil || !got.DenylistBypass {
			t.Errorf("%s: escaped dlb name: claims = %+v, err = %v, want accepted with dlb", scope, got, err)
		}

		// Signed: adding dlb to a token or removing it, without re-signing,
		// breaks the signature.
		plain := f.handSign(t, base)
		parts := strings.Split(plain, ".")
		added := parts[0] + "." + rawSegment(mustJSON(withKV(base, "dlb", true))) + "." + parts[2]
		if _, err := v.Verify(added, scope, f.serverID); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: unsigned dlb accepted (err = %v)", scope, err)
		}
		bypass := withKV(base, "dlb", true)
		signed := strings.Split(f.handSign(t, bypass), ".")
		stripped := signed[0] + "." + rawSegment(mustJSON(base)) + "." + signed[2]
		if _, err := v.Verify(stripped, scope, f.serverID); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: dlb-stripped token accepted (err = %v)", scope, err)
		}
	}
}

// The strict pre-check itself refuses an escaped duplicate of dlb, so the
// pair never reaches encoding/json (where the last member would win), and
// accepts a lone escaped spelling as dlb.
func TestDenylistBypassStrictEscapedName(t *testing.T) {
	f := newFixture(t)
	body := string(mustJSON(f.handClaims(ScopeFilesRead, t0)))
	for name, payload := range map[string]string{
		"escaped-first":  body[:len(body)-1] + `,"\u0064lb":true,"dlb":true}`,
		"escaped-second": body[:len(body)-1] + `,"dlb":true,"\u0064lb":false}`,
		"both-escaped":   body[:len(body)-1] + `,"\u0064lb":true,"\u0064\u006c\u0062":true}`,
	} {
		_, err := decodeStrict("claims", []byte(payload), dataPathClaims, dataPathOptionalClaims)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), `duplicate member "dlb"`) {
			t.Errorf("%s: err = %v, want duplicate member \"dlb\"", name, err)
		}
	}
	obj, err := decodeStrict("claims", []byte(body[:len(body)-1]+`,"\u0064lb":true}`), dataPathClaims, dataPathOptionalClaims)
	if err != nil || obj["dlb"] != true {
		t.Errorf("lone escaped dlb: obj[dlb] = %v, err = %v, want true", obj["dlb"], err)
	}
}

// A dlb token stays bound to aud, srv, scope, exp and the key like every
// other data-path token.
func TestDenylistBypassBindings(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	other := newFixture(t)
	otherSigner, err := NewDataPathSigner(f.kid, other.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []Scope{ScopeFilesRead, ScopeFilesWrite} {
		tok, _, err := s.Sign(f.bypassRequest(scope), t0)
		if err != nil {
			t.Fatal(err)
		}
		raw := tok.Reveal()
		otherNode, err := NewDataPathVerifier(ids.New(ids.Node), KeySet{f.kid: f.panelPub}, at(t0))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := otherNode.Verify(raw, scope, f.serverID); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: aud: accepted on another node (err = %v)", scope, err)
		}
		if _, err := f.dataVerifier(t, t0).Verify(raw, scope, ids.New(ids.Server)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: srv: accepted for another server (err = %v)", scope, err)
		}
		for _, endpoint := range Scopes() {
			if endpoint == scope {
				continue
			}
			if _, err := f.dataVerifier(t, t0).Verify(raw, endpoint, f.serverID); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: scope: accepted by the %s endpoint (err = %v)", scope, endpoint, err)
			}
		}
		_, err = f.dataVerifier(t, t0.Add(DataPathLifetime+DataPathLeeway)).Verify(raw, scope, f.serverID)
		if !errors.Is(err, ErrExpired) {
			t.Errorf("%s: exp: err = %v, want expired", scope, err)
		}
		forged, _, err := otherSigner.Sign(f.bypassRequest(scope), t0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.dataVerifier(t, t0).Verify(forged.Reveal(), scope, f.serverID); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: key: a dlb token of another key accepted (err = %v)", scope, err)
		}
	}
}

// Download tokens stay single use with dlb (SPEC-0003 D49, D51; SPEC-0014
// D34): a second use of the same jti is refused, the store is unchanged.
func TestDenylistBypassSingleUse(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewMemorySingleUseStore(8, at(t0))
	if err != nil {
		t.Fatal(err)
	}
	v := f.dataVerifier(t, t0)
	for _, bypass := range []bool{true, false} {
		req := f.bypassRequest(ScopeFilesRead)
		req.DenylistBypass = bypass
		req.Lifetime = 60 * time.Second
		tok, _, err := s.Sign(req, t0)
		if err != nil {
			t.Fatal(err)
		}
		c, err := v.VerifySingleUse(context.Background(), tok.Reveal(), ScopeFilesRead, f.serverID, 60*time.Second, store)
		if err != nil || c.DenylistBypass != bypass {
			t.Fatalf("dlb=%v: first use = %+v, %v", bypass, c, err)
		}
		_, err = v.VerifySingleUse(context.Background(), tok.Reveal(), ScopeFilesRead, f.serverID, 60*time.Second, store)
		if !errors.Is(err, ErrReplay) || !errors.Is(err, ErrInvalid) {
			t.Fatalf("dlb=%v: second use: err = %v, want replay", bypass, err)
		}
	}
	if store.Len() != 2 {
		t.Fatalf("store holds %d jti, want 2", store.Len())
	}
}

// install.read (TASK-0128) carries no permissions and no dlb, and only an
// install.read token opens an install.read endpoint (SPEC-0014 D60).
func TestInstallReadScopeAlone(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	if p := AllowedPerms(ScopeInstallRead); len(p) != 0 {
		t.Fatalf("install.read perms = %v", p)
	}
	for _, p := range Perms() {
		req := f.request()
		req.Scope, req.Perms = ScopeInstallRead, []string{p}
		if _, _, err := s.Sign(req, t0); err == nil {
			t.Errorf("signed install.read with %s", p)
		}
	}
	v := f.dataVerifier(t, t0)
	for _, scope := range Scopes() {
		req := f.request()
		req.Scope, req.Perms = scope, AllowedPerms(scope)
		req.DenylistBypass = DenylistBypassAllowed(scope)
		tok, _, err := s.Sign(req, t0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = v.Verify(tok.Reveal(), ScopeInstallRead, f.serverID)
		if (err == nil) != (scope == ScopeInstallRead) {
			t.Errorf("%s token at the install.read endpoint: err = %v", scope, err)
		}
	}
}

// Node assertions never carry dlb.
func TestNodeAssertionRejectsDenylistBypass(t *testing.T) {
	f := newFixture(t)
	key, err := privateKey(f.nodeKey)
	if err != nil {
		t.Fatal(err)
	}
	i := t0.Unix()
	c := map[string]any{"iss": f.nodeID, "aud": PanelIssuer, "iat": i, "nbf": i, "exp": i + 60, "jti": newJTI()}
	h := map[string]any{"alg": algEdDSA, "typ": TypeNodeAssertion}
	v := f.nodeVerifier(t, at(t0), newMemReplay())
	if _, err := v.Verify(context.Background(), compactAlg(h, c, key)); err != nil {
		t.Fatalf("control rejected: %v", err)
	}
	c["jti"] = newJTI()
	c["dlb"] = true
	if _, err := v.Verify(context.Background(), compactAlg(h, c, key)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("node assertion with dlb accepted (err = %v)", err)
	}
}

// The S-02 corpus carries the dlb cases for every scope.
func TestNegativeCasesDenylistBypass(t *testing.T) {
	for _, scope := range Scopes() {
		fx, err := NegativeCases(scope)
		if err != nil {
			t.Fatal(err)
		}
		v, err := NewDataPathVerifier(fx.NodeID, fx.Keys, at(fx.Now))
		if err != nil {
			t.Fatal(err)
		}
		valid, err := v.Verify(fx.Valid.Reveal(), scope, fx.ServerID)
		if err != nil || valid.DenylistBypass {
			t.Fatalf("%s: control = %+v, %v", scope, valid, err)
		}
		names := map[string]bool{}
		for _, c := range fx.Cases {
			names[c.Name] = true
		}
		want := []string{"dlb:false", "dlb:null", "dlb:string", "dlb:number", "dlb:array", "dlb:object", "dlb:case-variant", "signature:dlb-added", "json:duplicate-dlb", "json:duplicate-dlb-escaped"}
		if !DenylistBypassAllowed(scope) {
			want = append(want, "dlb:not-allowed-for-scope")
		} else if names["dlb:not-allowed-for-scope"] {
			t.Errorf("%s: corpus refuses dlb on a files scope", scope)
		}
		for _, n := range want {
			if !names[n] {
				t.Errorf("%s: corpus lacks %q", scope, n)
			}
		}
	}
}

// FuzzVerifyDataPathBypass: no input panics, and the only accepted inputs
// are the two validly signed files.read seeds; an accepted token carries dlb
// exactly when it is the dlb seed.
func FuzzVerifyDataPathBypass(f *testing.F) {
	fx := newFixture(f)
	s, err := NewDataPathSigner(fx.kid, fx.panelKey)
	if err != nil {
		f.Fatal(err)
	}
	bypassTok, _, err := s.Sign(fx.bypassRequest(ScopeFilesRead), t0)
	if err != nil {
		f.Fatal(err)
	}
	plainReq := fx.bypassRequest(ScopeFilesRead)
	plainReq.DenylistBypass = false
	plainTok, _, err := s.Sign(plainReq, t0)
	if err != nil {
		f.Fatal(err)
	}
	bypass, plain := bypassTok.Reveal(), plainTok.Reveal()
	f.Add(bypass)
	f.Add(plain)
	writeTok, _, err := s.Sign(fx.bypassRequest(ScopeFilesWrite), t0)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(writeTok.Reveal())
	for _, scope := range []Scope{ScopeConsole, ScopeInstallRead, ScopeFilesRead} {
		c := fx.handClaims(scope, t0)
		c["dlb"] = true
		if scope == ScopeFilesRead {
			c["dlb"] = false
		}
		f.Add(fx.handSign(f, c))
	}
	bp, pp := strings.Split(bypass, "."), strings.Split(plain, ".")
	f.Add(pp[0] + "." + bp[1] + "." + pp[2])
	f.Add(bp[0] + "." + pp[1] + "." + bp[2])
	v := fx.dataVerifier(f, t0)
	f.Fuzz(func(t *testing.T, token string) {
		c, err := v.Verify(token, ScopeFilesRead, fx.serverID)
		if err != nil {
			return
		}
		switch token {
		case bypass:
			if !c.DenylistBypass {
				t.Fatal("dlb seed verified without DenylistBypass")
			}
		case plain:
			if c.DenylistBypass {
				t.Fatal("plain seed verified with DenylistBypass")
			}
		default:
			t.Fatalf("accepted a token that is not a signed seed: %q", token)
		}
		if c.Scope != ScopeFilesRead || c.ServerID != fx.serverID || c.NodeID != fx.nodeID {
			t.Fatalf("accepted claims violate the profile: %+v", c)
		}
	})
}
