package http

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"

	"github.com/go-webauthn/webauthn/protocol"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Passkeys (SPEC-0009 D6, D9, D38, D47; TASK-0082). The access matrix
// (RequireSession) admits each route's session state; the services
// re-check state, binding and sudo in their transaction.

// BrowserCookieName is the cookie a passkey ceremony is bound to (D47): a
// random value per browser, of which the challenge row stores the SHA-256.
const BrowserCookieName = "__Host-halvo_wa"

var (
	base64URLPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]*$`)
	challengeIDPattern = regexp.MustCompile(`^wac_[0-9a-z]{26}$`)
	knownTransports    = []string{"usb", "nfc", "ble", "smart-card", "hybrid", "internal"}
)

// browserBinding returns the request's __Host-halvo_wa value; a begin
// without a well-formed one gets a new cookie.
func browserBinding(w http.ResponseWriter, r *http.Request) secret.Secret {
	if b := presentedBrowser(r); auth.ValidBrowserBinding(b) {
		return b
	}
	b := auth.NewBrowserBinding()
	http.SetCookie(w, &http.Cookie{
		Name: BrowserCookieName, Value: b.Reveal(), Path: "/",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	return b
}

// presentedBrowser is the request's __Host-halvo_wa value (zero without
// one); a finish never mints a cookie.
func presentedBrowser(r *http.Request) secret.Secret {
	c, err := r.Cookie(BrowserCookieName)
	if err != nil {
		return secret.Secret{}
	}
	return secret.New(c.Value)
}

// b64Field reads a base64url string member of at most max characters.
func b64Field(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string, required bool, minLen, maxLen int) {
	s, ok := f.String(prefix, obj, name, required)
	if ok && (len(s) < minLen || len(s) > maxLen || !base64URLPattern.MatchString(s)) {
		f.Add(jsonbody.Pointer(prefix, name), apierrors.ValidationFailed)
	}
}

// credentialCommon checks the members every PublicKeyCredential JSON
// shares: id, rawId, type, authenticatorAttachment and
// clientExtensionResults (only credProps.rk).
func credentialCommon(f *jsonbody.Fields, prefix string, cred jsonbody.Object) {
	b64Field(f, prefix, cred, "id", true, 1, 1366)
	b64Field(f, prefix, cred, "rawId", true, 1, 1366)
	if t, ok := f.String(prefix, cred, "type", true); ok && t != "public-key" {
		f.Add(jsonbody.Pointer(prefix, "type"), apierrors.ValidationFailed)
	}
	if v, ok := cred["authenticatorAttachment"]; ok && v != nil {
		if s, isString := v.(string); !isString || (s != "platform" && s != "cross-platform") {
			f.Add(jsonbody.Pointer(prefix, "authenticatorAttachment"), apierrors.ValidationFailed)
		}
	}
	ext, ok := f.Object(prefix, cred, "clientExtensionResults")
	if !ok {
		return
	}
	ep := jsonbody.Pointer(prefix, "clientExtensionResults")
	f.Only(ep, ext, "credProps")
	if v, ok := ext["credProps"]; ok {
		cp, isObject := v.(jsonbody.Object)
		if !isObject {
			f.Add(jsonbody.Pointer(ep, "credProps"), apierrors.ValidationFailed)
			return
		}
		cpp := jsonbody.Pointer(ep, "credProps")
		f.Only(cpp, cp, "rk")
		if rk, ok := cp["rk"]; ok {
			if _, isBool := rk.(bool); !isBool {
				f.Add(jsonbody.Pointer(cpp, "rk"), apierrors.ValidationFailed)
			}
		}
	}
}

// assertionCredential checks a WebAuthnAuthenticationResponse strictly.
func assertionCredential(f *jsonbody.Fields, prefix string, cred jsonbody.Object) {
	f.Only(prefix, cred, "id", "rawId", "type", "response", "authenticatorAttachment", "clientExtensionResults")
	credentialCommon(f, prefix, cred)
	resp, ok := f.Object(prefix, cred, "response")
	if !ok {
		return
	}
	rp := jsonbody.Pointer(prefix, "response")
	f.Only(rp, resp, "clientDataJSON", "authenticatorData", "signature", "userHandle")
	b64Field(f, rp, resp, "clientDataJSON", true, 0, 4096)
	b64Field(f, rp, resp, "authenticatorData", true, 0, 4096)
	b64Field(f, rp, resp, "signature", true, 0, 2048)
	if v, ok := resp["userHandle"]; ok && v != nil {
		b64Field(f, rp, resp, "userHandle", false, 0, 128)
	}
}

// registrationCredential checks a WebAuthnRegistrationResponse strictly.
func registrationCredential(f *jsonbody.Fields, prefix string, cred jsonbody.Object) {
	f.Only(prefix, cred, "id", "rawId", "type", "response", "authenticatorAttachment", "clientExtensionResults")
	credentialCommon(f, prefix, cred)
	resp, ok := f.Object(prefix, cred, "response")
	if !ok {
		return
	}
	rp := jsonbody.Pointer(prefix, "response")
	f.Only(rp, resp, "clientDataJSON", "attestationObject", "authenticatorData", "transports", "publicKey", "publicKeyAlgorithm")
	b64Field(f, rp, resp, "clientDataJSON", true, 0, 4096)
	b64Field(f, rp, resp, "attestationObject", true, 0, 16384)
	b64Field(f, rp, resp, "authenticatorData", false, 0, 16384)
	b64Field(f, rp, resp, "publicKey", false, 0, 2048)
	if _, ok := resp["publicKeyAlgorithm"]; ok {
		f.Int(rp, resp, "publicKeyAlgorithm", -1<<31, 1<<31-1)
	}
	if v, ok := resp["transports"]; ok {
		list, isArray := v.([]any)
		seen := []string{}
		valid := isArray && len(list) <= 8
		for _, t := range list {
			s, isString := t.(string)
			if !isString || !slices.Contains(knownTransports, s) || slices.Contains(seen, s) {
				valid = false
				break
			}
			seen = append(seen, s)
		}
		if !valid {
			f.Add(jsonbody.Pointer(rp, "transports"), apierrors.ValidationFailed)
		}
	}
}

// challengeAndCredential reads challenge_id and the credential object;
// check validates the credential's members.
func challengeAndCredential(f *jsonbody.Fields, obj jsonbody.Object, check func(*jsonbody.Fields, string, jsonbody.Object)) (string, []byte) {
	id, ok := f.String("", obj, "challenge_id", true)
	if ok && (len(id) > 64 || !challengeIDPattern.MatchString(id) || !ids.Valid(ids.WebAuthnChallenge, id)) {
		f.Add("/challenge_id", apierrors.ValidationFailed)
	}
	cred, ok := f.Object("", obj, "credential")
	if !ok {
		return id, nil
	}
	check(f, "/credential", cred)
	raw, err := json.Marshal(cred)
	if err != nil {
		f.Add("/credential", apierrors.ValidationFailed)
		return id, nil
	}
	return id, raw
}

// ParseWebAuthnAssertion reads a WebAuthnAssertion strictly (S-07): the
// challenge ID and the AuthenticationResponseJSON, re-encoded for the
// library.
func ParseWebAuthnAssertion(obj jsonbody.Object) (challengeID string, credential []byte, err error) {
	var f jsonbody.Fields
	f.Only("", obj, "challenge_id", "credential")
	challengeID, credential = challengeAndCredential(&f, obj, assertionCredential)
	if err := f.Err(); err != nil {
		return "", nil, err
	}
	return challengeID, credential, nil
}

// ParsePasskeyRegistration reads a PasskeyRegistration strictly (S-07):
// the challenge ID, the RegistrationResponseJSON and the name (1–64
// characters, no NUL).
func ParsePasskeyRegistration(obj jsonbody.Object) (challengeID string, credential []byte, name string, err error) {
	var f jsonbody.Fields
	f.Only("", obj, "challenge_id", "credential", "name")
	challengeID, credential = challengeAndCredential(&f, obj, registrationCredential)
	name = passkeyName(&f, obj)
	if err := f.Err(); err != nil {
		return "", nil, "", err
	}
	return challengeID, credential, name, nil
}

// ParsePasskeyRename reads a PasskeyRename strictly.
func ParsePasskeyRename(obj jsonbody.Object) (string, error) {
	var f jsonbody.Fields
	f.Only("", obj, "name")
	name := passkeyName(&f, obj)
	if err := f.Err(); err != nil {
		return "", err
	}
	return name, nil
}

func passkeyName(f *jsonbody.Fields, obj jsonbody.Object) string {
	name, ok := f.String("", obj, "name", true)
	if ok && !auth.ValidPasskeyName(name) {
		f.Add("/name", apierrors.ValidationFailed)
	}
	return name
}

// parseSudoPasskey checks the passkey members of a SudoRequest (method
// passkey: challenge_id and credential, nothing else).
func parseSudoPasskey(f *jsonbody.Fields, obj jsonbody.Object) (string, []byte) {
	for _, other := range []string{"password", "code"} {
		if _, ok := obj[other]; ok {
			f.Add(jsonbody.Pointer("", other), apierrors.ValidationFailed)
		}
	}
	return challengeAndCredential(f, obj, assertionCredential)
}

func requestOptions(o *protocol.PublicKeyCredentialRequestOptions) openapi.WebAuthnRequestOptionsJSON {
	rpID, timeout := o.RelyingPartyID, o.Timeout
	uv := openapi.WebAuthnUserVerification(o.UserVerification)
	out := openapi.WebAuthnRequestOptionsJSON{Challenge: o.Challenge.String(), RpId: &rpID, Timeout: &timeout, UserVerification: &uv}
	if len(o.AllowedCredentials) > 0 {
		list := credentialDescriptors(o.AllowedCredentials)
		out.AllowCredentials = &list
	}
	return out
}

func credentialDescriptors(in []protocol.CredentialDescriptor) []openapi.WebAuthnCredentialDescriptor {
	out := make([]openapi.WebAuthnCredentialDescriptor, 0, len(in))
	for _, d := range in {
		cd := openapi.WebAuthnCredentialDescriptor{Id: d.CredentialID.String(), Type: openapi.WebAuthnCredentialDescriptorTypePublicKey}
		if len(d.Transport) > 0 {
			t := make([]string, 0, len(d.Transport))
			for _, x := range d.Transport {
				t = append(t, string(x))
			}
			cd.Transports = &t
		}
		out = append(out, cd)
	}
	return out
}

func creationOptions(o *protocol.PublicKeyCredentialCreationOptions) openapi.WebAuthnCreationOptionsJSON {
	out := openapi.WebAuthnCreationOptionsJSON{Challenge: o.Challenge.String()}
	out.Rp.Id, out.Rp.Name = o.RelyingParty.ID, o.RelyingParty.Name
	if handle, ok := o.User.ID.(protocol.URLEncodedBase64); ok {
		out.User.Id = handle.String()
	}
	out.User.Name, out.User.DisplayName = o.User.Name, o.User.DisplayName
	for _, p := range o.Parameters {
		out.PubKeyCredParams = append(out.PubKeyCredParams, struct {
			Alg  int                                                     `json:"alg"`
			Type openapi.WebAuthnCreationOptionsJSONPubKeyCredParamsType `json:"type"`
		}{Alg: int(p.Algorithm), Type: openapi.WebAuthnCredentialParameterTypePublicKey})
	}
	timeout := o.Timeout
	out.Timeout = &timeout
	if len(o.CredentialExcludeList) > 0 {
		list := credentialDescriptors(o.CredentialExcludeList)
		out.ExcludeCredentials = &list
	}
	att := openapi.WebAuthnAttestationNone
	out.Attestation = &att
	rk := openapi.WebAuthnCreationOptionsJSONAuthenticatorSelectionResidentKey(o.AuthenticatorSelection.ResidentKey)
	uv := openapi.WebAuthnUserVerification(o.AuthenticatorSelection.UserVerification)
	out.AuthenticatorSelection = &struct {
		AuthenticatorAttachment *openapi.WebAuthnCreationOptionsJSONAuthenticatorSelectionAuthenticatorAttachment `json:"authenticatorAttachment,omitempty"`
		RequireResidentKey      *bool                                                                             `json:"requireResidentKey,omitempty"`
		ResidentKey             *openapi.WebAuthnCreationOptionsJSONAuthenticatorSelectionResidentKey             `json:"residentKey,omitempty"`
		UserVerification        *openapi.WebAuthnUserVerification                                                 `json:"userVerification,omitempty"`
	}{RequireResidentKey: o.AuthenticatorSelection.RequireResidentKey, ResidentKey: &rk, UserVerification: &uv}
	return out
}

func writeAssertionOptions(w http.ResponseWriter, o *auth.PasskeyOptions) {
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.WebAuthnAssertionOptions{
		ChallengeId: o.ChallengeID, ExpiresAt: o.ExpiresAt.UTC(), PublicKey: requestOptions(o.Request),
	})
}

func writeRegistrationOptions(w http.ResponseWriter, o *auth.PasskeyOptions) {
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.WebAuthnRegistrationOptions{
		ChallengeId: o.ChallengeID, ExpiresAt: o.ExpiresAt.UTC(), PublicKey: creationOptions(o.Creation),
	})
}

func passkeyJSON(p auth.Passkey) openapi.Passkey {
	out := openapi.Passkey{
		Id: p.ID, Name: p.Name, CreatedAt: p.CreatedAt.UTC(), BackupEligible: p.BackupEligible, BackupState: p.BackupState, Suspect: p.Suspect,
	}
	out.RequiresReregistration = &p.RequiresReregistration
	if p.LastUsedAt != nil {
		t := p.LastUsedAt.UTC()
		out.LastUsedAt = &t
	}
	return out
}

// readAssertion reads and parses a WebAuthnAssertion body.
func readAssertion(r *http.Request) (string, []byte, error) {
	obj, err := jsonbody.Read(r)
	if err != nil {
		return "", nil, err
	}
	return ParseWebAuthnAssertion(obj)
}

// readRegistration reads and parses a PasskeyRegistration body.
func readRegistration(r *http.Request) (string, []byte, string, error) {
	obj, err := jsonbody.Read(r)
	if err != nil {
		return "", nil, "", err
	}
	return ParsePasskeyRegistration(obj)
}

// BeginPasskeyLogin implements POST /api/client/auth/passkey/options.
func (h *Handlers) BeginPasskeyLogin(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	o, err := h.svc.BeginPasskeyLogin(r.Context(), browserBinding(w, r), client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeAssertionOptions(w, o)
}

// FinishPasskeyLogin implements POST /api/client/auth/passkey/verify.
func (h *Handlers) FinishPasskeyLogin(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	id, cred, err := readAssertion(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.FinishPasskeyLogin(r.Context(), auth.PasskeyLoginInput{
		ChallengeID: id, Credential: cred, Browser: presentedBrowser(r), Client: client(r), Presented: cookieToken(r),
	})
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeLoginResult(w, r, res)
}

// BeginMfaPasskey implements POST /api/client/auth/mfa/passkey/options.
func (h *Handlers) BeginMfaPasskey(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	o, err := h.svc.BeginMfaPasskey(r.Context(), sess, browserBinding(w, r), client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeAssertionOptions(w, o)
}

// VerifyMfaPasskey implements POST /api/client/auth/mfa/passkey/verify.
func (h *Handlers) VerifyMfaPasskey(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	id, cred, err := readAssertion(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.VerifyMfaPasskey(r.Context(), sess, id, cred, presentedBrowser(r), client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeLoginResult(w, r, res)
}

// BeginSudoPasskey implements POST /api/client/auth/sudo/passkey/options;
// the assertion finishes through POST /api/client/auth/sudo (method
// passkey).
func (h *Handlers) BeginSudoPasskey(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	o, err := h.svc.BeginSudoPasskey(r.Context(), sess, browserBinding(w, r), client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeAssertionOptions(w, o)
}

// BeginSetupPasskey implements POST /api/client/auth/setup/passkey/options.
func (h *Handlers) BeginSetupPasskey(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	o, err := h.svc.BeginSetupPasskey(r.Context(), sess, browserBinding(w, r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeRegistrationOptions(w, o)
}

// FinishSetupPasskey implements POST /api/client/auth/setup/passkey.
func (h *Handlers) FinishSetupPasskey(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	id, cred, name, err := readRegistration(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.FinishSetupPasskey(r.Context(), sess, auth.PasskeyRegistrationInput{
		ChallengeID: id, Credential: cred, Name: name, Browser: presentedBrowser(r), Client: client(r),
	})
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeSetupCompleted(w, res)
}

// ListPasskeys implements GET /api/client/account/passkeys.
func (h *Handlers) ListPasskeys(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	list, err := h.svc.ListPasskeys(r.Context(), sess)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.PasskeyList{Data: make([]openapi.Passkey, 0, len(list))}
	for _, p := range list {
		out.Data = append(out.Data, passkeyJSON(p))
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, out)
}

// BeginPasskeyRegistration implements POST
// /api/client/account/passkeys/options.
func (h *Handlers) BeginPasskeyRegistration(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	o, err := h.svc.BeginPasskeyRegistration(r.Context(), sess, browserBinding(w, r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeRegistrationOptions(w, o)
}

// RegisterPasskey implements POST /api/client/account/passkeys.
func (h *Handlers) RegisterPasskey(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	id, cred, name, err := readRegistration(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	p, codes, err := h.svc.RegisterPasskey(r.Context(), sess, auth.PasskeyRegistrationInput{
		ChallengeID: id, Credential: cred, Name: name, Browser: presentedBrowser(r), Client: client(r),
	})
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusCreated, openapi.PasskeyRegistered{Passkey: passkeyJSON(p), RecoveryCodes: recoveryCodes(codes)})
}

// validPasskeyID answers 422 for a malformed path ID.
func (h *Handlers) validPasskeyID(w http.ResponseWriter, r *http.Request, id string) bool {
	if !ids.Valid(ids.Passkey, id) {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/passkey_id", apierrors.ValidationFailed)))
		return false
	}
	return true
}

// RenamePasskey implements PATCH /api/client/account/passkeys/{passkey_id}.
func (h *Handlers) RenamePasskey(w http.ResponseWriter, r *http.Request, passkeyID openapi.PasskeyID) {
	sess, ok := h.mfaSession(w, r)
	if !ok || !h.validPasskeyID(w, r, passkeyID) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	name, err := ParsePasskeyRename(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	p, err := h.svc.RenamePasskey(r.Context(), sess, passkeyID, name, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, passkeyJSON(p))
}

// DeletePasskey implements DELETE /api/client/account/passkeys/{passkey_id}.
func (h *Handlers) DeletePasskey(w http.ResponseWriter, r *http.Request, passkeyID openapi.PasskeyID) {
	sess, ok := h.mfaSession(w, r)
	if !ok || !h.validPasskeyID(w, r, passkeyID) {
		return
	}
	if err := h.svc.DeletePasskey(r.Context(), sess, passkeyID, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
