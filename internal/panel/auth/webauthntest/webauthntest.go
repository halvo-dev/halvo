// Package webauthntest is a test-only software authenticator for the
// passkey tests (SPEC-0009 AC-08; go-webauthn v0.18.2 ships none): ES256
// P-256 keys, `none` attestation, CBOR authenticator data via
// github.com/fxamacker/cbor, an adjustable sign count and adjustable UV,
// BE and BS flags. It answers the options the panel returns exactly as
// navigator.credentials would (RegistrationResponseJSON and
// AuthenticationResponseJSON, base64url fields), and every part of a
// response can be tampered with for the negative cases.
//
// It is never wired into the panel; only tests import it.
package webauthntest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/fxamacker/cbor/v2"
)

// Authenticator flags (WebAuthn § 6.1).
const (
	flagUP = 0x01
	flagUV = 0x04
	flagBE = 0x08
	flagBS = 0x10
	flagAT = 0x40
)

var b64 = base64.RawURLEncoding

// Authenticator is a software authenticator holding discoverable
// credentials of one RP ID, answering for one origin.
type Authenticator struct {
	// RPID and Origin are what the authenticator and the "browser" claim:
	// the rpIdHash of the authenticator data and the origin of the client
	// data.
	RPID   string
	Origin string
	// AAGUID is the authenticator model (zero for none attestation).
	AAGUID [16]byte

	mu    sync.Mutex
	creds []*Credential
}

// Credential is one discoverable credential. Its fields are the knobs of
// the negative cases: the next assertion signs Counter (after adding Step)
// with the given flags.
type Credential struct {
	ID         []byte
	UserHandle []byte
	Key        *ecdsa.PrivateKey
	// Counter is the sign count of the last response; each assertion first
	// adds Step (0: an authenticator without a counter).
	Counter uint32
	Step    uint32
	// UV, BE and BS are the flags of the next response.
	UV, BE, BS bool
}

// New returns an authenticator for rpID answering as origin.
func New(rpID, origin string) *Authenticator {
	return &Authenticator{RPID: rpID, Origin: origin}
}

// Tweak changes one response for a negative case; the zero value changes
// nothing.
type Tweak struct {
	// Origin, RPID, Type and Challenge replace the client data's origin,
	// the authenticator data's rpIdHash input, the client data's type and
	// challenge.
	Origin, RPID, Type, Challenge string
	// NoUV clears UV for this response.
	NoUV bool
	// CorruptSignature flips a bit of the signature.
	CorruptSignature bool
	// UserHandle replaces the user handle of an assertion.
	UserHandle []byte
	// Format replaces the attestation format (with an empty statement).
	Format string
}

// Credentials returns the stored credentials.
func (a *Authenticator) Credentials() []*Credential {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*Credential(nil), a.creds...)
}

type creationOptions struct {
	Challenge string `json:"challenge"`
	RP        struct {
		ID string `json:"id"`
	} `json:"rp"`
	User struct {
		ID string `json:"id"`
	} `json:"user"`
}

type requestOptions struct {
	Challenge        string `json:"challenge"`
	RPID             string `json:"rpId"`
	AllowCredentials []struct {
		ID string `json:"id"`
	} `json:"allowCredentials"`
}

