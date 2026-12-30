// Package infra is the nodes module (P-INFRA-01/02, SPEC-0001 § Behavior 3):
// node creation, one-time enrollment tokens, enrollment and re-enrollment
// with the enrollment epoch (D19), and the node's liveness.
package infra

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/store"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// Limits (SPEC-0001 § Limits).
const (
	EnrollmentTokenTTL = time.Hour
	// OnlineWindow: a node is online while its last Hello or heartbeat is
	// younger than this.
	OnlineWindow       = 45 * time.Second
	NodeNameMaxRunes   = 64
	PublicURLMaxBytes  = 255
	systemInfoMaxBytes = 255
)

// Node statuses of the API.
const (
	StatusPendingEnrollment = "pending_enrollment"
	StatusOnline            = "online"
	StatusOffline           = "offline"
)

var (
	// ErrNodeNotFound means the node does not exist.
	ErrNodeNotFound = problem.New(apierrors.NotFound, "The node does not exist.")
	// ErrEnrollmentInvalid is the one answer for an unknown, expired, used,
	// invalidated or malformed enrollment token.
	ErrEnrollmentInvalid = errors.New("infra: enrollment token invalid")
)

// Node is a daemon node.
type Node struct {
	ID         string
	Name       string
	PublicURL  string
	Epoch      int64
	EnrolledAt *time.Time
	LastSeenAt *time.Time
	// LastOutageStartedAt and LastOutageEndedAt hold the latest completed
	// outage (SPEC-0015 D36). An ongoing outage is derived at the HTTP read.
	LastOutageStartedAt *time.Time
	LastOutageEndedAt   *time.Time
	HelloSession        int64
	DaemonVersion       *string
	// UsernsRemap is SystemInfo.userns_remap of the last Hello; nil before
	// the first Hello (SPEC-0002 D29).
	UsernsRemap *bool
	// SftpPort and SftpHostKeyFingerprint are Hello.sftp of the last Hello;
	// nil before it and when the node reports SFTP disabled (SPEC-0003 D37).
	SftpPort               *int32
	SftpHostKeyFingerprint *string
	// ContractVersion is the contract version of the last Hello (or the
	// enrollment); nil before either.
	ContractVersion *string
	// DecommissionedAt is set by the decommission fence and cleared by the
	// next enrollment (SPEC-0006 D114).
	DecommissionedAt *time.Time
	// Profile holds the operator's panel-only fields (TASK-0536).
	Profile NodeProfile
	// Deployment is how the daemon is installed (DeploymentNative or
	// DeploymentImage) by its last Hello; nil until a v1.13 node reported it
	// (SPEC-0017 D14).
	Deployment *string
	// DockerMode is whether the node's Docker runs as root (DockerModeRoot or
	// DockerModeRootless) by its last Hello; nil until a v1.13 node reported it
	// (SPEC-0017 D15).
	DockerMode *string
}

// The values of Node.DockerMode.
const (
	DockerModeRoot     = "root"
	DockerModeRootless = "rootless"
)

// The values of Node.Deployment.
const (
	DeploymentNative = "native"
	DeploymentImage  = "image"
)

// ContractVersion is the current NodeLink version (TASK-0508: v1.11
// adds container settings and HTTP console tail). SPEC-0014 D55's v1.10
// introduced crash policy, IO
// weight, the file denylist, the runtime reports and the ini/xml/toml
// config parsers; SPEC-0011 D39's v1.9 was the one M6 version with
// transfers, mounts and the data-path TLS pin of D40; SPEC-0009 D74's v1.8 was the first with SFTP
// public-key grants and SPEC-0010's sftp_read_only; SPEC-0008 D28's v1.7 was the first with
// activity batches; SPEC-0007 D25's
// v1.6 was the first with console results and node settings
// pushes; SPEC-0006 D44's v1.5 was the first with backups, SPEC-0005 D34's v1.4 was
// the first with port bindings, SPEC-0004 D27's v1.3
// was the first with resource facts, SPEC-0003's v1.2 the first with
// revocations. There is no rolling
// compatibility in the pre-release (SPEC-0002 Q9) before M6; since
// SPEC-0012 D41 Hello also accepts PreviousContractVersion and refuses every
// other version, and a node whose last accepted version is older (a v1.1
// daemon from before the upgrade) is offline and cannot open its stream.
const ContractVersion = "v1.11"

// PreviousContractVersion is the previous contract minor (SPEC-0012 D41):
// panel first, nodes after. Its nodes receive v1.10 fields and the resolved
// legacy defaults (nodelink.ForContract, TASK-0508).
const PreviousContractVersion = "v1.10"

// UploadSFTPContractVersion is the first minor with the TASK-0509 upload
// and SFTP overrides. Accept it alongside the two established minors.
const UploadSFTPContractVersion = "v1.12"

// DeleteFilesContractVersion is the first minor with DeleteServerFiles
// (TASK-0511, TASK-0622). It is not negotiated yet: v1.13 joins
// SupportedContractVersions when all of its features are built, so no node
// supports the command until then.
const DeleteFilesContractVersion = "v1.13"

// DaemonSettingsContractVersion is the first minor with the daemon settings and
// the locks of single settings (TASK-0512, TASK-0539). It is not negotiated yet
// either.
const DaemonSettingsContractVersion = "v1.13"

// PullSettingsContractVersion is the first minor with the settings for remote
// pulls (TASK-0511, TASK-0692). It is not negotiated yet either.
const PullSettingsContractVersion = "v1.13"

// SupportedContractVersions lists the negotiated minors from newest to oldest.
var SupportedContractVersions = []string{UploadSFTPContractVersion, ContractVersion, PreviousContractVersion}

