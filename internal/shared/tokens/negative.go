package tokens

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// NegativeCase is one signed token that an endpoint requiring a given scope
// must reject.
type NegativeCase struct {
	Name  string
	Token secret.Secret
	// Expired marks the one case that is valid except for exp; a console
	// endpoint reports it as token_expired, every other case as token_invalid.
	Expired bool
}

// NegativeFixture is the S-02 negative test corpus for one endpoint
// (SPEC-0001 AC-39, foundation part). The endpoint under test must trust
// exactly Keys, run as node NodeID, serve ServerID and read a clock within
// one minute of Now.
type NegativeFixture struct {
	NodeID   string
	ServerID string
	UserID   string
	Keys     KeySet
	Now      time.Time
	// Valid is a control token with the required scope that the endpoint
	// must accept; it proves the fixture is wired correctly.
	Valid secret.Secret
	// Cases holds every other scope and every rejected case of SPEC-0001
	// AC-02, each signed so that only the named property is wrong.
	Cases []NegativeCase
}

// NegativeCases builds the negative corpus for an endpoint that requires
// requiredScope. Keys are generated per call. It is meant for tests (TASK-0009
// runs it against the real console endpoint); it never touches production
// keys.
func NegativeCases(requiredScope Scope) (NegativeFixture, error) {
	if !requiredScope.Valid() {
		return NegativeFixture{}, fmt.Errorf("tokens: unknown scope %q", requiredScope)
	}
	panelPub, panelKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		return NegativeFixture{}, err
	}
	_, otherKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		return NegativeFixture{}, err
	}
	_, nodeKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		return NegativeFixture{}, err
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return NegativeFixture{}, err
	}

	const kid = "key_negative"
	now := seconds(time.Now())
	f := NegativeFixture{
		NodeID:   ids.New(ids.Node),
		ServerID: ids.New(ids.Server),
		UserID:   ids.New(ids.User),
		Keys:     KeySet{kid: panelPub},
		Now:      now,
	}
	iat := now.Unix()
	header := func() map[string]any { return map[string]any{"alg": algEdDSA, "typ": TypeDataPath, "kid": kid} }
	body := func() map[string]any {
		return map[string]any{
			"iss": PanelIssuer, "aud": f.NodeID, "sub": f.UserID, "srv": f.ServerID,
			"scope": string(requiredScope), "perms": AllowedPerms(requiredScope),
			"av": 1, "gg": 1,
			"iat": iat, "nbf": iat, "exp": iat + int64(DataPathLifetime/time.Second), "jti": newJTI(),
		}
	}
	signed := func(h, c map[string]any) string { return compact(mustJSON(h), mustJSON(c), panelKey) }
	withClaim := func(k string, v any) string {
		c := body()
		c[k] = v
		return signed(header(), c)
	}
	without := func(k string) string {
		c := body()
		delete(c, k)
		return signed(header(), c)
	}
	withHeader := func(k string, v any) string {
		h := header()
		if v == nil {
			delete(h, k)
		} else {
			h[k] = v
		}
		return signed(h, body())
	}

	validBody := body()
	f.Valid = secret.New(signed(header(), validBody))
	var cases []NegativeCase
	add := func(name, token string) { cases = append(cases, NegativeCase{Name: name, Token: secret.New(token)}) }

	for _, s := range Scopes() {
		if s != requiredScope {
			add("scope:other:"+string(s), withClaim("scope", string(s)))
		}
	}
	// The M1 scope names are removed without aliases (SPEC-0003 D2).
	add("scope:removed:file.upload", withClaim("scope", "file.upload"))
	add("scope:removed:file.download", withClaim("scope", "file.download"))
	add("scope:unknown", withClaim("scope", "admin"))
	add("scope:empty", withClaim("scope", ""))
	add("scope:array", withClaim("scope", []string{string(requiredScope)}))

	for _, k := range []string{"iss", "aud", "sub", "srv", "scope", "perms", "av", "gg", "iat", "nbf", "exp", "jti"} {
		add("missing-claim:"+k, without(k))
	}
	for _, k := range []string{"alg", "typ", "kid"} {
		add("missing-header:"+k, withHeader(k, nil))
	}

	// Algorithms other than EdDSA, incl. alg confusion with the public key.
	add("alg:none", rawSegment(mustJSON(withKV(header(), "alg", "none")))+"."+rawSegment(mustJSON(body()))+".")
	add("alg:none-with-signature", compactAlg(withKV(header(), "alg", "none"), body(), panelKey))
	add("alg:HS256-public-key", hmacCompact(withKV(header(), "alg", "HS256"), body(), panelPub))
	add("alg:ES256", ecCompact(withKV(header(), "alg", "ES256"), body(), ecKey))
	add("alg:Ed25519-name", compactAlg(withKV(header(), "alg", "Ed25519"), body(), panelKey))
	add("alg:lowercase", compactAlg(withKV(header(), "alg", "eddsa"), body(), panelKey))

	add("typ:JWT", withHeader("typ", "JWT"))
	add("typ:node-assertion", withHeader("typ", TypeNodeAssertion))
	add("typ:uppercase", withHeader("typ", strings.ToUpper(TypeDataPath)))
	add("kid:unknown", withHeader("kid", "key_unknown"))
	add("header:unknown-param", withHeader("jku", "https://attacker.example/keys"))
	add("header:crit", withHeader("crit", []string{"exp"}))

	add("aud:other-node", withClaim("aud", ids.New(ids.Node)))
	add("aud:array", withClaim("aud", []string{f.NodeID}))
	add("aud:array-two", withClaim("aud", []string{f.NodeID, PanelIssuer}))
	add("aud:panel", withClaim("aud", PanelIssuer))
	add("iss:other", withClaim("iss", "halvo-daemon"))
	add("iss:node", withClaim("iss", f.NodeID))
	add("srv:other-server", withClaim("srv", ids.New(ids.Server)))
	add("srv:not-an-id", withClaim("srv", "../"+f.ServerID))
	add("sub:not-a-user", withClaim("sub", f.NodeID))

	add("nbf:not-iat", withClaim("nbf", iat+1))
	add("exp:beyond-lifetime", withClaim("exp", iat+int64(DataPathLifetime/time.Second)+1))
	add("exp:equals-iat", withClaim("exp", iat))
	add("time:not-yet-valid", func() string {
		c := body()
		c["iat"], c["nbf"], c["exp"] = iat+3600, iat+3600, iat+3600+600
		return signed(header(), c)
	}())
	add("time:float-numericdate", withClaim("iat", float64(iat)+0.5))
	add("time:string-numericdate", withClaim("exp", fmt.Sprint(iat+600)))
	add("time:negative-numericdate", withClaim("nbf", -1))

	add("jti:short", withClaim("jti", "abc"))
	add("jti:not-base64url", withClaim("jti", strings.Repeat("!", jtiLen)))
	add("jti:23-chars", withClaim("jti", newJTI()+"A"))
	add("jti:number", withClaim("jti", 12345))

	add("perms:unknown", withClaim("perms", []string{"file.delete"}))
	dup := PermConsoleCommand
	if allowed := AllowedPerms(requiredScope); len(allowed) > 0 {
		dup = allowed[0]
	}
	add("perms:duplicate", withClaim("perms", []string{dup, dup}))
	// A known perm that the required scope does not allow (D25), alone and
	// next to the allowed ones.
	for _, p := range Perms() {
		if !slices.Contains(AllowedPerms(requiredScope), p) {
			add("perms:not-allowed-for-scope:"+p, withClaim("perms", []string{p}))
			add("perms:not-allowed-with-allowed:"+p, withClaim("perms", append(AllowedPerms(requiredScope), p)))
		}
	}
	// av and gg are required integers 1 … 2^53 − 1 (D28, D45, D47).
	for _, k := range []string{"av", "gg"} {
		add(k+":zero", withClaim(k, 0))
		add(k+":negative", withClaim(k, -1))
		add(k+":non-integer", withClaim(k, 1.5))
		add(k+":exponent", withClaim(k, json.Number("1e0")))
		add(k+":string", withClaim(k, "1"))
		add(k+":null", withClaim(k, nil))
		add(k+":bool", withClaim(k, true))
		add(k+":array", withClaim(k, []int{1}))
		add(k+":above-2^53-1", withClaim(k, uint64(MaxVersion)+1))
	}
	add("perms:string", withClaim("perms", PermConsoleCommand))
	add("perms:null", withClaim("perms", nil))
	add("perms:nested", withClaim("perms", []any{[]string{PermConsoleCommand}}))
	// dlb (SPEC-0014 D36): only the literal true, only on files.read and
	// files.write, and covered by the signature like every other claim.
	if !DenylistBypassAllowed(requiredScope) {
		add("dlb:not-allowed-for-scope", withClaim("dlb", true))
	}
	add("dlb:false", withClaim("dlb", false))
	add("dlb:null", withClaim("dlb", nil))
	add("dlb:string", withClaim("dlb", "true"))
	add("dlb:number", withClaim("dlb", 1))
	add("dlb:array", withClaim("dlb", []bool{true}))
	add("dlb:object", withClaim("dlb", map[string]bool{"files": true}))
	add("dlb:case-variant", withClaim("DLB", true))
	add("claims:unknown", withClaim("admin", true))
	add("claims:nested-object", withClaim("srv", map[string]string{"id": f.ServerID}))

	valid := f.Valid.Reveal()
	parts := strings.Split(valid, ".")
	add("signature:flipped", parts[0]+"."+parts[1]+"."+flip(parts[2]))
	add("signature:truncated", parts[0]+"."+parts[1]+"."+parts[2][:len(parts[2])-4])
	add("signature:other-key-same-kid", compact(mustJSON(header()), mustJSON(body()), otherKey))
	add("signature:payload-swapped", parts[0]+"."+rawSegment(mustJSON(withKV(body(), "scope", string(ScopeTransfer))))+"."+parts[2])
	// dlb added to a validly signed token without re-signing (D36).
	add("signature:dlb-added", parts[0]+"."+rawSegment(mustJSON(withKV(validBody, "dlb", true)))+"."+parts[2])

	// Cross-type use (S-02, S-04): a node assertion is never a data-path token.
	nodeID := f.NodeID
	nodeClaimsMap := map[string]any{"iss": nodeID, "aud": PanelIssuer, "iat": iat, "nbf": iat, "exp": iat + 60, "jti": newJTI()}
	add("cross-type:node-assertion", compact(mustJSON(map[string]any{"alg": algEdDSA, "typ": TypeNodeAssertion}), mustJSON(nodeClaimsMap), nodeKey))
	add("cross-type:node-assertion-panel-key", compact(mustJSON(map[string]any{"alg": algEdDSA, "typ": TypeNodeAssertion, "kid": kid}), mustJSON(nodeClaimsMap), panelKey))
	add("cross-type:data-claims-node-typ", withHeader("typ", TypeNodeAssertion))

	// Bounded and strict parsing (S-07).
	h, c := mustJSON(header()), mustJSON(body())
	add("json:duplicate-claim", compact(h, []byte(string(c[:len(c)-1])+`,"scope":"`+string(requiredScope)+`"}`), panelKey))
	add("json:duplicate-claim-shadow", compact(h, []byte(strings.Replace(string(c), `"scope":`, `"scope":"`+string(ScopeTransfer)+`","scope":`, 1)), panelKey))
	add("json:duplicate-dlb", compact(h, []byte(string(c[:len(c)-1])+`,"dlb":true,"dlb":true}`), panelKey))
	add("json:duplicate-dlb-escaped", compact(h, []byte(string(c[:len(c)-1])+`,"\u0064lb":true,"dlb":true}`), panelKey))
	add("json:duplicate-header", compact([]byte(strings.Replace(string(h), `"typ":`, `"typ":"JWT","typ":`, 1)), c, panelKey))
	add("json:case-variant-claim", compact(h, []byte(strings.Replace(string(c), `"scope":`, `"Scope":"`+string(ScopeTransfer)+`","scope":`, 1)), panelKey))
	add("json:trailing-data-claims", compact(h, append(append([]byte{}, c...), []byte(` {}`)...), panelKey))
	add("json:trailing-data-header", compact(append(append([]byte{}, h...), '0'), c, panelKey))
	add("json:invalid-utf8", compact(h, []byte(strings.Replace(string(c), `"sub":"`, "\"sub\":\"\xff", 1)), panelKey))
	add("json:array-claims", compact(h, []byte(`[`+string(c)+`]`), panelKey))
	add("json:not-json", compact(h, []byte(`not json`), panelKey))

	add("compact:four-segments", valid+".AAAA")
	add("compact:two-segments", parts[0]+"."+parts[1])
	add("compact:empty", "")
	add("compact:padded-base64", parts[0]+"=."+parts[1]+"."+parts[2])
	add("compact:std-base64", strings.NewReplacer("-", "+", "_", "/").Replace(valid)+"+")
	add("compact:leading-space", " "+valid)
	add("compact:trailing-newline", valid+"\n")
	add("size:over-4KiB", withClaim("sub", f.UserID+strings.Repeat("x", MaxTokenBytes)))

	expired := body()
	expired["iat"], expired["nbf"], expired["exp"] = iat-3600-600, iat-3600-600, iat-3600
	cases = append(cases, NegativeCase{Name: "time:expired", Token: secret.New(signed(header(), expired)), Expired: true})

	f.Cases = cases
	return f, nil
}

