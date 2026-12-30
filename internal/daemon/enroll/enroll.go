// Package enroll persists node identity without exposing private keys to the panel.
package enroll

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
	"github.com/halvo/halvo/internal/shared/version"
)

// State contains only public enrollment metadata. The private key is a separate 0600 file.
type State struct {
	NodeID        string        `json:"node_id"`
	Epoch         uint64        `json:"enrollment_epoch"`
	Panel         string        `json:"panel_url"`
	PanelOrigin   string        `json:"panel_origin"`
	SigningKeys   tokens.KeySet `json:"signing_keys"`
	NodePublicKey []byte        `json:"node_public_key"`
	// PanelFingerprint is the pinned SHA-256 of the panel's certificate
	// (enroll --fingerprint, TASK-0186; FormatFingerprint), "" without a
	// pin. The certificate itself is PanelCertFile.
	PanelFingerprint string `json:"panel_fingerprint,omitempty"`
	// PanelCertificate is the pinned panel certificate Load read from
	// PanelCertFile; nil without a pin. The NodeLink client trusts it in
	// addition to the system roots.
	PanelCertificate *x509.Certificate `json:"-"`
}

// PanelCertFile is the pinned panel certificate in the state directory
// (PEM, 0644; SPEC-0012 D53), written by Enroll with a fingerprint.
const PanelCertFile = "panel.pem"

// Options configures enrollment. BeforeRename is a crash-injection seam for tests.
type Options struct {
	Dir   string
	Panel string
	Token secret.Secret
	// Fingerprint pins the panel's certificate: the SHA-256 of its DER
	// leaf (32 bytes; nil: the system roots decide).
	Fingerprint  []byte
	Dev          bool
	Force        bool
	BeforeRename func(string) error
}

// Error classes of Enroll (TASK-0186, audit J-02): node.sh tells them apart
// by halvod's exit code (ExitCode).
var (
	// ErrPanelUntrusted: the TLS handshake failed certificate
	// verification, so the token never reached the panel.
	ErrPanelUntrusted = errors.New("enroll: the panel certificate is not trusted; pass --fingerprint (shown on the node page)")
	// ErrFingerprintMismatch: the panel presented a certificate other than
	// the pinned one; the token never reached the panel.
	ErrFingerprintMismatch = errors.New("enroll: the panel's certificate does not match --fingerprint")
	// ErrTokenRejected: the panel refused the enrollment token.
	ErrTokenRejected = errors.New("enroll: the panel rejected the enrollment token (invalid, expired or used); request a new enrollment token on the node page")
)

// Exit codes of halvod enroll (ExitCode).
const (
	ExitFailed        = 1
	ExitUntrusted     = 3
	ExitTokenRejected = 4
)

// ExitCode maps an Enroll error to halvod's exit code: ExitUntrusted for a
// certificate that is not trusted or not the pinned one, ExitTokenRejected
// for a refused token, ExitFailed otherwise.
func ExitCode(err error) int {
	switch {
	case errors.Is(err, ErrPanelUntrusted), errors.Is(err, ErrFingerprintMismatch):
		return ExitUntrusted
	case errors.Is(err, ErrTokenRejected):
		return ExitTokenRejected
	default:
		return ExitFailed
	}
}