// SupportedContract reports whether the panel can negotiate v.
func SupportedContract(v string) bool { return slices.Contains(SupportedContractVersions, v) }

// Online reports whether the node was seen within OnlineWindow before now
// and its last Hello spoke a supported minor.
func (n Node) Online(now time.Time) bool {
	return n.Epoch > 0 && n.LastSeenAt != nil && now.Sub(*n.LastSeenAt) < OnlineWindow &&
		n.ContractVersion != nil && SupportedContract(*n.ContractVersion)
}

// Current reports whether the node knows the v1.11 fields (TASK-0508).
func (n Node) Current() bool {
	return n.knowsContract(ContractVersion)
}

// SupportsUploadSFTP reports whether the current enrollment negotiated a
// minor that carries the upload and SFTP settings. Enrollment alone does not.
func (n Node) SupportsUploadSFTP() bool {
	return n.LastSeenAt != nil && n.knowsContract(UploadSFTPContractVersion)
}

// SupportsDeleteFiles reports whether the current enrollment negotiated a
// minor with DeleteServerFiles. It is false for every node while
// SupportedContractVersions does not list DeleteFilesContractVersion.
func (n Node) SupportsDeleteFiles() bool {
	return n.LastSeenAt != nil && n.knowsContract(DeleteFilesContractVersion)
}

// SupportsDaemonSettings reports whether the current enrollment negotiated a
// minor with the daemon settings (TASK-0539).
func (n Node) SupportsDaemonSettings() bool {
	return n.LastSeenAt != nil && n.knowsContract(DaemonSettingsContractVersion)
}

// SupportsBridgeMTU reports whether the current enrollment negotiated a minor
// whose daemons bring the network of the servers to the MTU of the settings
// (TASK-0675).
func (n Node) SupportsBridgeMTU() bool {
	return n.LastSeenAt != nil && n.knowsContract(nodesettings.BridgeMTUContractVersion)
}

// SupportsPullSettings reports whether the current enrollment negotiated a
// minor with the settings for remote pulls (SPEC-0014 D78).
func (n Node) SupportsPullSettings() bool {
	return n.LastSeenAt != nil && n.knowsContract(PullSettingsContractVersion)
}

// SupportsBackupExports reports whether the node said in the last Hello of its
// enrollment that it builds exports for resumable backup downloads, in a minor
// that carries them (v1.13, SPEC-0006 D124).
func SupportsBackupExports(ctx context.Context, q db.DBTX, nodeID string) (bool, error) {
	var n Node
	var supports bool
	if err := q.QueryRow(ctx, `SELECT contract_version,supports_backup_exports FROM infra.nodes WHERE id=$1`, nodeID).Scan(&n.ContractVersion, &supports); err != nil {
		if db.IsNoRows(err) {
			return false, ErrNodeNotFound
		}
		return false, fmt.Errorf("infra: backup exports: %w", err)
	}
	return supports && n.knowsContract(DeleteFilesContractVersion), nil
}

// KnowsBackupExports reports whether the current enrollment negotiated a minor
// with the settings and messages for backup exports (v1.13, SPEC-0006 D124).
// Whether the node builds exports is another question: SupportsBackupExports.
func (n Node) KnowsBackupExports() bool {
	return n.LastSeenAt != nil && n.knowsContract(DeleteFilesContractVersion)
}

// EditorLimitContractVersion is the first minor with the editor limit of the
// panel (TASK-0691). It is not negotiated yet either.
const EditorLimitContractVersion = "v1.13"

// SupportsEditorLimit reports whether the current enrollment negotiated a minor
// that carries files.editor_max_bytes. Any other node reads up to 4 MiB.
func (n Node) SupportsEditorLimit() bool {
	return n.LastSeenAt != nil && n.knowsContract(EditorLimitContractVersion)
}

func (n Node) knowsContract(minimum string) bool {
	if n.ContractVersion == nil {
		return false
	}
	minor := slices.Index(SupportedContractVersions, *n.ContractVersion)
	return minor >= 0 && minor <= slices.Index(SupportedContractVersions, minimum)
}

// Supported reports whether the node's last Hello spoke a supported
// contract minor, so it knows
// every v1.9 command: transfers, UpdateDaemon, macvlan (SPEC-0012 D41,
// SPEC-0014 D55).
func (n Node) Supported() bool {
	return n.ContractVersion != nil && SupportedContract(*n.ContractVersion)
}

// Status is the API status of the node at now.
func (n Node) Status(now time.Time) string {
	switch {
	case n.Epoch == 0:
		return StatusPendingEnrollment
	case n.Online(now):
		return StatusOnline
	default:
		return StatusOffline
	}
}

// Enrollment is a freshly issued enrollment token and the command that uses
// it. Both are shown exactly once and never logged (S-13).
type Enrollment struct {
	Token     secret.Secret
	ExpiresAt time.Time
	Command   secret.Secret
	// PanelFingerprint is the SHA-256 of the panel's self-signed
	// certificate when the panel serves it for the panel URL's host ("" for
	// any other certificate); Command then pins it (TASK-0186, audit J-02).
	PanelFingerprint string
}

// PanelCertificate reports the certificate the panel's TLS listener serves
// (the tlsacme manager in production, TASK-0186).
type PanelCertificate interface {
	// SelfSignedFingerprintFor returns the fingerprint of the self-signed
	// certificate when a client that connects to host gets it, "" when it
	// gets another (an ACME) certificate.
	SelfSignedFingerprintFor(host string) string
}

// StreamCloser closes every NodeLink stream of a node (re-enrollment
// fencing, D19). The nodelink connection registry implements it.
type StreamCloser interface {
	CloseNode(nodeID string)
}

