//go:build linux || darwin

package sftp

import (
	"context"
	"crypto/rsa"
	"errors"
	"net/netip"
	"slices"

	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0009 D21 bounds of a client key.
const (
	MaxKeyBlob = 16 << 10 // SSH wire-format public key, 16 KiB
	minRSABits = 2048
	maxRSABits = 16384
)

// keyTypes are the client key types of SPEC-0009 D21. Certificates, DSA and
// every other type are refused locally.
var keyTypes = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSA,
	ssh.KeyAlgoSKED25519, ssh.KeyAlgoSKECDSA256,
}

// pubKeyAuthAlgorithms is ServerConfig.PublicKeyAuthAlgorithms (SPEC-0009
// D67): the key types of D21 with RSA only as rsa-sha2-256/512, so x/crypto
// refuses SHA-1 ("ssh-rsa") signatures before any callback runs.
var pubKeyAuthAlgorithms = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512,
	ssh.KeyAlgoSKED25519, ssh.KeyAlgoSKECDSA256,
}

var (
	errKeyRefused   = errors.New("sftp: client key type or size not accepted")
	errInvalidGrant = errors.New("sftp: panel grant does not match the credential")
)

// acceptableKey is the local approval of SPEC-0009 D21/D67: an allowed type,
// at most MaxKeyBlob bytes, RSA with 2048–16384 bits. It never depends on the
// username, so a key probe reveals nothing about accounts.
func acceptableKey(key ssh.PublicKey) error {
	if key == nil || !slices.Contains(keyTypes, key.Type()) || len(key.Marshal()) > MaxKeyBlob {
		return errKeyRefused
	}
	if key.Type() != ssh.KeyAlgoRSA {
		return nil
	}
	ck, ok := key.(ssh.CryptoPublicKey)
	if !ok {
		return errKeyRefused
	}
	rk, ok := ck.CryptoPublicKey().(*rsa.PublicKey)
	if !ok || rk.N == nil || rk.N.BitLen() < minRSABits || rk.N.BitLen() > maxRSABits {
		return errKeyRefused
	}
	return nil
}

// acceptableSignature reports whether sigAlgo is a D67 signature algorithm
// for a key of keyType; RSA SHA-1 ("ssh-rsa") never is.
func acceptableSignature(keyType, sigAlgo string) bool {
	if !slices.Contains(pubKeyAuthAlgorithms, sigAlgo) {
		return false
	}
	if keyType == ssh.KeyAlgoRSA {
		return sigAlgo == ssh.KeyAlgoRSASHA256 || sigAlgo == ssh.KeyAlgoRSASHA512
	}
	return sigAlgo == keyType
}

// connAuth is the authentication state of one connection. x/crypto runs the
// callbacks of a connection sequentially, so it needs no lock. Password and
// verified-key attempts share one budget of MaxAuthAttempts panel calls
// (SPEC-0009 D22: key failures count like passwords).
type connAuth struct {
	s        *Server
	ctx      context.Context
	clientIP netip.Addr
	attempts int
	grant    Grant
	granted  bool
}

func (a *connAuth) config() *ssh.ServerConfig {
	cfg := &ssh.ServerConfig{
		Config:                    ssh.Config{KeyExchanges: keyExchanges, Ciphers: ciphers, MACs: macs},
		ServerVersion:             serverVersion,
		MaxAuthTries:              a.s.lim.MaxAuthAttempts,
		PublicKeyAuthAlgorithms:   pubKeyAuthAlgorithms,
		PasswordCallback:          a.password,
		PublicKeyCallback:         a.publicKey,
		VerifiedPublicKeyCallback: a.verifiedKey,
	}
	if a.s.keyOnly() {
		cfg.PasswordCallback = nil // clients are not even offered the method
	}
	cfg.AddHostKey(a.s.cfg.HostKey)
	return cfg
}

// password checks one password attempt with the panel.
func (a *connAuth) password(meta ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
	a.attempts++
	pw := secret.FromBytes(password)
	clear(password)
	if a.attempts > a.s.lim.MaxAuthAttempts || a.granted {
		return nil, ErrAuthFailed
	}
	user, serverID, ok := splitUsername(meta.User())
	if !ok {
		return nil, ErrAuthFailed // no panel call (§ 5.3)
	}
	if a.s.keyOnly() { // switched on after the handshake began
		a.s.refusePassword(a.clientIP, serverID)
		return nil, ErrAuthFailed
	}
	actx, cancel := context.WithTimeout(a.ctx, a.s.lim.HandshakeTimeout)
	defer cancel()
	g, err := a.s.auth.Authenticate(actx, Credentials{Username: user, ServerID: serverID, Password: pw, ClientIP: a.clientIP})
	if err == nil && (g.AuthMethod != AuthPassword || g.SSHKeyID != "" || g.KeyFingerprint != "") {
		err = errInvalidGrant
	}
	return a.accept(g, err, serverID, AuthPassword, "")
}

// publicKey is the local approval of SPEC-0009 D67: no panel call, no
// attempt counted, the same answer for every user.
func (a *connAuth) publicKey(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
	if err := acceptableKey(key); err != nil {
		return nil, ErrAuthFailed
	}
	return &ssh.Permissions{}, nil
}

// verifiedKey runs only after x/crypto verified the client's signature over
// the session ID for a key publicKey approved (SPEC-0009 D42, D67); only
// then is the panel asked.
func (a *connAuth) verifiedKey(meta ssh.ConnMetadata, key ssh.PublicKey, _ *ssh.Permissions, sigAlgo string) (*ssh.Permissions, error) {
	a.attempts++
	if a.attempts > a.s.lim.MaxAuthAttempts || a.granted {
		return nil, ErrAuthFailed
	}
	if acceptableKey(key) != nil || !acceptableSignature(key.Type(), sigAlgo) {
		return nil, ErrAuthFailed
	}
	user, serverID, ok := splitUsername(meta.User())
	if !ok {
		return nil, ErrAuthFailed // no panel call (§ 5.3)
	}
	fp := ssh.FingerprintSHA256(key)
	actx, cancel := context.WithTimeout(a.ctx, a.s.lim.HandshakeTimeout)
	defer cancel()
	g, err := a.s.auth.AuthenticateKey(actx, KeyCredentials{Username: user, ServerID: serverID, KeyType: key.Type(), KeyBlob: key.Marshal(), Fingerprint: fp, ClientIP: a.clientIP})
	if err == nil && (g.AuthMethod != AuthPublicKey || !ids.Valid(ids.SSHKey, g.SSHKeyID) || g.KeyFingerprint != fp) {
		err = errInvalidGrant
	}
	return a.accept(g, err, serverID, AuthPublicKey, fp)
}

// accept keeps a valid grant for the named server; everything else fails
// with the same answer.
func (a *connAuth) accept(g Grant, err error, serverID string, method AuthMethod, fp string) (*ssh.Permissions, error) {
	if err != nil || g.ServerID != serverID || !ids.Valid(ids.User, g.UserID) {
		// key_fingerprint is empty for passwords; the key blob is never logged.
		a.s.logger.Info("sftp authentication failed", "client_ip", a.clientIP.String(), "server_id", serverID, "auth_method", method.String(), "key_fingerprint", fp, "reason", authReason(err))
		return nil, ErrAuthFailed
	}
	a.grant, a.granted = g, true
	return &ssh.Permissions{}, nil
}