// Create answers creation options (the public_key member of
// WebAuthnRegistrationOptions, as JSON or a decoded value) with a new
// credential: UV and BE/BS as given, the counter starting at counter with
// the given step. It returns the RegistrationResponseJSON and the
// credential.
func (a *Authenticator) Create(options any, uv, be, bs bool, counter, step uint32, tw Tweak) (map[string]any, *Credential, error) {
	var o creationOptions
	if err := decode(options, &o); err != nil {
		return nil, nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	handle, err := b64.DecodeString(o.User.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("webauthntest: user handle: %w", err)
	}
	id := make([]byte, 32)
	_, _ = rand.Read(id) // crypto/rand.Read never returns an error
	c := &Credential{ID: id, UserHandle: handle, Key: key, Counter: counter, Step: step, UV: uv, BE: be, BS: bs}

	cose, err := coseKey(&key.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	rpID := firstNonEmpty(tw.RPID, a.RPID, o.RP.ID)
	auth := authData(rpID, c.flags(tw)|flagAT, counter)
	auth = append(auth, a.AAGUID[:]...)
	auth = binary.BigEndian.AppendUint16(auth, uint16(len(id))) //nolint:gosec // 32 bytes
	auth = append(auth, id...)
	auth = append(auth, cose...)

	format := firstNonEmpty(tw.Format, "none")
	att, err := encMode().Marshal(map[string]any{"fmt": format, "attStmt": map[string]any{}, "authData": auth})
	if err != nil {
		return nil, nil, err
	}
	cdj := a.clientData(firstNonEmpty(tw.Type, "webauthn.create"), firstNonEmpty(tw.Challenge, o.Challenge), tw)
	a.mu.Lock()
	a.creds = append(a.creds, c)
	a.mu.Unlock()
	return map[string]any{
		"id": b64.EncodeToString(id), "rawId": b64.EncodeToString(id), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON": b64.EncodeToString(cdj), "attestationObject": b64.EncodeToString(att),
			"transports": []any{"internal", "hybrid"},
		},
		"authenticatorAttachment": "platform", "clientExtensionResults": map[string]any{},
	}, c, nil
}

// Get answers request options with cred (nil: the first credential the
// options allow, or the first one for a usernameless request): the counter
// advances by the credential's step first. It returns the
// AuthenticationResponseJSON.
func (a *Authenticator) Get(options any, cred *Credential, tw Tweak) (map[string]any, error) {
	var o requestOptions
	if err := decode(options, &o); err != nil {
		return nil, err
	}
	if cred == nil {
		cred = a.pick(o)
	}
	if cred == nil {
		return nil, errors.New("webauthntest: no credential for these options")
	}
	a.mu.Lock()
	cred.Counter += cred.Step
	counter := cred.Counter
	a.mu.Unlock()
	rpID := firstNonEmpty(tw.RPID, a.RPID, o.RPID)
	auth := authData(rpID, cred.flags(tw), counter)
	cdj := a.clientData(firstNonEmpty(tw.Type, "webauthn.get"), firstNonEmpty(tw.Challenge, o.Challenge), tw)
	h := sha256.Sum256(cdj)
	digest := sha256.Sum256(append(append([]byte(nil), auth...), h[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, cred.Key, digest[:])
	if err != nil {
		return nil, err
	}
	if tw.CorruptSignature {
		sig[len(sig)-1] ^= 0x01
	}
	handle := cred.UserHandle
	if tw.UserHandle != nil {
		handle = tw.UserHandle
	}
	return map[string]any{
		"id": b64.EncodeToString(cred.ID), "rawId": b64.EncodeToString(cred.ID), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON": b64.EncodeToString(cdj), "authenticatorData": b64.EncodeToString(auth),
			"signature": b64.EncodeToString(sig), "userHandle": b64.EncodeToString(handle),
		},
		"authenticatorAttachment": "platform", "clientExtensionResults": map[string]any{},
	}, nil
}

func (a *Authenticator) pick(o requestOptions) *Credential {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(o.AllowCredentials) == 0 {
		if len(a.creds) == 0 {
			return nil
		}
		return a.creds[0]
	}
	for _, allowed := range o.AllowCredentials {
		for _, c := range a.creds {
			if b64.EncodeToString(c.ID) == allowed.ID {
				return c
			}
		}
	}
	return nil
}

func (c *Credential) flags(tw Tweak) byte {
	f := byte(flagUP)
	if c.UV && !tw.NoUV {
		f |= flagUV
	}
	if c.BE {
		f |= flagBE
	}
	if c.BS {
		f |= flagBS
	}
	return f
}

func (a *Authenticator) clientData(typ, challenge string, tw Tweak) []byte {
	raw, _ := json.Marshal(map[string]any{ //nolint:errchkjson // strings and a bool
		"type": typ, "challenge": challenge, "origin": firstNonEmpty(tw.Origin, a.Origin), "crossOrigin": false,
	})
	return raw
}

func authData(rpID string, flags byte, counter uint32) []byte {
	h := sha256.Sum256([]byte(rpID))
	out := append([]byte(nil), h[:]...)
	out = append(out, flags)
	return binary.BigEndian.AppendUint32(out, counter)
}

// coseKey is the COSE_Key of an ES256 P-256 public key (RFC 9053).
func coseKey(pub *ecdsa.PublicKey) ([]byte, error) {
	raw, err := pub.Bytes() // 0x04 ‖ X ‖ Y
	if err != nil {
		return nil, err
	}
	return encMode().Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: raw[1:33], -3: raw[33:65]})
}

func encMode() cbor.EncMode {
	m, err := cbor.CTAP2EncOptions().EncMode()
	if err != nil {
		panic(err) // fixed options
	}
	return m
}

func decode(options any, into any) error {
	var raw []byte
	switch o := options.(type) {
	case []byte:
		raw = o
	case json.RawMessage:
		raw = o
	default:
		var err error
		if raw, err = json.Marshal(o); err != nil {
			return err
		}
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("webauthntest: options: %w", err)
	}
	return nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