// Config configures the service.
type Config struct {
	// PanelURL is the panel's public URL (HALVO_PUBLIC_URL); the enrollment
	// command and the panel origin derive from it.
	PanelURL *url.URL
	// PanelURLSource reads app.public_url for each enrollment and Hello.
	PanelURLSource func() (*url.URL, error)
	PanelURLInTx   func(context.Context, db.DBTX) (*url.URL, error)
	// Dev allows plain http node URLs on loopback (D9).
	Dev bool
	// NodePeer opens the client of CheckNodeAddress; nil is
	// safehttp.PinnedPeer.
	NodePeer func(ctx context.Context, rawURL string, spki []byte) (NodePeer, error)
	// AddressRoots are the authorities CheckNodeAddress knows; nil is the
	// system's.
	AddressRoots *x509.CertPool
}

// Service is the infra module's public interface.
type Service struct {
	pool  *pgxpool.Pool
	clock clock.Clock
	// startedAt is process metadata: gaps predating this service instance
	// cannot establish a node outage while the panel was unavailable.
	startedAt          time.Time
	logger             *slog.Logger
	cfg                Config
	closer             StreamCloser
	enrollmentObserver interface {
		RotateNodeCredentialsTx(context.Context, pgx.Tx, string, int64) error
	}
	// recorder records admin:node.create and admin:node.enroll in their
	// transactions (SPEC-0008 D6); nil records nothing.
	recorder genactivity.Recorder
	// stats keeps the node samples of the last hour (SPEC-0014 D57).
	stats *Stats
	// runs are the node operations admins started (TASK-0581).
	runs *nodeRuns
	// cert is the panel's served certificate (nil: no automatic TLS, so
	// no pin; TASK-0186).
	cert atomic.Pointer[PanelCertificate]
	// originListeners run after a commit that changed the enrolled nodes'
	// origins (AddOriginsListener).
	originMu        sync.Mutex
	originListeners []func()
}

// AddOriginsListener registers fn, called after an enrollment or a node
// public URL change committed (the CSP snapshot of httpapi, TASK-0228).
// fn must not block.
func (s *Service) AddOriginsListener(fn func()) {
	s.originMu.Lock()
	defer s.originMu.Unlock()
	s.originListeners = append(s.originListeners, fn)
}

// NodeAddressChanged tells the listeners of AddOriginsListener that the public
// URL of a node changed with its data-path listener. Call it after the commit.
func (s *Service) NodeAddressChanged() { s.originsChanged() }

