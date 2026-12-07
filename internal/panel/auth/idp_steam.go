package auth

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/panel/auth/store"
)

// Steam (OpenID 2.0, SPEC-0009 D13, D44, D69; T-A01). Steam has no PKCE;
// D44's checks carry the flow:
//
//   - openid.ns is OpenID 2.0, openid.mode is id_res and openid.op_endpoint
//     is the fixed endpoint;
//   - openid.return_to is exactly the fixed callback with this flow's state
//     (bound to the cookie and the state row);
//   - openid.claimed_id equals openid.identity and is
//     https://steamcommunity.com/openid/id/<17 digits>;
//   - openid.signed covers at least op_endpoint, claimed_id, identity,
//     return_to, response_nonce and assoc_handle, and every signed field is
//     present;
//   - openid.response_nonce is fresher than 5 min (and not ahead of the
//     clock by more than the skew) and recorded in auth.steam_nonces for
//     10 min: a nonce seen before is a replay;
//   - check_authentication is POSTed only to the fixed endpoint, with the
//     callback's openid.* fields and mode check_authentication, and must
//     answer is_valid:true.

// Steam limits (SPEC-0009 § Limits).
const (
	SteamNonceFreshness = 5 * time.Minute
	SteamNonceRetention = 10 * time.Minute
	steamNS             = "http://specs.openid.net/auth/2.0"
	steamIdentifier     = "http://specs.openid.net/auth/2.0/identifier_select"
)

var (
	steamClaimedID   = regexp.MustCompile(`^https://steamcommunity\.com/openid/id/([0-9]{17})$`)
	steamSignedNeeds = []string{"op_endpoint", "claimed_id", "identity", "return_to", "response_nonce", "assoc_handle"}
	steamSignedField = regexp.MustCompile(`^[a-z_.]{1,32}$`)
)

type steamAdapter struct {
	s *Service
	p providerRow
}

func (a *steamAdapter) prepare(context.Context) (any, error) { return nil, nil }

// returnTo is the exact return_to of a flow: the callback with its state.
func returnTo(redirect, state string) string { return redirect + "?state=" + url.QueryEscape(state) }

// realm is the public URL's origin with a trailing slash.
func (a *steamAdapter) realm() string {
	u := a.s.currentPublicURL()
	if u == nil {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/"
}

func (a *steamAdapter) authURL(_ any, r authRequest) (string, error) {
	v := url.Values{
		"openid.ns": {steamNS}, "openid.mode": {"checkid_setup"}, "openid.return_to": {returnTo(r.redirect, r.state)},
		"openid.realm": {a.realm()}, "openid.identity": {steamIdentifier}, "openid.claimed_id": {steamIdentifier},
	}
	return checkLocation(a.s.endpoints.steamLogin + "?" + v.Encode())
}

func (a *steamAdapter) exchange(ctx context.Context, r callbackRequest) (externalIdentity, error) {
	q := r.query
	get := func(name string, maxLen int) (string, bool) {
		v, err := singleParam(q, "openid."+name, maxLen)
		return v, err == nil
	}
	if ns, ok := get("ns", 128); !ok || ns != steamNS {
		return externalIdentity{}, flowErr("steam ns")
	}
	if mode, ok := get("mode", 32); !ok || mode != "id_res" {
		return externalIdentity{}, flowErr("steam mode")
	}
	if op, ok := get("op_endpoint", 256); !ok || op != a.s.endpoints.steamLogin {
		return externalIdentity{}, flowErr("steam op_endpoint")
	}
	if rt, ok := get("return_to", 1024); !ok || rt != returnTo(r.redirect, r.state) {
		return externalIdentity{}, flowErr("steam return_to")
	}
	claimed, ok := get("claimed_id", 256)
	identity, ok2 := get("identity", 256)
	m := steamClaimedID.FindStringSubmatch(claimed)
	if !ok || !ok2 || claimed != identity || m == nil {
		return externalIdentity{}, flowErr("steam claimed_id")
	}
	if _, ok := get("assoc_handle", 256); !ok {
		return externalIdentity{}, flowErr("steam assoc_handle")
	}
	if _, ok := get("sig", 256); !ok {
		return externalIdentity{}, flowErr("steam sig")
	}
	signedRaw, ok := get("signed", 512)
	if !ok {
		return externalIdentity{}, flowErr("steam signed")
	}
	signed := strings.Split(signedRaw, ",")
	for _, need := range steamSignedNeeds {
		if !slices.Contains(signed, need) {
			return externalIdentity{}, flowErr("steam signed lacks " + need)
		}
	}
	for _, f := range signed {
		if !steamSignedField.MatchString(f) {
			return externalIdentity{}, flowErr("steam signed field")
		}
		if _, ok := get(f, 1024); !ok {
			return externalIdentity{}, flowErr("steam signed field missing")
		}
	}
	nonce, ok := get("response_nonce", 255)
	if !ok || len(nonce) < 21 {
		return externalIdentity{}, flowErr("steam response_nonce")
	}
	at, err := time.Parse(time.RFC3339, nonce[:20])
	now := a.s.clock.Now()
	if err != nil || now.Sub(at) > SteamNonceFreshness || at.After(now.Add(OAuthSkew)) {
		return externalIdentity{}, flowErr("steam response_nonce stale")
	}
	n, err := store.New(a.s.pool).InsertSteamNonce(ctx, store.InsertSteamNonceParams{Nonce: nonce, ExpiresAt: now.Add(SteamNonceRetention)})
	if err != nil {
		return externalIdentity{}, err
	}
	if n != 1 {
		return externalIdentity{}, flowErr("steam response_nonce replayed")
	}
	if err := a.checkAuthentication(ctx, q); err != nil {
		return externalIdentity{}, err
	}
	return externalIdentity{issuer: DomainSteam, subject: m[1]}, nil
}

// checkAuthentication asks the fixed endpoint to verify the signature.
func (a *steamAdapter) checkAuthentication(ctx context.Context, q url.Values) error {
	endpoint := a.s.endpoints.steamLogin
	clients, err := a.s.clientsFor(ctx, a.p, endpoint)
	if err != nil {
		return clientErr(err)
	}
	defer clients.Close()
	form := url.Values{}
	for k, v := range q {
		if strings.HasPrefix(k, "openid.") && len(v) == 1 {
			form.Set(k, v[0])
		}
	}
	form.Set("openid.mode", "check_authentication")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return unreachable("request", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := clients.main.Do(req)
	if err != nil {
		return unreachable("check_authentication", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		return unreachable("check_authentication answer", err)
	}
	kv := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if ok {
			if _, dup := kv[k]; dup {
				return flowErr("steam check_authentication repeats a key")
			}
			kv[k] = v
		}
	}
	if kv["ns"] != steamNS || kv["is_valid"] != "true" {
		return flowErr("steam signature not valid")
	}
	return nil
}
