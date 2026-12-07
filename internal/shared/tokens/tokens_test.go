package tokens

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func decodeSegment(t *testing.T, token string, i int) map[string]any {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[i])
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func keys(m map[string]any) []string {
	return slices.Sorted(maps.Keys(m))
}

func TestDataPathTokenShape(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	issued := t0.Add(1500 * time.Millisecond) // sub-second part is dropped
	tok, c, err := s.Sign(f.request(), issued)
	if err != nil {
		t.Fatal(err)
	}
	if got := tok.String(); got != secret.Redacted {
		t.Fatalf("returned token is not a secret.Secret: %q", got)
	}
	raw := tok.Reveal()
	h := decodeSegment(t, raw, 0)
	if !reflect.DeepEqual(h, map[string]any{"alg": "EdDSA", "typ": TypeDataPath, "kid": f.kid}) {
		t.Errorf("header = %v", h)
	}
	cl := decodeSegment(t, raw, 1)
	if want := []string{"aud", "av", "exp", "gg", "iat", "iss", "jti", "nbf", "perms", "scope", "srv", "sub"}; !reflect.DeepEqual(keys(cl), want) {
		t.Errorf("claim names = %v, want %v", keys(cl), want)
	}
	iat := t0.Add(time.Second).Unix()
	if cl["iat"] != float64(iat) || cl["nbf"] != float64(iat) || cl["exp"] != float64(iat+600) {
		t.Errorf("times = %v %v %v, want iat = nbf = %d, exp = iat + 600", cl["iat"], cl["nbf"], cl["exp"], iat)
	}
	if cl["iss"] != PanelIssuer || cl["aud"] != f.nodeID || cl["sub"] != f.userID || cl["srv"] != f.serverID || cl["scope"] != "console" ||
		cl["av"] != float64(7) || cl["gg"] != float64(3) {
		t.Errorf("claims = %v", cl)
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`).MatchString(cl["jti"].(string)) {
		t.Errorf("jti = %v", cl["jti"])
	}

	got, err := f.dataVerifier(t, issued).Verify(raw, ScopeConsole, f.serverID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, c) {
		t.Errorf("verified claims %+v != issued %+v", got, c)
	}
	if !got.HasPerm(PermConsoleCommand) || got.ExpiresAt.Sub(got.IssuedAt) != DataPathLifetime || got.AuthVersion != 7 || got.GrantGeneration != 3 {
		t.Errorf("verified claims %+v", got)
	}

	// Empty perms serialize as [] and verify.
	req := f.request()
	req.Perms = nil
	tok2, _, err := s.Sign(req, t0)
	if err != nil {
		t.Fatal(err)
	}
	if p := decodeSegment(t, tok2.Reveal(), 1)["perms"]; !reflect.DeepEqual(p, []any{}) {
		t.Fatalf("empty perms = %#v", p)
	}
	c2, err := f.dataVerifier(t, t0).Verify(tok2.Reveal(), ScopeConsole, f.serverID)
	if err != nil || c2.HasPerm(PermConsoleCommand) {
		t.Fatalf("empty perms: %+v, %v", c2, err)
	}
}

// TestAttackDataPathRejectsAC02 has one row per rejected case of SPEC-0001
// AC-02. The rows come from NegativeCases, so the corpus that TASK-0009 runs
// against the console endpoint is exactly the one verified here.
// AC: SPEC-0001 AC-02
func TestAttackDataPathRejectsAC02(t *testing.T) {
	fx, err := NegativeCases(ScopeConsole)
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewDataPathVerifier(fx.NodeID, fx.Keys, at(fx.Now))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(fx.Valid.Reveal(), ScopeConsole, fx.ServerID); err != nil {
		t.Fatalf("control token rejected: %v", err)
	}
	names := map[string]bool{}
	for _, c := range fx.Cases {
		names[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			_, err := v.Verify(c.Token.Reveal(), ScopeConsole, fx.ServerID)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("accepted (err = %v)", err)
			}
			if got := errors.Is(err, ErrExpired); got != c.Expired {
				t.Fatalf("ErrExpired = %v, want %v (err = %v)", got, c.Expired, err)
			}
		})
	}
	// Every AC-02 case must be in the corpus.
	for _, want := range []string{
		"missing-claim:iss", "missing-claim:aud", "missing-claim:sub", "missing-claim:srv",
		"missing-claim:scope", "missing-claim:perms", "missing-claim:iat", "missing-claim:nbf",
		"missing-claim:exp", "missing-claim:jti", "missing-header:kid", "missing-header:typ",
		"alg:none", "alg:HS256-public-key", "alg:ES256", "typ:JWT", "kid:unknown",
		"aud:other-node", "aud:array", "iss:other", "srv:other-server", "nbf:not-iat",
		"exp:beyond-lifetime", "signature:flipped", "signature:other-key-same-kid",
		"size:over-4KiB", "cross-type:node-assertion", "cross-type:node-assertion-panel-key",
		"json:duplicate-claim", "json:trailing-data-claims", "time:expired", "time:not-yet-valid",
		"scope:other:files.read", "scope:other:files.write", "scope:other:backup.download", "scope:other:transfer",
		"scope:removed:file.upload", "scope:removed:file.download",
		"missing-claim:av", "missing-claim:gg", "av:zero", "av:negative", "av:non-integer", "av:string",
		"gg:zero", "gg:negative", "gg:non-integer", "gg:string",
		"perms:not-allowed-for-scope:files.create", "perms:not-allowed-for-scope:files.read_content",
	} {
		if !names[want] {
			t.Errorf("corpus lacks case %q", want)
		}
	}
}

func TestNegativeCasesEveryScope(t *testing.T) {
	for _, required := range Scopes() {
		fx, err := NegativeCases(required)
		if err != nil {
			t.Fatal(err)
		}
		v, err := NewDataPathVerifier(fx.NodeID, fx.Keys, at(fx.Now))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.Verify(fx.Valid.Reveal(), required, fx.ServerID); err != nil {
			t.Fatalf("%s: control rejected: %v", required, err)
		}
		other := 0
		for _, c := range fx.Cases {
			if strings.HasPrefix(c.Name, "scope:other:") {
				other++
			}
			if _, err := v.Verify(c.Token.Reveal(), required, fx.ServerID); err == nil {
				t.Errorf("%s: case %s accepted", required, c.Name)
			}
		}
		if other != len(Scopes())-1 {
			t.Errorf("%s: %d other-scope cases, want %d", required, other, len(Scopes())-1)
		}
		// The control token for one scope must not open another scope's endpoint.
		for _, s := range Scopes() {
			if s == required {
				continue
			}
			if _, err := v.Verify(fx.Valid.Reveal(), s, fx.ServerID); err == nil {
				t.Errorf("token for %s accepted by %s endpoint", required, s)
			}
		}
	}
	if _, err := NegativeCases("admin"); err == nil {
		t.Error("NegativeCases accepted an unknown scope")
	}
}

// TestDataPathLeewayAC02b: leeway exactly 5 s (D22). nbf and iat are
// inclusive; exp is exclusive (RFC 7519 §4.1.4, golang-jwt), so an exp
// 5 s in the past is already outside the leeway.
func TestDataPathLeewayAC02b(t *testing.T) {
	f := newFixture(t)
	tok := f.signData(t, t0)
	exp := t0.Add(DataPathLifetime)
	rows := []struct {
		name    string
		now     time.Time
		ok      bool
		expired bool
	}{
		{"nbf 5 s in the future", t0.Add(-5 * time.Second), true, false},
		{"nbf 6 s in the future", t0.Add(-6 * time.Second), false, false},
		{"nbf 5.001 s in the future", t0.Add(-5*time.Second - time.Millisecond), false, false},
		{"exp 4.999 s in the past", exp.Add(5*time.Second - time.Millisecond), true, false},
		{"exp 5 s in the past", exp.Add(5 * time.Second), false, true},
		{"exp 6 s in the past", exp.Add(6 * time.Second), false, true},
		{"just issued", t0, true, false},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			_, err := f.dataVerifier(t, r.now).Verify(tok, ScopeConsole, f.serverID)
			if (err == nil) != r.ok {
				t.Fatalf("err = %v, want ok = %v", err, r.ok)
			}
			if errors.Is(err, ErrExpired) != r.expired {
				t.Fatalf("ErrExpired = %v, want %v", errors.Is(err, ErrExpired), r.expired)
			}
		})
	}
}

// TestNodeAssertionSkewAC02a: ±30 s skew (D22).
func TestNodeAssertionSkewAC02a(t *testing.T) {
	f := newFixture(t)
	exp := t0.Add(NodeAssertionLifetime)
	rows := []struct {
		name string
		now  time.Time
		ok   bool
	}{
		{"iat and nbf 29 s in the future", t0.Add(-29 * time.Second), true},
		{"iat and nbf 31 s in the future", t0.Add(-31 * time.Second), false},
		{"exp 29 s in the past", exp.Add(29 * time.Second), true},
		{"exp 31 s in the past", exp.Add(31 * time.Second), false},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			tok := f.signNode(t, t0) // fresh jti per row
			_, err := f.nodeVerifier(t, at(r.now), newMemReplay()).Verify(context.Background(), tok)
			if (err == nil) != r.ok {
				t.Fatalf("err = %v, want ok = %v", err, r.ok)
			}
		})
	}
}

func TestNodeAssertionShapeAndReplay(t *testing.T) {
	f := newFixture(t)
	s, err := NewNodeAssertionSigner(f.nodeID, f.nodeKey)
	if err != nil {
		t.Fatal(err)
	}
	tok, issued, err := s.Sign(t0)
	if err != nil {
		t.Fatal(err)
	}
	raw := tok.Reveal()
	if h := decodeSegment(t, raw, 0); !reflect.DeepEqual(h, map[string]any{"alg": "EdDSA", "typ": TypeNodeAssertion}) {
		t.Errorf("header = %v", h)
	}
	cl := decodeSegment(t, raw, 1)
	if want := []string{"aud", "exp", "iat", "iss", "jti", "nbf"}; !reflect.DeepEqual(keys(cl), want) {
		t.Errorf("claims = %v", keys(cl))
	}
	if cl["aud"] != PanelIssuer || cl["iss"] != f.nodeID || cl["exp"].(float64)-cl["iat"].(float64) != 60 {
		t.Errorf("claims = %v", cl)
	}

	store := newMemReplay()
	now := t0
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	v := f.nodeVerifier(t, clock, store)
	got, err := v.Verify(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, issued) {
		t.Errorf("verified %+v != issued %+v", got, issued)
	}
	if want := issued.ExpiresAt.Add(NodeAssertionSkew); !store.seen[f.nodeID+"/"+issued.ID].Equal(want) {
		t.Errorf("retainUntil = %v, want exp + skew = %v", store.seen[f.nodeID+"/"+issued.ID], want)
	}

	// Replay inside the validity window.
	if _, err := v.Verify(context.Background(), raw); !errors.Is(err, ErrReplay) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("replay in window: %v", err)
	}
	// Replay after exp but within the skew: time-valid, still a replay.
	mu.Lock()
	now = issued.ExpiresAt.Add(29 * time.Second)
	mu.Unlock()
	if _, err := v.Verify(context.Background(), raw); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay after exp within skew: %v", err)
	}

	// Two concurrent uses of one assertion: exactly one succeeds.
	fresh := f.signNode(t, t0)
	v2 := f.nodeVerifier(t, at(t0), newMemReplay())
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if _, err := v2.Verify(context.Background(), fresh); err == nil {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d concurrent uses succeeded, want 1", ok.Load())
	}
}

func TestAttackNodeAssertionRejects(t *testing.T) {
	f := newFixture(t)
	other := newFixture(t)
	valid := f.signNode(t, t0)
	nodeKey, _ := privateKey(f.nodeKey)
	iat := t0.Unix()
	base := func() map[string]any {
		return map[string]any{"iss": f.nodeID, "aud": PanelIssuer, "iat": iat, "nbf": iat, "exp": iat + 60, "jti": newJTI()}
	}
	hdr := func() map[string]any { return map[string]any{"alg": "EdDSA", "typ": TypeNodeAssertion} }
	mut := func(k string, v any) string {
		c := base()
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
		return compactAlg(hdr(), c, nodeKey)
	}
	parts := strings.Split(valid, ".")
	cases := map[string]string{
		"missing iss":       mut("iss", nil),
		"missing aud":       mut("aud", nil),
		"missing iat":       mut("iat", nil),
		"missing nbf":       mut("nbf", nil),
		"missing exp":       mut("exp", nil),
		"missing jti":       mut("jti", nil),
		"malformed":         "not.a.token",
		"empty":             "",
		"wrong aud":         mut("aud", "halvo-daemon"),
		"aud array":         mut("aud", []string{PanelIssuer}),
		"unknown node":      mut("iss", ids.New(ids.Node)),
		"iss not a node id": mut("iss", f.userID),
		"exp beyond 60 s":   mut("exp", iat+61),
		"nbf not iat":       mut("nbf", iat-1),
		"expired":           mut("exp", iat-3600+60),
		"bad jti":           mut("jti", "x"),
		"foreign key":       compactAlg(hdr(), base(), mustKey(t, other.nodeKey)),
		"panel key":         compactAlg(hdr(), base(), mustKey(t, f.panelKey)),
		"flipped signature": parts[0] + "." + parts[1] + "." + flip(parts[2]),
		"kid header":        compactAlg(withKV(hdr(), "kid", f.kid), base(), nodeKey),
		"typ data":          compactAlg(withKV(hdr(), "typ", TypeDataPath), base(), nodeKey),
		"typ missing":       compactAlg(map[string]any{"alg": "EdDSA"}, base(), nodeKey),
		"alg none":          rawSegment(mustJSON(withKV(hdr(), "alg", "none"))) + "." + rawSegment(mustJSON(base())) + ".",
		"alg HS256":         hmacCompact(withKV(hdr(), "alg", "HS256"), base(), f.nodePub),
		"data-path token":   f.signData(t, t0),
		"data-path claims":  compactAlg(hdr(), withKV(withKV(base(), "scope", "console"), "srv", f.serverID), nodeKey),
		"over 4 KiB":        mut("jti", strings.Repeat("A", MaxTokenBytes)),
		"duplicate iss":     compact(mustJSON(hdr()), []byte(strings.Replace(string(mustJSON(base())), `"iss":`, `"iss":"`+other.nodeID+`","iss":`, 1)), nodeKey),
		"trailing data":     compact(mustJSON(hdr()), append(mustJSON(base()), ' ', '1'), nodeKey),
		"float time":        mut("iat", float64(iat)+0.25),
		"trailing segment":  valid + ".x",
		"whitespace around": " " + valid,
	}
	for name, tok := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := f.nodeVerifier(t, at(t0), newMemReplay()).Verify(context.Background(), tok)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("accepted: %v", err)
			}
		})
	}

	// A replaced node key (re-enrollment) invalidates assertions of the old key.
	lookupNew := func(context.Context, string) (ed25519.PublicKey, error) { return other.nodePub, nil }
	v, err := NewNodeAssertionVerifier(lookupNew, newMemReplay(), at(t0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(context.Background(), valid); err == nil {
		t.Fatal("assertion signed with the replaced key accepted")
	}

	// Replay store failures fail closed.
	failing := newMemReplay()
	failing.failErr = errors.New("db down")
	if _, err := f.nodeVerifier(t, at(t0), failing).Verify(context.Background(), f.signNode(t, t0)); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrReplay) {
		t.Fatalf("store failure: %v", err)
	}
}

func mustKey(t *testing.T, s secret.Secret) ed25519.PrivateKey {
	t.Helper()
	k, err := privateKey(s)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestDataPathCrossChecks(t *testing.T) {
	f := newFixture(t)
	tok := f.signData(t, t0)
	v := f.dataVerifier(t, t0)
	for _, s := range []Scope{ScopeFilesRead, ScopeFilesWrite, "file.upload", "file.download"} {
		if _, err := v.Verify(tok, s, f.serverID); err == nil {
			t.Errorf("console token accepted for %s", s)
		}
	}
	if _, err := v.Verify(tok, ScopeConsole, ids.New(ids.Server)); err == nil {
		t.Error("token accepted for another server")
	}
	if _, err := v.Verify(tok, "admin", f.serverID); err == nil {
		t.Error("unknown endpoint scope accepted")
	}
	otherNode, err := NewDataPathVerifier(ids.New(ids.Node), KeySet{f.kid: f.panelPub}, at(t0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := otherNode.Verify(tok, ScopeConsole, f.serverID); err == nil {
		t.Error("token accepted by another node")
	}
	// A node assertion is never a data-path token.
	if _, err := v.Verify(f.signNode(t, t0), ScopeConsole, f.serverID); err == nil {
		t.Error("node assertion accepted as data-path token")
	}
	// An expired token for another server is invalid, not merely expired.
	late := t0.Add(time.Hour)
	_, err = f.dataVerifier(t, late).Verify(tok, ScopeConsole, ids.New(ids.Server))
	if !errors.Is(err, ErrInvalid) || errors.Is(err, ErrExpired) {
		t.Errorf("expired + wrong srv: %v", err)
	}
	// An expired token with a bad signature is invalid, not merely expired.
	parts := strings.Split(tok, ".")
	_, err = f.dataVerifier(t, late).Verify(parts[0]+"."+parts[1]+"."+flip(parts[2]), ScopeConsole, f.serverID)
	if !errors.Is(err, ErrInvalid) || errors.Is(err, ErrExpired) {
		t.Errorf("expired + bad signature: %v", err)
	}
}

func TestConstructorsAndSignerInputs(t *testing.T) {
	f := newFixture(t)
	if _, err := NewDataPathSigner("", f.panelKey); err == nil {
		t.Error("empty kid accepted")
	}
	for _, bad := range []secret.Secret{{}, secret.New("short"), secret.New(strings.Repeat("x", 63))} {
		if _, err := NewDataPathSigner(f.kid, bad); err == nil {
			t.Error("bad signing key accepted")
		}
		if _, err := NewNodeAssertionSigner(f.nodeID, bad); err == nil {
			t.Error("bad node key accepted")
		}
	}
	seed := secret.FromBytes(f.panelKey.RevealBytes()[:ed25519.SeedSize])
	if _, err := NewDataPathSigner(f.kid, seed); err != nil {
		t.Errorf("32-byte seed rejected: %v", err)
	}
	if _, err := NewNodeAssertionSigner("node_x", f.nodeKey); err == nil {
		t.Error("bad node ID accepted")
	}
	if _, err := NewDataPathVerifier("srv_x", KeySet{f.kid: f.panelPub}, nil); err == nil {
		t.Error("bad node ID accepted by verifier")
	}
	for _, ks := range []KeySet{nil, {}, {"": f.panelPub}, {f.kid: f.panelPub[:31]}} {
		if _, err := NewDataPathVerifier(f.nodeID, ks, nil); err == nil {
			t.Errorf("bad key set %v accepted", ks)
		}
	}
	if _, err := NewNodeAssertionVerifier(nil, newMemReplay(), nil); err == nil {
		t.Error("nil key lookup accepted")
	}
	lookup := func(context.Context, string) (ed25519.PublicKey, error) { return f.nodePub, nil }
	if _, err := NewNodeAssertionVerifier(lookup, nil, nil); err == nil {
		t.Error("nil replay store accepted")
	}

	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*DataPathRequest){
		"bad node":                       func(r *DataPathRequest) { r.NodeID = f.userID },
		"bad user":                       func(r *DataPathRequest) { r.UserID = "" },
		"bad server":                     func(r *DataPathRequest) { r.ServerID = f.nodeID },
		"unknown scope":                  func(r *DataPathRequest) { r.Scope = "admin" },
		"unknown perm":                   func(r *DataPathRequest) { r.Perms = []string{"file.delete"} },
		"duplicate perm":                 func(r *DataPathRequest) { r.Perms = []string{PermConsoleCommand, PermConsoleCommand} },
		"removed scope":                  func(r *DataPathRequest) { r.Scope = "file.upload" },
		"perm not allowed for the scope": func(r *DataPathRequest) { r.Perms = []string{PermFilesReadContent} },
		"files.read with a write perm": func(r *DataPathRequest) {
			r.Scope, r.Perms = ScopeFilesRead, []string{PermFilesReadContent, PermFilesCreate}
		},
		"files.write with console.command": func(r *DataPathRequest) {
			r.Scope, r.Perms = ScopeFilesWrite, []string{PermConsoleCommand}
		},
		"transfer with a perm": func(r *DataPathRequest) { r.Scope, r.Perms = ScopeTransfer, []string{PermFilesReadContent} },
		"av zero":              func(r *DataPathRequest) { r.AuthVersion = 0 },
		"gg zero":              func(r *DataPathRequest) { r.GrantGeneration = 0 },
		"av above 2^53-1":      func(r *DataPathRequest) { r.AuthVersion = MaxVersion + 1 },
		"gg above 2^53-1":      func(r *DataPathRequest) { r.GrantGeneration = MaxVersion + 1 },
	} {
		r := f.request()
		mutate(&r)
		if _, _, err := s.Sign(r, t0); err == nil {
			t.Errorf("%s: Sign accepted", name)
		}
	}
	// The signer never prints its key.
	if strings.Contains(strings.ToLower(sprintAll(s)), strings.ToLower(base64.StdEncoding.EncodeToString(f.panelKey.RevealBytes()))) {
		t.Error("signer leaks its key")
	}
}

func sprintAll(v any) string {
	b, _ := json.Marshal(v)
	return string(b) + sprintf("%+v %#v", v, v)
}