func (s *Service) originsChanged() {
	s.originMu.Lock()
	fns := slices.Clone(s.originListeners)
	s.originMu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// SetPanelCertificate wires the panel's TLS certificate source (serve with
// automatic TLS); the enrollment command then pins a self-signed
// certificate.
func (s *Service) SetPanelCertificate(c PanelCertificate) {
	if c == nil {
		s.cert.Store(nil)
		return
	}
	s.cert.Store(&c)
}

// panelFingerprint is the pin for an enrollment against panel: the
// self-signed fingerprint when the panel serves that certificate for
// panel's host, else "". It depends only on the URL it is given, not on
// where the panel URL comes from.
func (s *Service) panelFingerprint(panel *url.URL) string {
	c := s.cert.Load()
	if c == nil || panel == nil {
		return ""
	}
	return (*c).SelfSignedFingerprintFor(panel.Hostname())
}

// EnrollCommand is the halvod enroll command line for panel, an optional
// pin and the token.
func EnrollCommand(panel *url.URL, fingerprint, token string) string {
	cmd := "halvod enroll --panel " + panel.String()
	if fingerprint != "" {
		cmd += " --fingerprint " + fingerprint
	}
	return cmd + " --token " + token
}

// Stats returns the in-memory node sample store (SPEC-0014 D57).
func (s *Service) Stats() *Stats { return s.stats }

// SetRecorder wires the activity Recorder (set once at startup).
func (s *Service) SetRecorder(r genactivity.Recorder) { s.recorder = r }

func (s *Service) record(ctx context.Context, tx pgx.Tx, ev genactivity.Event) error {
	if s.recorder == nil {
		return nil
	}
	return s.recorder.Record(ctx, tx, ev)
}

// NewService returns the infra service.
func NewService(pool *pgxpool.Pool, clk clock.Clock, logger *slog.Logger, cfg Config) (*Service, error) {
	if cfg.PanelURL == nil || cfg.PanelURL.Host == "" {
		return nil, errors.New("infra: the panel public URL is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.NodePeer == nil {
		cfg.NodePeer = pinnedPeer
	}
	// Match the precision of PostgreSQL's last_seen_at and the write-side cutoff.
	startedAt := clk.Now().Truncate(time.Microsecond)
	return &Service{pool: pool, clock: clk, startedAt: startedAt, logger: logger, cfg: cfg, stats: NewStats(), runs: newNodeRuns(clk)}, nil
}

// SetStreamCloser wires the NodeLink registry (set once at startup).
func (s *Service) SetStreamCloser(c StreamCloser) { s.closer = c }

// SetEnrollmentObserver binds backup credential revocation at startup.
func (s *Service) SetEnrollmentObserver(o interface {
	RotateNodeCredentialsTx(context.Context, pgx.Tx, string, int64) error
}) {
	s.enrollmentObserver = o
}

// Now returns the service clock's time.
func (s *Service) Now() time.Time { return s.clock.Now() }

// StartedAt returns the startup boundary used to identify observed outages.
func (s *Service) StartedAt() time.Time { return s.startedAt }

// PanelOrigin is scheme://host[:port] of the panel URL.
func (s *Service) PanelOrigin() string {
	u, err := s.panelURL()
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (s *Service) panelURL() (*url.URL, error) {
	if s.cfg.PanelURLSource != nil {
		return s.cfg.PanelURLSource()
	}
	return s.cfg.PanelURL, nil
}

// ValidateNodeInput checks name and public_url and returns the normalized
// URL; field errors use JSON Pointers into the create body.
func (s *Service) ValidateNodeInput(name, publicURL string) (string, error) {
	in, err := s.checkIdentity(NodeIdentity{Name: &name, PublicURL: &publicURL})
	if err != nil {
		return "", err
	}
	return *in.PublicURL, nil
}

// checkIdentity checks the fields that are set and normalizes the URL.
func (s *Service) checkIdentity(in NodeIdentity) (NodeIdentity, error) {
	var fields []problem.FieldError
	if name := in.Name; name != nil {
		if n := utf8.RuneCountInString(*name); n < 1 || n > NodeNameMaxRunes || strings.TrimSpace(*name) == "" || hasControl(*name) {
			fields = append(fields, problem.Field("/name", apierrors.ValidationFailed))
		}
	}
	if in.PublicURL != nil {
		normalized, err := NormalizePublicURL(*in.PublicURL, s.cfg.Dev)
		if err != nil {
			fields = append(fields, problem.Field("/public_url", apierrors.ValidationFailed))
		}
		in.PublicURL = &normalized
	}
	if len(fields) > 0 {
		return NodeIdentity{}, problem.Validation(fields...)
	}
	return in, nil
}

// NormalizePublicURL checks a node data-path base URL: https (plain http
// only in dev mode on a loopback host), a host, no credentials, query,
// fragment or path, at most 255 bytes. The result has no trailing slash.
// It decides about new addresses only; a stored one is used as it is.
func NormalizePublicURL(raw string, dev bool) (string, error) {
	if len(raw) > PublicURLMaxBytes || hasControl(raw) {
		return "", errors.New("infra: public URL too long or not printable")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("infra: public URL must be scheme://host[:port]")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("infra: public URL must not have a path")
	}
	if !validHost(u.Hostname()) {
		return "", errors.New("infra: public URL host must be a DNS name or an IP address")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !dev || !loopbackHost(u.Hostname()) {
			return "", errors.New("infra: plain http only in dev mode on loopback")
		}
	default:
		return "", errors.New("infra: public URL must use https")
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", errors.New("infra: empty port") // an invalid CSP source
	}
	if port := u.Port(); port != "" {
		if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 || strconv.Itoa(p) != port {
			return "", errors.New("infra: invalid port")
		}
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

var dnsName = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// validHost accepts a DNS name or an IP literal; nothing that could break
// out of a CSP source or a command line. A name that ends in a number is an
// IPv4 address in another spelling for a browser (0xc0.0.2.1, 3221225985), so
// it is refused, like in safehttp.PinnedPeer.
func validHost(h string) bool {
	if _, err := netip.ParseAddr(h); err == nil {
		return !strings.Contains(h, "%") // no IPv6 zone
	}
	last := strings.ToLower(h[strings.LastIndexByte(h, '.')+1:])
	if strings.HasPrefix(last, "0x") || strings.Trim(last, "0123456789") == "" {
		return false
	}
	return len(h) <= 253 && dnsName.MatchString(h)
}

func loopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.Unmap().IsLoopback()
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
}

// CreateNode creates a node in pending_enrollment with its first
// enrollment token (one transaction).
func (s *Service) CreateNode(ctx context.Context, name, publicURL string) (Node, Enrollment, error) {
	return s.CreateNodeWith(ctx, name, publicURL, NodeProfileUpdate{})
}

// CreateNodeWith is CreateNode with the operator's fields (TASK-0536).
func (s *Service) CreateNodeWith(ctx context.Context, name, publicURL string, profile NodeProfileUpdate) (Node, Enrollment, error) {
	normalized, err := s.ValidateNodeInput(name, publicURL)
	if err != nil {
		return Node{}, Enrollment{}, err
	}
	if profile, err = profile.validate(); err != nil {
		return Node{}, Enrollment{}, err
	}
	panelURL, err := s.panelURL()
	if err != nil {
		return Node{}, Enrollment{}, err
	}
	now := s.clock.Now()
	node := Node{ID: ids.New(ids.Node), Name: name, PublicURL: normalized, Profile: profile.apply(NodeProfile{Public: true})}
	var enr Enrollment
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		_, err := q.CreateNode(ctx, store.CreateNodeParams{ID: node.ID, Name: name, PublicUrl: normalized, CreatedAt: now})
		if db.IsNoRows(err) {
			return problem.New(apierrors.Conflict, "A node with this name exists.")
		}
		if err != nil {
			return fmt.Errorf("infra: create node: %w", err)
		}
		if _, err := s.SetNodeProfileTx(ctx, tx, node.ID, profile); err != nil {
			return err
		}
		if enr, err = s.insertToken(ctx, q, node.ID, now, panelURL); err != nil {
			return err
		}
		// SPEC-0008 D5: the request's admin (authz.SubjectFrom) creates it.
		p, err := activity.Properties(genactivity.AdminNodeCreateProperties{Name: name})
		if err != nil {
			return err
		}
		return s.record(ctx, tx, activity.With(activity.Origin(ctx, authz.SubjectFrom(ctx)), genactivity.AdminNodeCreate, p,
			genactivity.Subject{Type: "node", ID: node.ID}))
	})
	if err != nil {
		return Node{}, Enrollment{}, err
	}
	return node, enr, nil
}

// IssueEnrollmentToken invalidates every unused token of the node and
// issues a new one (recovery and re-enrollment, § Behavior 3.5). Lock
// order: the node row, then its token rows.
func (s *Service) IssueEnrollmentToken(ctx context.Context, nodeID string) (Enrollment, error) {
	if !ids.Valid(ids.Node, nodeID) {
		return Enrollment{}, ErrNodeNotFound
	}
	panelURL, err := s.panelURL()
	if err != nil {
		return Enrollment{}, err
	}
	now := s.clock.Now()
	var enr Enrollment
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		if _, err := q.LockNode(ctx, nodeID); db.IsNoRows(err) {
			return ErrNodeNotFound
		} else if err != nil {
			return err
		}
		if _, err := q.InvalidateUnusedTokens(ctx, store.InvalidateUnusedTokensParams{Now: &now, NodeID: nodeID}); err != nil {
			return err
		}
		var err error
		enr, err = s.insertToken(ctx, q, nodeID, now, panelURL)
		return err
	})
	return enr, err
}

