package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/halvo/halvo/internal/shared/secret"
)

// The user APIs of Facebook, X and Bitbucket Cloud (SPEC-0009 D99, D100, D104;
// TASK-0547; T-A01, S-13). The flow is the one of oauthAdapter.
//
// The subject is the provider's user ID and nothing else, so a new name, handle
// or address changes no binding. An ID that does not have exactly the
// documented form fails the flow: a provider that changes its format must not
// reach the account of someone else.
//
// Facebook and X do not say whether an address is confirmed. Halvo asks them for
// none and reads none, so these kinds never link by email or create a user.
// Bitbucket marks the primary and the confirmed addresses; only the one that is
// both counts as verified.
//
// PKCE: X requires it. Bitbucket ignores it, and Meta documents it only for its
// OpenID Connect flow, not for the login flow that Halvo uses. The parameters are
// sent to all three, but only at X does Halvo count on them.
//
// Residual risk of Facebook and Bitbucket (D100, T-A01): whoever gets hold of a
// code before Halvo redeems it can sign in as its user. The attacker puts the
// code into the callback of a flow of their own; Halvo accepts their state and
// redeems the code with its client secret. So neither the state nor the client
// secret protects a leaked code. PKCE at the provider would, or a nonce that the
// provider puts into a signed answer; the panel can replace neither.

// facebookAPI is the Graph API version of every Facebook call. Version 27.0 is of
// 2026-11-04; Facebook keeps a version for at least two years.
const facebookAPI = "v27.0"

// bitbucketEmailPage is the largest page of the Bitbucket API (default 10).
// Halvo reads one page: the link to the next one would be an address that the
// response chooses.
const bitbucketEmailPage = "100"

var (
	facebookID  = regexp.MustCompile(`^[1-9][0-9]{0,31}$`)
	xID         = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	bitbucketID = regexp.MustCompile(`^\{[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\}$`)
)

// facebookUser reads the app-scoped user ID and the name. appsecret_proof (the
// token's HMAC under the app secret) is what an app with "Require App Secret"
// refuses a call without.
func facebookUser(ctx context.Context, c *http.Client, endpoint string, access, appSecret secret.Secret) (externalIdentity, error) {
	proof := hmac.New(sha256.New, appSecret.RevealBytes())
	proof.Write(access.RevealBytes())
	q := url.Values{"fields": {"id,name"}, "appsecret_proof": {hex.EncodeToString(proof.Sum(nil))}}
	var u struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := getJSON(ctx, c, endpoint+"?"+q.Encode(), access, "application/json", &u); err != nil {
		return externalIdentity{}, err
	}
	if !facebookID.MatchString(u.ID) {
		return externalIdentity{}, flowErr("facebook user id")
	}
	return externalIdentity{issuer: DomainFacebook, subject: u.ID, name: u.Name}, nil
}

func xUser(ctx context.Context, c *http.Client, endpoint string, access secret.Secret) (externalIdentity, error) {
	var u struct {
		Data struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Username string `json:"username"`
		} `json:"data"`
	}
	if err := getJSON(ctx, c, endpoint, access, "application/json", &u); err != nil {
		return externalIdentity{}, err
	}
	if !xID.MatchString(u.Data.ID) {
		return externalIdentity{}, flowErr("x user id")
	}
	ext := externalIdentity{issuer: DomainX, subject: u.Data.ID, name: u.Data.Name, username: u.Data.Username}
	if ext.name == "" {
		ext.name = u.Data.Username
	}
	return ext, nil
}

func bitbucketUser(ctx context.Context, c *http.Client, endpoint, emailEndpoint string, access secret.Secret) (externalIdentity, error) {
	var u struct {
		UUID     string `json:"uuid"`
		Name     string `json:"display_name"`
		Nickname string `json:"nickname"`
	}
	if err := getJSON(ctx, c, endpoint, access, "application/json", &u); err != nil {
		return externalIdentity{}, err
	}
	id := strings.ToLower(u.UUID)
	if !bitbucketID.MatchString(id) {
		return externalIdentity{}, flowErr("bitbucket user uuid")
	}
	var emails struct {
		Values []struct {
			Email     string `json:"email"`
			Primary   bool   `json:"is_primary"`
			Confirmed bool   `json:"is_confirmed"`
		} `json:"values"`
	}
	if err := getJSON(ctx, c, emailEndpoint+"?pagelen="+bitbucketEmailPage, access, "application/json", &emails); err != nil {
		return externalIdentity{}, err
	}
	ext := externalIdentity{issuer: DomainBitbucket, subject: id, name: u.Name, username: u.Nickname}
	if ext.name == "" {
		ext.name = u.Nickname
	}
	for _, e := range emails.Values {
		if e.Primary && e.Confirmed && e.Email != "" {
			ext.email, ext.emailVerified = e.Email, true
		}
	}
	return ext, nil
}