func withKV(m map[string]any, k string, v any) map[string]any {
	out := maps.Clone(m)
	out[k] = v
	return out
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only maps of JSON-safe test values reach here
	}
	return b
}

func rawSegment(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// compact signs header.claims with Ed25519, whatever alg the header names.
func compact(header, claims []byte, key ed25519.PrivateKey) string {
	input := rawSegment(header) + "." + rawSegment(claims)
	return input + "." + rawSegment(ed25519.Sign(key, []byte(input)))
}

func compactAlg(header, claims map[string]any, key ed25519.PrivateKey) string {
	return compact(mustJSON(header), mustJSON(claims), key)
}

func hmacCompact(header, claims map[string]any, secretKey []byte) string {
	input := rawSegment(mustJSON(header)) + "." + rawSegment(mustJSON(claims))
	m := hmac.New(sha256.New, secretKey)
	m.Write([]byte(input))
	return input + "." + rawSegment(m.Sum(nil))
}

func ecCompact(header, claims map[string]any, key *ecdsa.PrivateKey) string {
	input := rawSegment(mustJSON(header)) + "." + rawSegment(mustJSON(claims))
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		panic(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + rawSegment(sig)
}

// flip changes the first character of a base64url segment to another valid
// character, which changes the decoded signature.
func flip(seg string) string {
	c := byte('A')
	if seg[0] == 'A' {
		c = 'B'
	}
	return string(c) + seg[1:]
}