func (s *Service) insertToken(ctx context.Context, q *store.Queries, nodeID string, now time.Time, panelURL *url.URL) (Enrollment, error) {
	tok, err := tokens.GenerateOpaque(tokens.KindEnroll)
	if err != nil {
		return Enrollment{}, err
	}
	h := tokens.HashOpaque(tok)
	exp := now.Add(EnrollmentTokenTTL)
	if err := q.InsertEnrollmentToken(ctx, store.InsertEnrollmentTokenParams{
		TokenSha256: h[:], NodeID: nodeID, CreatedAt: now, ExpiresAt: exp,
	}); err != nil {
		return Enrollment{}, fmt.Errorf("infra: insert enrollment token: %w", err)
	}
	fp := s.panelFingerprint(panelURL)
	cmd := EnrollCommand(panelURL, fp, tok.Reveal())
	return Enrollment{Token: tok, ExpiresAt: exp, Command: secret.New(cmd), PanelFingerprint: fp}, nil
}

func fromRow(r store.GetNodeRow) Node {
	return Node{ID: r.ID, Name: r.Name, PublicURL: r.PublicUrl, Epoch: r.EnrollmentEpoch, EnrolledAt: r.EnrolledAt,
		LastSeenAt: r.LastSeenAt, HelloSession: r.HelloSession, DaemonVersion: r.DaemonVersion, UsernsRemap: r.UsernsRemap,
		SftpPort: r.SftpPort, SftpHostKeyFingerprint: r.SftpHostKeyFingerprint, ContractVersion: r.ContractVersion, DecommissionedAt: r.DecommissionedAt,
		LastOutageStartedAt: r.LastOutageStartedAt, LastOutageEndedAt: r.LastOutageEndedAt,
		Profile: NodeProfile{Description: r.Description, Public: r.Public, SftpAlias: r.SftpAlias,
			CPUCapacityPercent: r.CpuCapacityPercent, CPUOverallocationPercent: r.CpuOverallocationPercent},
		Deployment: r.Deployment, DockerMode: r.DockerMode}
}

// GetNode returns one node.
func (s *Service) GetNode(ctx context.Context, dbtx db.DBTX, nodeID string) (Node, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	if !ids.Valid(ids.Node, nodeID) {
		return Node{}, ErrNodeNotFound
	}
	r, err := store.New(dbtx).GetNode(ctx, nodeID)
	if db.IsNoRows(err) {
		return Node{}, ErrNodeNotFound
	}
	if err != nil {
		return Node{}, err
	}
	return fromRow(r), nil
}

// ListNodesIn returns up to limit nodes of scope with an ID greater than
// after, restricted in SQL; the only node list, so no admin caller can
// pick an unscoped one (authz.AllNodes for the CLI; SPEC-0010 D4, D27;
// authz.NodeFilterSQL).
func (s *Service) ListNodesIn(ctx context.Context, scope authz.NodeScope, after string, limit int) ([]Node, error) {
	return s.ListNodesTagged(ctx, scope, nil, after, limit)
}

// ListNodesTagged is ListNodesIn restricted to the nodes that carry every
// tag of tags (AND, SPEC-0014 D20); nil or empty tags restrict nothing.
func (s *Service) ListNodesTagged(ctx context.Context, scope authz.NodeScope, tags []string, after string, limit int) ([]Node, error) {
	filter, args := authz.NodeFilterSQL(scope, "id", 5)
	if tags == nil {
		tags = []string{}
	}
	rows, err := s.pool.Query(ctx, `SELECT id, name, public_url, enrollment_epoch, enrolled_at, last_seen_at, hello_session, daemon_version, userns_remap, sftp_port, sftp_host_key_fingerprint, contract_version, decommissioned_at, last_outage_started_at, last_outage_ended_at, description, public, sftp_alias, cpu_capacity_percent, cpu_overallocation_percent, deployment, docker_mode
FROM infra.nodes WHERE id > $1 AND `+filter+`
AND (SELECT count(*) FROM infra.node_tags t WHERE t.node_id = infra.nodes.id AND t.tag = ANY($3::text[])) = $4
ORDER BY id LIMIT $2`, append([]any{after, limit, tags, len(tags)}, args...)...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[store.ListNodesRow])
	if err != nil {
		return nil, err
	}
	out := make([]Node, 0, len(list))
	for _, r := range list {
		out = append(out, fromRow(store.GetNodeRow(r)))
	}
	return out, nil
}

// GetNodes returns the nodes with the given IDs, by ID.
func (s *Service) GetNodes(ctx context.Context, nodeIDs []string) (map[string]Node, error) {
	rows, err := store.New(s.pool).GetNodes(ctx, nodeIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Node, len(rows))
	for _, r := range rows {
		out[r.ID] = fromRow(store.GetNodeRow(r))
	}
	return out, nil
}