// FormatFingerprint renders a SHA-256 as the panel shows it: upper-case hex
// pairs separated by colons.
func FormatFingerprint(sum []byte) string {
	h := strings.ToUpper(hex.EncodeToString(sum))
	parts := make([]string, 0, len(h)/2)
	for i := 0; i+1 < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// ParseFingerprint reads a SHA-256 fingerprint: 64 hex digits, any case,
// colons allowed (the panel's and openssl's forms).
func ParseFingerprint(s string) ([]byte, error) {
	h := strings.ReplaceAll(s, ":", "")
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != sha256.Size || len(h) != 2*sha256.Size {
		return nil, errors.New("--fingerprint must be a SHA-256 fingerprint (64 hex digits, colons allowed)")
	}
	return b, nil
}

// CertificateFingerprint is the SHA-256 of a certificate's DER form.
func CertificateFingerprint(c *x509.Certificate) []byte {
	sum := sha256.Sum256(c.Raw)
	return sum[:]
}

// PinnedRoots trusts only the pinned leaf, never system roots or another
// certificate signed by the pinned certificate. Normal TLS hostname and
// validity verification still applies through safehttp.
func PinnedRoots(cert *x509.Certificate) *x509.CertPool {
	roots := x509.NewCertPool()
	roots.AddCertWithConstraint(cert, func(chain []*x509.Certificate) error {
		if len(chain) == 0 || !chain[0].Equal(cert) {
			return ErrFingerprintMismatch
		}
		return nil
	})
	return roots
}

// PresentedCertificate returns the leaf of a TLS verification failure in
// err's chain (nil for any other error).
func PresentedCertificate(err error) *x509.Certificate {
	var cve *tls.CertificateVerificationError
	if errors.As(err, &cve) && len(cve.UnverifiedCertificates) > 0 {
		return cve.UnverifiedCertificates[0]
	}
	return nil
}

// untrusted reports a TLS certificate verification failure in err's chain.
func untrusted(err error) bool {
	if PresentedCertificate(err) != nil {
		return true
	}
	var unknown x509.UnknownAuthorityError
	var host x509.HostnameError
	var invalid x509.CertificateInvalidError
	return errors.As(err, &unknown) || errors.As(err, &host) || errors.As(err, &invalid)
}

// ContractVersion is the NodeLink contract this daemon speaks (SPEC-0002 D28;
// v1.2 adds the SPEC-0003 revocation catch-up, SFTP info and RPCs; v1.3 the
// SPEC-0004 resource model, D27; v1.4 the SPEC-0005 core operations, D34;
// v1.5 backups, v1.6 console effects and database access, SPEC-0007 D25;
// v1.7 ActivityBatch/ActivityAck, SPEC-0008 D28; v1.8 AuthenticateSftpKey and
// the SFTP lease method fields, SPEC-0009 D29, D42, D74, and SPEC-0010's
// NodeSettings.sftp_read_only, D46; v1.9 the SPEC-0011 transfers and mounts
// for all of M6, D39; v1.10 the SPEC-0014 parity remainder, D55;
// v1.11 the TASK-0508 container settings and console tail; v1.12 the TASK-0509
// upload limit and SFTP settings; v1.13 what TASK-0510 to TASK-0513 added).
const ContractVersion = "v1.13"

// PreviousContractVersion is what the daemon speaks with a panel that does not
// know ContractVersion (link.Client). Every released panel accepts it. It is not
// v1.11, the version of the first daemons, because such a panel then leaves out
// the SFTP settings, and a node that allows keys only would take passwords.
const PreviousContractVersion = "v1.12"

func System() *daemonv1.SystemInfo {
	cpus := runtime.NumCPU()
	if cpus < 0 || cpus > 65536 {
		cpus = 0
	}
	info := &daemonv1.SystemInfo{Os: runtime.GOOS, Arch: runtime.GOARCH, CpuCount: uint32(cpus)}
	// D69: the panel refuses an enrollment below 2048 MiB of node RAM.
	if b, err := resources.ReadBounded(os.DirFS("/proc"), "meminfo"); err == nil {
		if total, _, err := resources.ParseMeminfo(b); err == nil {
			info.MemoryBytes = total
		}
	}
	return info
}

// Enroll writes the pending key durably before sending the enrollment
// request. With a fingerprint it first reads the panel's certificate in a
// TLS handshake through safehttp, refuses any other certificate than the
// pinned one, and then enrolls trusting exactly that certificate.
func Enroll(ctx context.Context, o Options) error {
	if !o.Force {
		if _, _, err := Load(o.Dir); err == nil {
			return errors.New("enroll: complete state exists; use --force to replace it")
		}
	}
	var pinned *x509.Certificate
	var roots *x509.CertPool
	if o.Fingerprint != nil {
		var err error
		if pinned, err = pinnedCertificate(ctx, o); err != nil {
			return err
		}
		roots = PinnedRoots(pinned)
	}
	client, err := safehttp.New(safehttp.Config{Authority: o.Panel, Dev: o.Dev, RootCAs: roots})
	if err != nil {
		return errors.New("enroll: invalid panel authority")
	}
	defer client.CloseIdleConnections()
	// SPEC-0012 D53: a missing state directory is created 0700; an existing
	// one keeps its mode and owner (halvod enroll checks it first).
	if err = os.MkdirAll(o.Dir, 0700); err != nil {
		return err
	}
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	privateKey := secret.FromBytes(key)
	if err = atomicWrite(o.Dir, "node.key.pending", privateKey.RevealBytes(), o.BeforeRename); err != nil {
		return err
	}
	rpc := daemonv1connect.NewEnrollLinkClient(connect.NewClient(connecthttp.NewTransport(client.Unary(), client.BaseURL(), connecthttp.WithReadMaxBytes(1<<20), connecthttp.WithSendMaxBytes(1<<20))))
	res, err := rpc.Enroll(ctx, &daemonv1.EnrollRequest{EnrollmentToken: o.Token.Reveal(), NodePublicKey: pub, Version: version.Version, ContractVersion: ContractVersion, System: System()})
	if err != nil {
		// A refused token or a refused certificate: the panel never
		// recorded this key, so the pending key goes.
		rejected := connect.CodeOf(err) == connect.CodeUnauthenticated || connect.CodeOf(err) == connect.CodeInvalidArgument
		notTrusted := untrusted(err)
		if rejected || notTrusted {
			if e := os.Remove(filepath.Join(o.Dir, "node.key.pending")); e != nil {
				return e
			}
			if e := syncDir(o.Dir); e != nil {
				return e
			}
		}
		switch {
		case notTrusted && pinned != nil:
			// The certificate changed after the pin check.
			if leaf := PresentedCertificate(err); leaf != nil {
				return fmt.Errorf("%w: the panel presents %s, not the pinned %s during enrollment; check the panel address and the fingerprint on the node page", ErrFingerprintMismatch, FormatFingerprint(CertificateFingerprint(leaf)), FormatFingerprint(CertificateFingerprint(pinned)))
			}
			return fmt.Errorf("%w: the panel presented another certificate during enrollment; check the panel address and the fingerprint on the node page", ErrFingerprintMismatch)
		case notTrusted:
			return ErrPanelUntrusted
		case rejected:
			return ErrTokenRejected
		}
		return errors.New("enroll: no answer from the panel, or its answer was lost; check the panel address and the network, then run the command again (if the node page shows the token as used, request a new one)")
	}
	if res == nil || !ids.Valid(ids.Node, res.GetNodeId()) || res.GetEnrollmentEpoch() == 0 || len(res.GetSigningKeys()) != 1 {
		return errors.New("enroll: invalid panel response")
	}
	keys := tokens.KeySet{}
	for _, k := range res.GetSigningKeys() {
		if k.GetKid() == "" || len(k.GetPublicKey()) != ed25519.PublicKeySize {
			return errors.New("enroll: invalid signing key")
		}
		keys[k.GetKid()] = ed25519.PublicKey(k.GetPublicKey())
	}
	if _, err = tokens.NewDataPathVerifier(res.GetNodeId(), keys, nil); err != nil {
		return err
	}
	// The origin must itself satisfy the configured outbound authority policy.
	origin, err := safehttp.New(safehttp.Config{Authority: res.GetPanelOrigin(), Dev: o.Dev})
	if err != nil {
		return errors.New("enroll: invalid panel origin")
	}
	origin.CloseIdleConnections()
	state := State{NodeID: res.GetNodeId(), Epoch: res.GetEnrollmentEpoch(), Panel: client.BaseURL(), PanelOrigin: res.GetPanelOrigin(), SigningKeys: keys, NodePublicKey: pub}
	// The pin is written (or a stale one removed) while node.key.pending
	// still exists, so a crash in between leaves a state Load refuses.
	if pinned != nil {
		state.PanelFingerprint = FormatFingerprint(CertificateFingerprint(pinned))
		block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pinned.Raw})
		if err = atomicWriteMode(o.Dir, PanelCertFile, block, 0644, o.BeforeRename); err != nil {
			return err
		}
	} else if err = os.Remove(filepath.Join(o.Dir, PanelCertFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err = atomicWrite(o.Dir, "node.json", b, o.BeforeRename); err != nil {
		return err
	}
	if o.BeforeRename != nil {
		if err = o.BeforeRename("node.key"); err != nil {
			return err
		}
	}
	if err = os.Rename(filepath.Join(o.Dir, "node.key.pending"), filepath.Join(o.Dir, "node.key")); err != nil {
		return err
	}
	return syncDir(o.Dir)
}

// pinnedCertificate reads the panel's leaf certificate through safehttp
// (the same authority policy as the enrollment request) with an empty
// root pool, so verification always fails and reports the presented
// chain; the leaf must hash to o.Fingerprint. Nothing is sent but the
// handshake: the request never leaves the client.
func pinnedCertificate(ctx context.Context, o Options) (*x509.Certificate, error) {
	if len(o.Fingerprint) != sha256.Size {
		return nil, errors.New("enroll: --fingerprint must be a SHA-256 fingerprint")
	}
	if !strings.HasPrefix(o.Panel, "https://") {
		return nil, errors.New("enroll: --fingerprint needs an https panel address")
	}
	probe, err := safehttp.New(safehttp.Config{Authority: o.Panel, Dev: o.Dev, RootCAs: x509.NewCertPool()})
	if err != nil {
		return nil, errors.New("enroll: invalid panel authority")
	}
	defer probe.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probe.BaseURL()+"/health/live", nil)
	if err != nil {
		return nil, err
	}
	res, err := probe.Unary().Do(req)
	if err == nil {
		_ = res.Body.Close()
		return nil, errors.New("enroll: the panel's certificate could not be read")
	}
	leaf := PresentedCertificate(err)
	if leaf == nil {
		return nil, fmt.Errorf("enroll: cannot read the panel's certificate; check the panel address and the network: %w", err)
	}
	if got := CertificateFingerprint(leaf); !bytes.Equal(got, o.Fingerprint) {
		return nil, fmt.Errorf("%w: the panel presents %s, not the pinned %s; check the panel address and the fingerprint on the node page", ErrFingerprintMismatch, FormatFingerprint(got), FormatFingerprint(o.Fingerprint))
	}
	return leaf, nil
}