// LockNode takes the node row lock inside the caller's transaction (S-11,
// D26: server create counts and inserts under it). It is the mode of every
// transaction that changes the node row or counts rows of the node: it
// excludes every other LockNode and LockNodeShare, and FOR SHARE is what a
// transaction takes that inserts a row such a count reads.
//
// It is FOR NO KEY UPDATE, so it does not exclude the FOR KEY SHARE that a
// foreign key to the node takes. A stop, kill, reinstall or suspension holds
// its server row before it reaches the node that way; a caller of LockNode
// that waits for that server row would otherwise deadlock with it. Under
// LockNode such a row can therefore still appear: a caller that must not
// miss it locks the server rows (or the repository row of a lease), too.
func (s *Service) LockNode(ctx context.Context, tx pgx.Tx, nodeID string) error {
	if !ids.Valid(ids.Node, nodeID) {
		return ErrNodeNotFound
	}
	_, err := store.New(tx).LockNode(ctx, nodeID)
	if db.IsNoRows(err) {
		return ErrNodeNotFound
	}
	return err
}

// LockNodeExclusive is LockNode FOR UPDATE: it also keeps out every insert
// that references the node. Only a transaction that deletes the node row or
// changes its name (a unique key) uses it, because PostgreSQL takes that
// mode for the statement itself and the lock must not be upgraded. The
// caller never waits for a server row of the node while it holds it.
func (s *Service) LockNodeExclusive(ctx context.Context, tx pgx.Tx, nodeID string) error {
	if !ids.Valid(ids.Node, nodeID) {
		return ErrNodeNotFound
	}
	_, err := store.New(tx).LockNodeExclusive(ctx, nodeID)
	if db.IsNoRows(err) {
		return ErrNodeNotFound
	}
	return err
}

// NodeKey returns the current public key of an enrolled node and the
// enrollment epoch that key belongs to, read together from one row (the
// node assertion key lookup). A replaced key is gone, so assertions signed
// with it fail; a request verified with a key stays bound to its epoch.
func (s *Service) NodeKey(ctx context.Context, nodeID string) (ed25519.PublicKey, int64, error) {
	r, err := store.New(s.pool).GetNodeKey(ctx, nodeID)
	if err != nil {
		return nil, 0, errors.New("infra: no enrolled key")
	}
	return ed25519.PublicKey(r.PublicKey), r.EnrollmentEpoch, nil
}

// EnrolledNodeIDs returns every enrolled node, read through dbtx (a
// user-wide revocation is delivered to each, SPEC-0003 § Behavior 6.2).
func (s *Service) EnrolledNodeIDs(ctx context.Context, dbtx db.DBTX) ([]string, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	return store.New(dbtx).EnrolledNodeIDs(ctx)
}

// LockNodesShare takes the node rows FOR SHARE in ID order inside tx (the
// first step of the panel's lock order, doc.go); a missing node is skipped.
func (s *Service) LockNodesShare(ctx context.Context, tx pgx.Tx, nodeIDs []string) error {
	ids := slices.Clone(nodeIDs)
	slices.Sort(ids)
	q := store.New(tx)
	for _, id := range slices.Compact(ids) {
		if _, err := q.NodeEpochForShare(ctx, id); err != nil && !db.IsNoRows(err) {
			return err
		}
	}
	return nil
}

// EnrolledOrigins returns the origins of every enrolled node's public URL,
// for the CSP connect-src (AC-14).
func (s *Service) EnrolledOrigins(ctx context.Context) ([]string, error) {
	return store.New(s.pool).EnrolledOrigins(ctx)
}

// SystemInfo is what the daemon reports about its host.
type SystemInfo struct {
	OS, Arch, Kernel, DockerVersion string
	CPUCount                        uint32
	MemoryBytes                     uint64
	// UsernsRemap is stored by Hello (SPEC-0002 D29).
	UsernsRemap bool
	// BridgeIPv6 and APIPort are SystemInfo 17–18 of a v1.4 Hello (SPEC-0005
	// D3, D40); the caller has validated APIPort (1–65535).
	BridgeIPv6 bool
	APIPort    uint32
	// Deployment is stored by Hello: DeploymentNative, DeploymentImage or ""
	// (not reported).
	Deployment string
	// DockerMode is stored by Hello: DockerModeRoot, DockerModeRootless or ""
	// (not reported).
	DockerMode string
}

// EnrollInput is one Enroll call.
type EnrollInput struct {
	Token           string
	PublicKey       []byte
	Version         string
	ContractVersion string
	System          SystemInfo
}

// EnrollResult is a successful enrollment.
type EnrollResult struct {
	PanelOrigin string
	NodeID      string
	Epoch       int64
}

// Enroll consumes a token under a row lock, stores the node key on the
// node's row and increments the epoch; afterwards every stream of the old
// epoch is closed. Every token failure is ErrEnrollmentInvalid and changes
// nothing. Lock order (internal/panel/doc.go): the node row, then the token
// row, like IssueEnrollmentToken.
func (s *Service) Enroll(ctx context.Context, in EnrollInput) (EnrollResult, error) {
	tok, err := tokens.ParseOpaque(tokens.KindEnroll, in.Token)
	if err != nil {
		return EnrollResult{}, ErrEnrollmentInvalid
	}
	if in.System.MemoryBytes>>20 < MinNodeMemoryMiB {
		// D69: refused before the token is consumed, so the operator can
		// retry on a larger host with the same token.
		return EnrollResult{}, ErrHostRequirement
	}
	if len(in.PublicKey) != ed25519.PublicKeySize {
		return EnrollResult{}, errors.New("infra: node public key must be 32 bytes")
	}
	h := tokens.HashOpaque(tok)
	now := s.clock.Now()
	var res EnrollResult
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := db.LockLoginMethods(ctx, tx); err != nil {
			return err
		}
		q := store.New(tx)
		nodeID, err := q.EnrollmentTokenNode(ctx, h[:])
		if db.IsNoRows(err) {
			return ErrEnrollmentInvalid
		}
		if err != nil {
			return err
		}
		if _, err := q.LockNode(ctx, nodeID); db.IsNoRows(err) {
			return ErrEnrollmentInvalid
		} else if err != nil {
			return err
		}
		// Re-read and revalidate the token under its lock.
		row, err := q.LockEnrollmentToken(ctx, h[:])
		if db.IsNoRows(err) {
			return ErrEnrollmentInvalid
		}
		if err != nil {
			return err
		}
		if row.NodeID != nodeID || row.UsedAt != nil || row.InvalidatedAt != nil || !now.Before(row.ExpiresAt) {
			return ErrEnrollmentInvalid
		}
		if err := q.MarkTokenUsed(ctx, store.MarkTokenUsedParams{TokenSha256: h[:], UsedAt: &now}); err != nil {
			return err
		}
		epoch, err := q.EnrollNode(ctx, store.EnrollNodeParams{
			ID:              row.NodeID,
			PublicKey:       in.PublicKey,
			Now:             &now,
			DaemonVersion:   optText(in.Version, 64),
			ContractVersion: optText(in.ContractVersion, 16),
			SystemOs:        optText(in.System.OS, systemInfoMaxBytes),
			SystemArch:      optText(in.System.Arch, systemInfoMaxBytes),
			SystemKernel:    optText(in.System.Kernel, systemInfoMaxBytes),
			DockerVersion:   optText(in.System.DockerVersion, systemInfoMaxBytes),
			CpuCount:        optInt(uint64(in.System.CPUCount)),
			MemoryBytes:     optInt(in.System.MemoryBytes),
		})
		if err != nil {
			return fmt.Errorf("infra: enroll node: %w", err)
		}
		if s.enrollmentObserver != nil {
			if err := s.enrollmentObserver.RotateNodeCredentialsTx(ctx, tx, row.NodeID, epoch); err != nil {
				return err
			}
		}
		// SPEC-0008 D56: admin:node.enroll is written at enrollment (the
		// token issuance records nothing); the enrolling node is the actor.
		if err := s.record(ctx, tx, genactivity.Event{Name: genactivity.AdminNodeEnroll, Actor: genactivity.Actor{Kind: genactivity.NodeActor, ID: row.NodeID},
			Subjects: []genactivity.Subject{{Type: "node", ID: row.NodeID}}, Properties: map[string]any{}}); err != nil {
			return err
		}
		var u *url.URL
		if s.cfg.PanelURLInTx != nil {
			u, err = s.cfg.PanelURLInTx(ctx, tx)
		} else {
			u, err = s.panelURL()
		}
		if err != nil {
			return err
		}
		origin := u.Scheme + "://" + u.Host
		if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET enrolled_panel_origin=$2,supports_panel_origins=false,supports_backup_exports=false WHERE id=$1`, row.NodeID, origin); err != nil {
			return err
		}
		res = EnrollResult{NodeID: row.NodeID, Epoch: epoch, PanelOrigin: origin}
		return nil
	})
	if err != nil {
		return EnrollResult{}, err
	}
	s.originsChanged()
	if s.closer != nil {
		s.closer.CloseNode(res.NodeID)
	}
	// SPEC-0014 D57: a new enrollment starts an empty chart.
	s.stats.Forget(res.NodeID)
	s.logger.InfoContext(ctx, "node enrolled", "node_id", res.NodeID, "epoch", res.Epoch)
	return res, nil
}

// HelloInput is the node data of a Hello.
type HelloInput struct {
	NodeID          string
	Epoch           int64
	Version         string
	ContractVersion string
	System          SystemInfo
	// Sftp is Hello.sftp; nil when the node reports SFTP disabled. The
	// caller has validated it.
	Sftp *SftpInfo
	// Facts are the SPEC-0004 SystemInfo facts (validated by the caller).
	Facts Facts
	// DataTLSSPKI is HelloRequest.data_tls_spki_sha256 (SPEC-0011 D40):
	// exactly 32 bytes, or empty for a daemon without a data-path
	// certificate (the caller has validated the length).
	DataTLSSPKI          []byte
	SupportsPanelOrigins bool
	// SupportsBackupExports is HelloRequest.supports_backup_exports
	// (SPEC-0006 D124): the node builds exports for resumable downloads.
	SupportsBackupExports bool
}

// SftpInfo is the node's SFTP listener (SPEC-0003 § Behavior 5.1).
type SftpInfo struct {
	Port               int32
	HostKeyFingerprint string
}

// RecordHello marks the node seen and starts a new Hello session, inside
// the caller's transaction. It fails with ErrEpochMismatch if the node is
// no longer in epoch.
func (s *Service) RecordHello(ctx context.Context, tx pgx.Tx, in HelloInput) (int64, error) {
	now := s.clock.Now()
	v, cv := truncate(in.Version, 64), truncate(in.ContractVersion, 16)
	params := store.RecordHelloParams{
		ID: in.NodeID, Epoch: in.Epoch, Now: &now,
		PanelStartedAt: s.startedAt, OutageCutoff: now.Add(-OnlineWindow),
		DaemonVersion: &v, ContractVersion: &cv,
		SystemOs:      optText(in.System.OS, systemInfoMaxBytes),
		SystemArch:    optText(in.System.Arch, systemInfoMaxBytes),
		SystemKernel:  optText(in.System.Kernel, systemInfoMaxBytes),
		DockerVersion: optText(in.System.DockerVersion, systemInfoMaxBytes),
		CpuCount:      optInt(uint64(in.System.CPUCount)),
		MemoryBytes:   optInt(in.System.MemoryBytes),
		UsernsRemap:   &in.System.UsernsRemap,
		BridgeIpv6:    &in.System.BridgeIPv6,
	}
	if p := in.System.APIPort; p >= 1 && p <= 65535 {
		port := int32(p)
		params.ApiPort = &port
	}
	if in.Sftp != nil {
		params.SftpPort, params.SftpHostKeyFingerprint = &in.Sftp.Port, &in.Sftp.HostKeyFingerprint
	}
	session, err := store.New(tx).RecordHello(ctx, params)
	if db.IsNoRows(err) {
		return 0, ErrEpochMismatch
	}
	if err != nil {
		return 0, err
	}
	if err := s.recordFacts(ctx, tx, in.NodeID, in.System.MemoryBytes, in.Facts); err != nil {
		return 0, fmt.Errorf("infra: record facts: %w", err)
	}
	if session == 1 {
		if err := s.seedDefaultAllocations(ctx, tx, in.NodeID); err != nil {
			return 0, fmt.Errorf("infra: seed default allocations: %w", err)
		}
	}
	// SPEC-0011 D40: the latest pin replaces the previous one; an empty
	// value clears it (such a node is never a transfer target).
	var spki []byte
	if len(in.DataTLSSPKI) == DataTLSSPKISize {
		spki = in.DataTLSSPKI
	}
	if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET data_tls_spki_sha256=$2,supports_panel_origins=$3,supports_backup_exports=$4,deployment=nullif($5,''),docker_mode=nullif($6,'') WHERE id=$1`, in.NodeID, spki, in.SupportsPanelOrigins, in.SupportsBackupExports, in.System.Deployment, in.System.DockerMode); err != nil {
		return 0, fmt.Errorf("infra: record data-path pin: %w", err)
	}
	return session, nil
}