// loadPanelCertificate reads the pinned certificate of state: exactly one
// PEM certificate whose SHA-256 is state.PanelFingerprint.
func loadPanelCertificate(dir string, state State) (*x509.Certificate, error) {
	b, err := boundedFile(dir, PanelCertFile, 16384)
	if err != nil {
		return nil, errors.New("enroll: the pinned panel certificate is missing or unreadable")
	}
	block, rest := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("enroll: invalid pinned panel certificate")
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errors.New("enroll: invalid pinned panel certificate")
	}
	if FormatFingerprint(CertificateFingerprint(c)) != state.PanelFingerprint {
		return nil, errors.New("enroll: the pinned panel certificate does not match node.json")
	}
	return c, nil
}

// Load fails closed for any partial commit, including old key + new metadata.
func Load(dir string) (State, secret.Secret, error) {
	if _, err := os.Stat(filepath.Join(dir, "node.key.pending")); err == nil {
		return State{}, secret.Secret{}, errors.New("enroll: incomplete enrollment; request a new token")
	} else if !errors.Is(err, os.ErrNotExist) {
		return State{}, secret.Secret{}, err
	}
	b, err := boundedFile(dir, "node.json", 16384)
	if err != nil {
		return State{}, secret.Secret{}, err
	}
	var state State
	if err = json.Unmarshal(b, &state); err != nil {
		return State{}, secret.Secret{}, errors.New("enroll: invalid state")
	}
	key, err := boundedFile(dir, "node.key", ed25519.PrivateKeySize)
	if err != nil {
		return State{}, secret.Secret{}, err
	}
	if len(key) != ed25519.PrivateKeySize || !ed25519.PublicKey(state.NodePublicKey).Equal(ed25519.PrivateKey(key).Public()) || state.Epoch == 0 || !ids.Valid(ids.Node, state.NodeID) {
		return State{}, secret.Secret{}, errors.New("enroll: inconsistent node identity")
	}
	if _, err = tokens.NewDataPathVerifier(state.NodeID, state.SigningKeys, nil); err != nil {
		return State{}, secret.Secret{}, err
	}
	state.PanelCertificate = nil
	if state.PanelFingerprint != "" {
		if state.PanelCertificate, err = loadPanelCertificate(dir, state); err != nil {
			return State{}, secret.Secret{}, err
		}
	}
	return state, secret.FromBytes(key), nil
}

func boundedFile(dir, name string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("enroll: state file exceeds limit")
	}
	return b, nil
}

func atomicWrite(dir, name string, data []byte, before func(string) error) error {
	return atomicWriteMode(dir, name, data, 0600, before)
}

func atomicWriteMode(dir, name string, data []byte, mode os.FileMode, before func(string) error) error {
	o := atomicfile.Options{Perm: mode}
	if before != nil {
		o.BeforeRename = func() error { return before(name) }
	}
	return atomicfile.WriteFile(filepath.Join(dir, name), data, o)
}

func syncDir(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}