// DataTLSSPKISize is the length of HelloRequest.data_tls_spki_sha256
// (SPEC-0011 D40).
const DataTLSSPKISize = 32

// DataTLSSPKI returns the SPKI SHA-256 of the node's data-path certificate
// from its latest Hello (SPEC-0011 D40); nil when the node reported none.
func (s *Service) DataTLSSPKI(ctx context.Context, q db.DBTX, nodeID string) ([]byte, error) {
	if q == nil {
		q = s.pool
	}
	var spki []byte
	if err := q.QueryRow(ctx, `SELECT data_tls_spki_sha256 FROM infra.nodes WHERE id=$1`, nodeID).Scan(&spki); err != nil {
		if db.IsNoRows(err) {
			return nil, ErrNodeNotFound
		}
		return nil, fmt.Errorf("infra: data-path pin: %w", err)
	}
	return spki, nil
}

// ErrEpochMismatch means the node is in another enrollment epoch.
var ErrEpochMismatch = errors.New("infra: enrollment epoch mismatch")

// Touch records a heartbeat of the node in epoch; ErrEpochMismatch if the
// node is in another epoch now.
func (s *Service) Touch(ctx context.Context, nodeID string, epoch int64) error {
	now := s.clock.Now()
	n, err := store.New(s.pool).TouchNode(ctx, store.TouchNodeParams{Now: now, ID: nodeID, Epoch: epoch,
		PanelStartedAt: s.startedAt, OutageCutoff: now.Add(-OnlineWindow)})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrEpochMismatch
	}
	return nil
}

// Liveness is the node state a transaction binds to.
type Liveness struct {
	Epoch        int64
	HelloSession int64
	LastSeenAt   *time.Time
}

// Online reports whether the node counts as online at now.
func (l Liveness) Online(now time.Time) bool {
	return l.LastSeenAt != nil && now.Sub(*l.LastSeenAt) < OnlineWindow
}

// LockLiveness reads the node's epoch with a share lock for the rest of the
// caller's transaction, so a concurrent re-enrollment waits (D27).
func (s *Service) LockLiveness(ctx context.Context, tx pgx.Tx, nodeID string) (Liveness, error) {
	r, err := store.New(tx).NodeEpochForShare(ctx, nodeID)
	if db.IsNoRows(err) {
		return Liveness{}, ErrNodeNotFound
	}
	if err != nil {
		return Liveness{}, err
	}
	return Liveness{Epoch: r.EnrollmentEpoch, HelloSession: r.HelloSession, LastSeenAt: r.LastSeenAt}, nil
}

func truncate(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

func optText(s string, n int) *string {
	if s == "" {
		return nil
	}
	t := truncate(s, n)
	return &t
}

func optInt(v uint64) *int64 {
	if v == 0 {
		return nil
	}
	if v > math.MaxInt64 {
		v = math.MaxInt64
	}
	i := int64(v)
	return &i
}

// EnrolledPanelOrigin is the identity pinned in this node's current epoch.
func (s *Service) EnrolledPanelOrigin(ctx context.Context, node string, epoch int64) (string, error) {
	var origin string
	err := s.pool.QueryRow(ctx, `SELECT enrolled_panel_origin FROM infra.nodes WHERE id=$1 AND enrollment_epoch=$2`, node, epoch).Scan(&origin)
	if db.IsNoRows(err) {
		return "", ErrEpochMismatch
	}
	return origin, err
}
