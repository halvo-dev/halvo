// Package nodelink is the panel side of the control channel (ADR-0019,
// SPEC-0001 § NodeLink, § Node assertion, § Events): EnrollLink.Enroll and
// NodeLink.Hello/Connect/GetServer, node-bound authorization (S-04, D27),
// ordered gap-free event intake with a cumulative ack (D6, D19), and the
// connection registry.
package nodelink

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink/store"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/units"
)

// Limits (SPEC-0001 § Limits).
const (
	MaxHelloServers   = 100
	MaxHelloCommands  = 1000
	HeartbeatInterval = 15 * time.Second
	StreamLifetime    = 24 * time.Hour
	InboundRate       = 200  // messages per second per node
	InboundBurst      = 1000 // burst per node
	EnrollPerMinute   = 10   // Enroll calls per IP and minute
	// UnaryRate and UnaryBurst are the per-node budget of the unary
	// NodeLink RPCs that are not SFTP credential checks (Hello, GetServer,
	// RenewSftpSessions, GetRevocationSnapshot; T-P06): requests per second
	// and burst. The burst covers a daemon restart at the D23 maximum
	// (Hello, revocation snapshot pages, two spec reads for each of 100
	// servers) with headroom; beyond it a node gets resource_exhausted +
	// rate_limited, which the daemon retries.
	UnaryRate              = 50
	UnaryBurst             = 500
	maxVersionBytes        = 64
	commandDropLogInterval = time.Minute
	commandDropSampleSize  = 5
)

var contractVersion = regexp.MustCompile(`^v1\.[0-9]{1,4}$`)

// ContractVersion is the panel's NodeLink contract version. Hello and
// Connect accept it and the older SupportedContractVersions (SPEC-0012 D41);
// every other daemon (a v1.1 daemon cannot apply revocations) is refused, and
// a node whose last Hello was older is offline and fenced at Connect
// (infra.Node.Online).
const ContractVersion = infra.ContractVersion

// contractRequired is the refusal text of an unsupported contract version. A
// newer daemon knows the refusal by its code and the first word, and says Hello
// with an older version (link.Client).
var contractRequired = "contract_version " + strings.Join(SupportedContractVersions[:len(SupportedContractVersions)-1], ", ") +
	" or " + SupportedContractVersions[len(SupportedContractVersions)-1] + " required"

// SigningKeyInfo is the public part of the panel signing key.
type SigningKeyInfo struct {
	KID    string
	Public ed25519.PublicKey
}

// Deps are the handler's collaborators.
type Deps struct {
	NodeSettings interface {
		WireSnapshotForEpoch(context.Context, string, int64) (*daemonv1.NodeSettings, error)
		ApplyResultTx(context.Context, pgx.Tx, string, int64, *daemonv1.CommandResult) (bool, error)
		ApplyStatusTx(context.Context, pgx.Tx, string, int64, *daemonv1.CommandStatus) (bool, error)
		ApplyOutcomeTx(context.Context, pgx.Tx, string, int64, *daemonv1.NodeSettingsOutcome) (bool, error)
		HelloTx(ctx context.Context, tx pgx.Tx, nodeID string, apiPort int32, sftpPort *int32) (moved bool, err error)
	}
	Backups               *backups.Service
	BackupDownloadOutcome func(context.Context, pgx.Tx, string, int64, *daemonv1.BackupDownloadOutcome) error
	Pool                  *pgxpool.Pool
	Clock                 clock.Clock
	Logger                *slog.Logger
	Infra                 *infra.Service
	Servers               *servers.Service
	// Revocations is the revocation log (SPEC-0003 § Behavior 6).
	Revocations *authz.Revoker
	Signing     SigningKeyInfo
	Registry    Registry
	// Heartbeat overrides HeartbeatInterval (tests).
	Heartbeat time.Duration
	// Activity applies ActivityBatch messages (SPEC-0008 D9, D37, D51) in
	// the epoch-bound transaction; nil drops them unacknowledged.
	Activity ActivityIngest
	// Updates settles node update runs (SPEC-0012 D16, TASK-0114): the
	// UpdateDaemon acceptances and results of the stream and of Hello, and the UpdateStatus
	// samples, each only for a run sent to that node (S-04); nil drops them.
	Updates UpdateRuns
	// LinkTokens settles the link tokens of a node (SPEC-0016 D27); nil drops
	// its answers.
	LinkTokens LinkTokens
}

// UpdateRuns is the panel's node update runs (internal/panel/platform/updates).
type UpdateRuns interface {
	ApplyResultTx(ctx context.Context, tx pgx.Tx, nodeID string, epoch int64, res *daemonv1.CommandResult) (bool, error)
	ApplyStatusTx(ctx context.Context, tx pgx.Tx, nodeID string, epoch int64, st *daemonv1.CommandStatus) (bool, error)
	ApplyUpdateStatusTx(ctx context.Context, tx pgx.Tx, nodeID string, epoch int64, st *daemonv1.UpdateStatus) error
}

// ActivityIngest is the panel's node activity inbox (internal/panel/activity).
type ActivityIngest interface {
	ApplyTx(ctx context.Context, tx pgx.Tx, nodeID string, b *daemonv1.ActivityBatch) (activity.Outcome, error)
}

// Handler implements EnrollLink and NodeLink.
type Handler struct {
	Deps
	preauth         *preAuth
	enrollLimit     *ratelimit.Limiter
	sftpBudget      *ratelimit.Bucket
	unaryBudget     *ratelimit.Bucket
	reportLog       logThrottle
	hostFactsLog    logThrottle
	operationLog    logThrottle
	helloDropLog    logThrottle
	helloRefusalLog logThrottle
	streamDropLog   streamCommandLog
	streamNewerLog  logThrottle
	helloNewerLog   logThrottle
	malformedLog    logThrottle
	unknownCodeLog  logThrottle
}

var (
	_ daemonv1connect.NodeLinkHandler   = (*Handler)(nil)
	_ daemonv1connect.EnrollLinkHandler = (*Handler)(nil)
)

// New returns the handler.
func New(d Deps) (*Handler, error) {
	if d.Pool == nil || d.Clock == nil || d.Infra == nil || d.Servers == nil || d.Revocations == nil || d.Registry == nil || len(d.Signing.Public) != ed25519.PublicKeySize {
		return nil, errors.New("nodelink: missing dependency")
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Heartbeat <= 0 {
		d.Heartbeat = HeartbeatInterval
	}
	lim, err := ratelimit.New(d.Pool, d.Clock, "enroll", EnrollPerMinute, time.Minute)
	if err != nil {
		return nil, err
	}
	budget, err := ratelimit.NewBucket(d.Pool, d.Clock, "sftp_auth_node", SftpAuthRate, SftpAuthBurst)
	if err != nil {
		return nil, err
	}
	unary, err := ratelimit.NewBucket(d.Pool, d.Clock, "nodelink_unary_node", UnaryRate, UnaryBurst)
	if err != nil {
		return nil, err
	}
	d.Infra.SetNodeStreams(d.Registry)
	return &Handler{Deps: d, preauth: newPreAuth(PreAuthPerIP), enrollLimit: lim, sftpBudget: budget, unaryBudget: unary}, nil
}

// Mount installs EnrollLink and NodeLink on mux with their route classes:
// the Connect stream gets the stream class (no body limit, no total
// deadline, rolling read deadline, D17), the unary RPCs the REST class.
// Both use the 1 MiB per-message limit.
func (h *Handler) Mount(mux *http.ServeMux) {
	enroll := connect.NewServer(h.preAuthInterceptor)
	daemonv1connect.RegisterEnrollLinkHandler(enroll, h)
	link := connect.NewServer(h.authInterceptor)
	daemonv1connect.RegisterNodeLinkHandler(link, h)
	inner := http.NewServeMux()
	connecthttp.Mount(inner, enroll, httpserver.StreamOptions()...)
	connecthttp.Mount(inner, link, httpserver.StreamOptions()...)
	mux.Handle("/"+daemonv1connect.EnrollLinkName+"/", httpserver.REST(httpserver.RouteLimits{})(inner))
	mux.Handle("/"+daemonv1connect.NodeLinkName+"/", httpserver.REST(httpserver.RouteLimits{MaxBodyBytes: httpserver.StreamMessageLimit})(inner))
	mux.Handle(daemonv1connect.NodeLinkConnectProcedure, httpserver.Stream()(inner))
}

func (h *Handler) signingKeys() []*daemonv1.SigningKey {
	return []*daemonv1.SigningKey{{Kid: h.Signing.KID, PublicKey: append([]byte(nil), h.Signing.Public...)}}
}

// deployments are the values of SystemInfo.deployment (SPEC-0017 D14).
// UNSPECIFIED, and a value that this panel does not know, count as "not
// reported": the field only informs, so it never costs a Hello.
var deployments = map[daemonv1.DaemonDeployment]string{
	daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_NATIVE: infra.DeploymentNative,
	daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE:  infra.DeploymentImage,
}

// dockerModes are the values of SystemInfo.docker_mode (SPEC-0017 D15), read
// like deployments.
var dockerModes = map[daemonv1.DockerMode]string{
	daemonv1.DockerMode_DOCKER_MODE_ROOT:     infra.DockerModeRoot,
	daemonv1.DockerMode_DOCKER_MODE_ROOTLESS: infra.DockerModeRootless,
}

func systemInfo(s *daemonv1.SystemInfo) infra.SystemInfo {
	return infra.SystemInfo{
		OS: s.GetOs(), Arch: s.GetArch(), Kernel: s.GetKernel(), DockerVersion: s.GetDockerVersion(),
		CPUCount: s.GetCpuCount(), MemoryBytes: s.GetMemoryBytes(), UsernsRemap: s.GetUsernsRemap(),
		BridgeIPv6: s.GetBridgeIpv6(), APIPort: s.GetApiPort(), Deployment: deployments[s.GetDeployment()],
		DockerMode: dockerModes[s.GetDockerMode()],
	}
}

func invalidArgument(msg string) error {
	return linkError(connect.CodeInvalidArgument, apierrors.ValidationFailed, msg)
}

// Enroll implements EnrollLink.Enroll (§ Behavior 3.3).
func (h *Handler) Enroll(ctx context.Context, req *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
	ok, _, err := h.enrollLimit.Allow(ctx, peerIP(ctx))
	if err != nil {
		return nil, h.internal(ctx, "enroll rate limit", err)
	}
	if !ok {
		return nil, linkError(connect.CodeResourceExhausted, apierrors.RateLimited, "too many enrollment attempts")
	}
	if len(req.GetNodePublicKey()) != ed25519.PublicKeySize {
		return nil, invalidArgument("node_public_key must be a 32-byte Ed25519 public key")
	}
	if !contractVersion.MatchString(req.GetContractVersion()) || len(req.GetVersion()) > maxVersionBytes {
		return nil, invalidArgument("unsupported contract_version or version")
	}
	var malformed malformedValues
	malformed.fact("version", &req.Version)
	malformed.system(req.GetSystem())
	res, err := h.Infra.Enroll(ctx, infra.EnrollInput{
		Token: req.GetEnrollmentToken(), PublicKey: req.GetNodePublicKey(), Version: req.GetVersion(),
		ContractVersion: req.GetContractVersion(), System: systemInfo(req.GetSystem()),
	})
	if errors.Is(err, infra.ErrEnrollmentInvalid) {
		return nil, linkError(connect.CodeUnauthenticated, apierrors.EnrollmentTokenInvalid, "enrollment token invalid")
	}
	if errors.Is(err, infra.ErrHostRequirement) {
		return nil, linkError(connect.CodeFailedPrecondition, apierrors.HostRequirementFailed, "the node needs at least "+units.FormatMiB(infra.MinNodeMemoryMiB, units.Binary, "en")+" RAM")
	}
	if err != nil {
		return nil, h.internal(ctx, "enroll", err)
	}
	h.logMalformed(ctx, res.NodeID, "Enroll", &malformed)
	return &daemonv1.EnrollResponse{
		NodeId: res.NodeID, SigningKeys: h.signingKeys(), PanelOrigin: res.PanelOrigin,
		EnrollmentEpoch: uint64(res.Epoch), //nolint:gosec // epoch >= 1
	}, nil
}

// takeUnaryBudget takes one unit of the calling node's unary budget
// (UnaryRate, UnaryBurst; T-P06) before the RPC does any work of its own.
// The budget is a token bucket in PostgreSQL (ADR-0026), like the SFTP
// credential budget, so it is shared by every panel instance and survives
// restarts.
func (h *Handler) takeUnaryBudget(ctx context.Context, id Identity, rpc string) error {
	switch ok, err := h.unaryBudget.Take(ctx, id.NodeID); {
	case err != nil:
		return h.internal(ctx, "unary budget", err)
	case !ok:
		h.Logger.WarnContext(ctx, "NodeLink unary budget exceeded", "node_id", id.NodeID, "rpc", rpc)
		return errRateLimited()
	}
	return nil
}

func (h *Handler) internal(ctx context.Context, op string, err error) error {
	h.Logger.ErrorContext(ctx, "nodelink failure", "op", op, "error", err.Error())
	return linkError(connect.CodeInternal, apierrors.Internal, "internal error")
}

// Hello implements NodeLink.Hello: it records liveness, takes the snapshot
// of observations and commands and, on the first Hello of a new epoch,
// resets the event cursor to (epoch, 0) — all in one transaction (D19).
func (h *Handler) Hello(ctx context.Context, req *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
	id, ok := identityFrom(ctx)
	if !ok {
		return nil, errNodeAuth()
	}
	if err := h.takeUnaryBudget(ctx, id, "Hello"); err != nil {
		return nil, err
	}
	nodeID := id.NodeID
	switch {
	case !contractVersion.MatchString(req.GetContractVersion()), len(req.GetVersion()) > maxVersionBytes:
		return nil, invalidArgument("unsupported contract_version or version")
	case len(req.GetServers()) > MaxHelloServers:
		return nil, invalidArgument("too many servers")
	case len(req.GetCommands()) > MaxHelloCommands:
		return nil, invalidArgument("too many commands")
	}
	// SPEC-0012 D41: the current and the older supported minors; an older
	// Hello is processed without the fields it cannot have sent (review F9).
	if !SupportedContract(req.GetContractVersion()) {
		return nil, linkError(connect.CodeFailedPrecondition, apierrors.Conflict, contractRequired+"; update the daemon")
	}
	// Settling uncertain updates needs every command the node still knows,
	// the entries dropped below included.
	listed := map[string]bool{}
	for _, st := range req.GetCommands() {
		listed[st.GetCommandId()] = true
	}
	// What the stream drops as newer than the contract takes no effect here
	// either, but the rest of the Hello is still processed.
	req, newer, ok := helloForContract(req, req.GetContractVersion())
	if !ok {
		return nil, invalidArgument("snapshot newer than contract_version")
	}
	h.logNewerHello(ctx, nodeID, req.GetContractVersion(), newer)
	if err := servers.ValidateObservations(req.GetServers()); err != nil {
		return nil, invalidArgument("invalid server observation")
	}
	nodeFacts, err := facts(req.GetSystem())
	if err != nil {
		return nil, invalidArgument("invalid system facts")
	}
	if err := validateHelloResources(req); err != nil {
		return nil, invalidArgument("invalid applied resources or migrations")
	}
	// SPEC-0005 D3: the data-path port the allocations must avoid.
	if p := req.GetSystem().GetApiPort(); p < 1 || p > 65535 {
		return nil, invalidArgument("invalid system facts")
	}
	if err := servers.ValidateAppliedPorts(req.GetAppliedPorts()); err != nil {
		return nil, invalidArgument("invalid applied ports")
	}
	var malformed malformedValues
	defer h.logMalformed(ctx, nodeID, "Hello", &malformed)
	malformed.fact("version", &req.Version)
	malformed.system(req.GetSystem())
	unknownPorts := malformed.containers(req)
	for _, m := range req.GetMigrations() {
		malformed.code(m.GetErrorCode())
	}
	// Each invalid journal entry is discarded alone so the remaining entries
	// and the node's liveness can still be recorded (TASK-0110 E2E).
	var dropped helloCommandDrops
	defer h.logDroppedHelloEntries(ctx, nodeID, &dropped)
	var refused helloCommandRefusals
	defer h.logRefusedHelloCommands(ctx, nodeID, &refused)
	commands := make([]*daemonv1.CommandStatus, 0, len(req.GetCommands()))
	for _, st := range req.GetCommands() {
		// A malformed ID can never name an own command or attempt (S-04). Its
		// entry is discarded before any handler sees it, like on the stream: a
		// NUL byte would reach PostgreSQL and fail the whole Hello.
		if !ids.Valid(ids.Command, st.GetCommandId()) || st.GetFenced() && !backups.ValidAttemptID(st.GetAttemptId()) {
			dropped.add(st.GetCommandId(), true)
			continue
		}
		if err := servers.ValidateCommandStatus(st); err != nil {
			// Known backup operations own a durable failure path for malformed
			// values; their entry goes on to that path.
			own := false
			if h.Backups != nil && (st.GetOpen() && !st.GetFenced() && st.GetResult() == nil || !st.GetOpen() && st.GetResult() != nil && st.GetResult().GetCommandId() == st.GetCommandId()) {
				var lookupErr error
				own, lookupErr = h.Backups.OwnOperation(ctx, nodeID, id.Epoch, st.GetCommandId())
				if lookupErr != nil {
					return nil, h.internal(ctx, "backup report binding", lookupErr)
				}
			}
			if !own {
				dropped.add(st.GetCommandId(), true)
				continue
			}
		}
		malformed.result(st.GetResult())
		commands = append(commands, st)
	}
	sftp, err := helloSftp(req.GetSftp())
	if err != nil {
		return nil, invalidArgument("invalid sftp info")
	}
	if req.GetRevocationCursor() > maxRevocationSeq {
		return nil, invalidArgument("revocation_cursor out of range")
	}
	// SPEC-0011 D40: exactly 32 bytes, or empty without a data-path
	// certificate.
	if n := len(req.GetDataTlsSpkiSha256()); n != 0 && n != infra.DataTLSSPKISize {
		return nil, invalidArgument("invalid data_tls_spki_sha256")
	}
	commandIDs := make([]string, 0, len(commands))
	var attempts []string
	for _, st := range commands {
		commandIDs = append(commandIDs, st.GetCommandId())
		if st.GetFenced() {
			attempts = append(attempts, st.GetAttemptId())
		}
	}
	var acked, epoch int64
	var settings infra.Settings
	onUnrecognizedID := func(commandID string) {
		dropped.add(commandID, false)
	}
	var nodeResults []*daemonv1.CommandResult
	moved := false // the public URL of the node
	err = db.InTx(ctx, h.Pool, func(tx pgx.Tx) error {
		// The body must name the epoch of the key that authenticated this
		// request; the UPDATE then locks the node row and matches only if
		// that is still the node's current epoch.
		if req.GetEnrollmentEpoch() != uint64(id.Epoch) { //nolint:gosec // epoch >= 1
			return errEpoch
		}
		epoch = id.Epoch
		session, err := h.Infra.RecordHello(ctx, tx, infra.HelloInput{
			NodeID: nodeID, Epoch: epoch, Version: req.GetVersion(), ContractVersion: req.GetContractVersion(),
			System: systemInfo(req.GetSystem()), Sftp: sftp, Facts: nodeFacts, DataTLSSPKI: req.GetDataTlsSpkiSha256(), SupportsPanelOrigins: req.GetSupportsPanelOrigins(), SupportsBackupExports: req.GetSupportsBackupExports(),
		})
		if err != nil {
			return err
		}
		q := store.New(tx)
		cur, err := q.LockCursor(ctx, nodeID)
		switch {
		case db.IsNoRows(err) || (err == nil && cur.Epoch != epoch):
			if err := q.ResetCursor(ctx, store.ResetCursorParams{NodeID: nodeID, Epoch: epoch}); err != nil {
				return err
			}
			acked = 0
		case err != nil:
			return err
		default:
			acked = cur.Seq
		}
		// Every server this Hello can reach with its cores and the transfers of
		// its entries, each in ID order and before the first entry (doc.go): the
		// entries and the observations name them in the daemon's order, and that
		// order counts for the effects.
		reached := commandIDs
		if h.Backups != nil && len(attempts) > 0 {
			fenced, err := h.Backups.AttemptCommandsTx(ctx, tx, nodeID, attempts)
			if err != nil {
				return err
			}
			reached = slices.Concat(commandIDs, fenced)
		}
		if err := h.Servers.LockNodeServersAndCores(ctx, tx, nodeID, reached); err != nil {
			return err
		}
		if err := h.Servers.LockCommandTransfers(ctx, tx, nodeID, commandIDs); err != nil {
			return err
		}
		// The entries reach backup repositories in that order, too: with the
		// result of a backup operation, of a resource update, of a deletion or
		// of a create from a backup, or with the restore that a finished safety
		// backup starts. These locks are the transaction's, not an entry's.
		if h.Backups != nil && len(commands) > 0 {
			if err := h.Backups.LockReportedRepositoriesTx(ctx, tx, nodeID, reached); err != nil {
				return err
			}
		}
		// A revocation command is applied by the revocation log; every other
		// entry by the servers module. SPEC-0005 D60: a truncated section is
		// never read as empty (the stored state stays for it).
		cut := req.GetTruncation()
		for _, st := range commands {
			// TASK-0581: the runs live in memory and change after the commit.
			if h.Infra.OwnsNodeCommand(nodeID, epoch, st.GetCommandId()) {
				if res := st.GetResult(); res != nil {
					nodeResults = append(nodeResults, res)
				}
				continue
			}
			// A savepoint per entry: an entry refused while it is applied is
			// rolled back and discarded alone.
			entry, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			err = h.applyHelloEntry(ctx, entry, nodeID, epoch, session, st, cut.GetStartOutcomeArgv(), onUnrecognizedID)
			if errors.Is(err, servers.ErrInvalidMessage) {
				if err := entry.Rollback(ctx); err != nil {
					return err
				}
				var invalidResult *servers.CommandResultRefusal
				if errors.As(err, &invalidResult) {
					refused.add(st.GetCommandId(), invalidResult.Action)
				} else {
					dropped.add(st.GetCommandId(), true)
				}
				continue
			}
			if err != nil {
				return err
			}
			if err := entry.Commit(ctx); err != nil {
				return err
			}
		}
		// SPEC-0017 D9: after the entries, whose answers may move the address
		// too; the ports of this Hello are the newest.
		if h.NodeSettings != nil {
			var sftpPort *int32
			if sftp != nil {
				sftpPort = &sftp.Port
			}
			moved, err = h.NodeSettings.HelloTx(ctx, tx, nodeID, int32(req.GetSystem().GetApiPort()), sftpPort) //nolint:gosec // checked above
			if err != nil {
				return err
			}
		}
		// D74: an uncertain update the Hello knows nothing about failed —
		// unless the command entries were cut (an unlisted entry may exist).
		if !cut.GetCommandEntries() {
			if err := h.Servers.SettleUncertain(ctx, tx, nodeID, listed); err != nil {
				return err
			}
		}
		// SPEC-0005 D49: a DeleteServer for every server of this node in a
		// deletion state without an open one, from the panel's records
		// (after the command entries, so a finished one is applied first).
		if _, err := h.Servers.ReconcileDeletions(ctx, tx, nodeID); err != nil {
			return err
		}
		if err := h.Servers.ApplySnapshot(ctx, tx, nodeID, req.GetServers()); err != nil {
			return err
		}
		if node, err := h.Infra.GetNode(ctx, tx, nodeID); err != nil {
			return err
		} else if !servers.ReportsPendingStarts(node) {
			if err := h.Servers.ForgetPendingStarts(ctx, tx, nodeID); err != nil {
				return err
			}
		}
		migs, err := h.Servers.ApplyApplied(ctx, tx, nodeID, req.GetAppliedResources(), req.GetMigrations())
		if err != nil {
			return err
		}
		if err := h.Infra.SetMigrations(ctx, tx, nodeID, migs); err != nil {
			return err
		}
		// SPEC-0005 D44, D60, D66: the port holds, after the command entries
		// of the same Hello (never truncated, authoritative per server).
		if err := h.Servers.ApplyAppliedPorts(ctx, tx, nodeID, req.GetAppliedPorts(), unknownPorts); err != nil {
			return err
		}
		r, err := h.Infra.NodeResources(ctx, tx, nodeID)
		settings = r.Settings
		return err
	})
	switch {
	case errors.Is(err, errEpoch), errors.Is(err, infra.ErrEpochMismatch), errors.Is(err, infra.ErrNodeNotFound):
		h.Logger.WarnContext(ctx, "Hello of another enrollment epoch rejected", "node_id", nodeID)
		return nil, errNodeAuth()
	case errors.Is(err, servers.ErrInvalidMessage):
		return nil, invalidArgument("invalid Hello snapshot")
	case err != nil:
		return nil, h.internal(ctx, "hello", err)
	}
	for _, res := range nodeResults {
		h.Infra.ApplyNodeResult(nodeID, epoch, res)
	}
	if moved || slices.ContainsFunc(commands, func(st *daemonv1.CommandStatus) bool { return answersSettings(st.GetResult()) }) {
		h.Infra.NodeAddressChanged()
	}
	// The revocations the node missed, from one snapshot (D42); after the
	// Hello transaction, so no row lock is held while it reads.
	up, err := h.Revocations.CatchUp(ctx, nodeID, req.GetRevocationCursor())
	if err != nil {
		return nil, h.internal(ctx, "hello revocations", err)
	}
	wireSettings := servers.ProtoSettings(settings)
	if h.NodeSettings != nil {
		var err error
		wireSettings, err = h.NodeSettings.WireSnapshotForEpoch(ctx, nodeID, epoch)
		if err != nil {
			return nil, h.internal(ctx, "hello node settings", err)
		}
	}
	adapted, ok := ForContract(wireSettings, req.GetContractVersion())
	if !ok {
		return nil, settingsUnavailable(wireSettings, req.GetContractVersion())
	}
	wireSettings = adapted
	origin, err := h.Infra.EnrolledPanelOrigin(ctx, nodeID, epoch)
	if err != nil {
		return nil, errNodeAuth()
	}
	return &daemonv1.HelloResponse{
		SigningKeys: h.signingKeys(), PanelOrigin: origin,
		HeartbeatIntervalSeconds: uint32(h.Heartbeat / time.Second), //nolint:gosec // small
		AckedEventSeq:            uint64(acked),                     //nolint:gosec // seq >= 0
		EnrollmentEpoch:          uint64(epoch),                     //nolint:gosec // epoch >= 1
		Revocations:              up.Entries,
		RevocationHead:           up.Head,
		SnapshotRequired:         up.SnapshotRequired,
		NodeSettings:             wireSettings,
	}, nil
}

var errEpoch = errors.New("nodelink: message of another enrollment epoch")

// applyHelloEntry applies one checked Hello command entry in the Hello
// transaction: node settings, daemon updates and backup operations first,
// then revocations, then the servers module. servers.ErrInvalidMessage means
// the entry is refused; the caller rolls it back and discards it alone.
func (h *Handler) applyHelloEntry(ctx context.Context, tx pgx.Tx, nodeID string, epoch, session int64, st *daemonv1.CommandStatus, keepArgv bool, onUnrecognizedID func(string)) error {
	if h.NodeSettings != nil {
		if found, err := h.NodeSettings.ApplyStatusTx(ctx, tx, nodeID, epoch, st); err != nil || found {
			return err
		}
	}
	// SPEC-0012 D16: an UpdateDaemon result missed during the daemon's
	// restart is settled here.
	if h.Updates != nil {
		if found, err := h.Updates.ApplyStatusTx(ctx, tx, nodeID, epoch, updateStatus(st)); err != nil || found {
			return err
		}
	}
	if h.Backups != nil {
		if st.GetFenced() {
			// D63: a finished attempt reports its receipt together with the
			// fence; the receipt settles the operation before the fence is
			// recorded, so a finished restore is not read as interrupted.
			if res := st.GetResult(); res != nil {
				found, err := h.Backups.ApplyOperationResultTx(ctx, tx, nodeID, epoch, res)
				if err != nil {
					return err
				}
				if !found {
					if _, err := h.Backups.ApplyManagementResultTx(ctx, tx, nodeID, epoch, res); err != nil {
						return err
					}
				}
			}
			if err := h.Backups.FenceAttemptTx(ctx, tx, nodeID, epoch, st.GetCommandId(), st.GetAttemptId()); err != nil {
				return err
			}
			return h.Backups.ReconcileFencedTx(ctx, tx, nodeID, epoch, st.GetAttemptId())
		}
		if st.GetResult() != nil {
			if found, err := h.Backups.ApplyOperationResultTx(ctx, tx, nodeID, epoch, st.GetResult()); err != nil || found {
				return err
			}
			if found, err := h.Backups.ApplyManagementResultTx(ctx, tx, nodeID, epoch, st.GetResult()); err != nil || found {
				return err
			}
		}
		if st.GetOpen() {
			var deadline time.Time
			if ts := st.GetExecutionDeadline(); ts != nil && ts.IsValid() {
				deadline = ts.AsTime()
			}
			if found, err := h.Backups.ApplyOperationAcceptedTx(ctx, tx, nodeID, epoch, st.GetCommandId(), deadline); err != nil || found {
				return err
			}
			if found, err := h.Backups.ApplyManagementAcceptedTx(ctx, tx, nodeID, epoch, st.GetCommandId()); err != nil || found {
				return err
			}
		}
	}
	if found, err := h.applyRevocationStatus(ctx, tx, nodeID, st); err != nil || found {
		return err
	}
	_, err := h.Servers.ApplyCommandStatus(ctx, tx, nodeID, session, st, keepArgv, onUnrecognizedID)
	return err
}

// answersSettings reports whether res says what the node did with its settings.
// Storing that may change the public URL of the node (SPEC-0017 D9).
func answersSettings(res *daemonv1.CommandResult) bool {
	return res.GetNodeSettings().GetStatus() != daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_UNSPECIFIED
}

// logNewerHello reports what helloForContract dropped, at most once per node
// and interval.
func (h *Handler) logNewerHello(ctx context.Context, nodeID, contract string, newer helloNewer) {
	if len(newer.fields) == 0 && newer.entries.count == 0 {
		return
	}
	if suppressed, ok := h.helloNewerLog.allow(nodeID, h.Clock, commandDropLogInterval); ok {
		h.Logger.WarnContext(ctx, "Hello content newer than the node's contract dropped", "node_id", nodeID, "contract_version", contract,
			"fields", newer.fields, "count", newer.entries.count, "sample_ids", newer.entries.sampleIDs, "suppressed", suppressed)
	}
}

type helloCommandDrops struct {
	count          int
	malformedIDs   int
	invalidEntries int
	sampleIDs      []string
}

func (d *helloCommandDrops) add(commandID string, invalidEntry bool) {
	d.count++
	// Only canonical command IDs are safe to include in the sample.
	if !ids.Valid(ids.Command, commandID) {
		d.malformedIDs++
		return
	}
	if invalidEntry {
		d.invalidEntries++
	}
	if len(d.sampleIDs) < commandDropSampleSize {
		d.sampleIDs = append(d.sampleIDs, commandID)
	}
}

func (h *Handler) logDroppedHelloEntries(ctx context.Context, nodeID string, dropped *helloCommandDrops) {
	if dropped.count == 0 {
		return
	}
	if suppressed, ok := h.helloDropLog.allow(nodeID, h.Clock, commandDropLogInterval); ok {
		h.Logger.WarnContext(ctx, "invalid Hello command entry discarded (summary)", "node_id", nodeID, "count", dropped.count,
			"sample_ids", dropped.sampleIDs, "malformed_ids", dropped.malformedIDs, "invalid_entries", dropped.invalidEntries, "suppressed", suppressed)
	}
}

type helloCommandRefusal struct {
	CommandID string `json:"command_id"`
	Action    string `json:"action"`
}

type helloCommandRefusals struct {
	count  int
	sample []helloCommandRefusal
}

func (r *helloCommandRefusals) add(commandID, action string) {
	r.count++
	if len(r.sample) < commandDropSampleSize {
		r.sample = append(r.sample, helloCommandRefusal{CommandID: commandID, Action: action})
	}
}

func (h *Handler) logRefusedHelloCommands(ctx context.Context, nodeID string, refused *helloCommandRefusals) {
	if refused.count == 0 {
		return
	}
	if suppressed, ok := h.helloRefusalLog.allow(nodeID, h.Clock, commandDropLogInterval); ok {
		h.Logger.WarnContext(ctx, "invalid Hello command entry discarded (refused owned commands)", "node_id", nodeID,
			"count", refused.count, "sample_commands", refused.sample, "suppressed", suppressed)
	}
}

// GetServer implements NodeLink.GetServer; another node's server is
// not_found (S-04).
func (h *Handler) GetServer(ctx context.Context, req *daemonv1.GetServerRequest) (*daemonv1.GetServerResponse, error) {
	id, ok := identityFrom(ctx)
	if !ok {
		return nil, errNodeAuth()
	}
	if err := h.takeUnaryBudget(ctx, id, "GetServer"); err != nil {
		return nil, err
	}
	var spec *daemonv1.ServerSpec
	var specErr error
	var settings infra.Settings
	err := db.InTx(ctx, h.Pool, func(tx pgx.Tx) error {
		// Node first (the global lock order): the key's epoch must still be
		// the node's epoch while the spec is read.
		live, err := h.Infra.LockLiveness(ctx, tx, id.NodeID)
		if err != nil {
			return err
		}
		if live.Epoch != id.Epoch {
			return errEpoch
		}
		if ids.Valid(ids.Server, req.GetServerId()) {
			spec, specErr = h.Servers.ServerSpec(ctx, tx, id.NodeID, req.GetServerId())
		} else {
			specErr = errEpoch // any error: not found
		}
		r, err := h.Infra.NodeResources(ctx, tx, id.NodeID)
		settings = r.Settings
		return err
	})
	if err != nil {
		return nil, h.streamErr(ctx, id.NodeID, err)
	}
	if specErr != nil {
		return nil, linkError(connect.CodeNotFound, apierrors.NotFound, "server not found")
	}
	wireSettings := servers.ProtoSettings(settings)
	if h.NodeSettings != nil {
		var err error
		wireSettings, err = h.NodeSettings.WireSnapshotForEpoch(ctx, id.NodeID, id.Epoch)
		if err != nil {
			return nil, h.internal(ctx, "get server node settings", err)
		}
	}
	resp := &daemonv1.GetServerResponse{Server: spec, NodeSettings: wireSettings}
	// TASK-0508: a v1.10 node receives its legacy wire defaults.
	node, err := h.Infra.GetNode(ctx, nil, id.NodeID)
	if err != nil || node.ContractVersion == nil {
		return nil, h.internal(ctx, "get server contract", errors.Join(err, errors.New("no contract version")))
	}
	if !SupportedContract(*node.ContractVersion) {
		return nil, linkError(connect.CodeFailedPrecondition, apierrors.Conflict, contractRequired+"; send Hello first")
	}
	out, ok := ForContract(resp, *node.ContractVersion)
	if !ok {
		return nil, settingsUnavailable(resp, *node.ContractVersion)
	}
	// An older contract must never turn a macvlan server into a bridge server.
	if spec.GetNetwork().GetMode() == daemonv1.NetworkMode_NETWORK_MODE_MACVLAN && out.GetServer().GetNetwork() == nil {
		return nil, linkError(connect.CodeFailedPrecondition, apierrors.MacvlanUnavailable, "macvlan needs NodeLink v1.9 or later")
	}
	return out, nil
}

// settingsUnavailable is the answer for a message that ForContract refuses for
// a node on contract. It names the setting and the version that brought it.
func settingsUnavailable(msg proto.Message, contract string) error {
	what, version := "Non-default container settings need", infra.ContainerContractVersion
	if _, ok := withoutV113(proto.Clone(msg).ProtoReflect(), contract, true); !ok {
		what, version = "Some of its settings need", infra.DeleteFilesContractVersion
		if r, isServer := msg.(*daemonv1.GetServerResponse); isServer {
			switch spec := r.GetServer(); {
			case spec.GetStartupMode() == daemonv1.StartupMode_STARTUP_MODE_SHELL:
				what = "The shell mode of the server's egg needs"
			case spec.GetInstall().GetRootfs() == daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE:
				what = "The writable installer of the server's egg needs"
			}
		}
	}
	return linkError(connect.CodeFailedPrecondition, apierrors.FeatureUnavailable, what+" NodeLink "+version+" or later.")
}

// Connect implements NodeLink.Connect (§ Behavior 3.6, § Events).
func (h *Handler) Connect(ctx context.Context, stream daemonv1connect.NodeLinkConnectServerStream) error {
	id, ok := identityFrom(ctx)
	if !ok {
		return errNodeAuth()
	}
	nodeID := id.NodeID
	// The stream belongs to the epoch of the key that opened it, never to
	// whatever epoch the node has by the time the handler runs.
	node, err := h.Infra.GetNode(ctx, nil, nodeID)
	if err != nil || node.Epoch != id.Epoch {
		return errNodeAuth()
	}
	// A node whose last Hello spoke an older contract (a v1.1 daemon from
	// before the upgrade) gets no stream: it cannot apply revocations.
	if node.ContractVersion == nil || !SupportedContract(*node.ContractVersion) {
		return linkError(connect.CodeFailedPrecondition, apierrors.Conflict, contractRequired+"; send Hello first")
	}
	contract := *node.ContractVersion
	cur, err := store.New(h.Pool).GetCursor(ctx, nodeID)
	if db.IsNoRows(err) || (err == nil && cur.Epoch != id.Epoch) {
		return linkError(connect.CodeFailedPrecondition, apierrors.BadRequest, "send Hello for this enrollment epoch first")
	}
	if err != nil {
		return h.internal(ctx, "connect cursor", err)
	}
	conn := h.Registry.Attach(nodeID, id.Epoch)
	defer h.Registry.Detach(conn)
	// Re-check the epoch after attaching: a re-enrollment that committed
	// before Attach did not see this stream in CloseNode (D19 fencing).
	if err := h.Infra.Touch(ctx, nodeID, id.Epoch); errors.Is(err, infra.ErrEpochMismatch) {
		return errNodeAuth()
	} else if err != nil {
		return h.internal(ctx, "connect touch", err)
	}
	ctx, cancel := context.WithTimeout(ctx, StreamLifetime)
	defer cancel()

	acks := make(chan *daemonv1.ConnectResponse, 64)
	sendErr := make(chan error, 1)
	sendCtx, stopSend := context.WithCancel(ctx)
	go func() { sendErr <- h.sendLoop(sendCtx, stream, conn, contract, acks) }()
	// The handler must not return while the sender may still write: Connect
	// finishes the stream after the handler returns.
	sendDone := false
	defer func() {
		stopSend()
		if !sendDone {
			if err := <-sendErr; err != nil {
				h.Logger.DebugContext(ctx, "NodeLink send loop ended", "node_id", nodeID, "error", err.Error())
			}
		}
	}()
	recvErr := make(chan error, 1)
	go func() { recvErr <- h.receiveLoop(ctx, stream, conn, contract, node.HelloSession, acks) }()

	select {
	case err := <-recvErr:
		return err
	case err := <-sendErr:
		sendDone = true
		return err
	case <-conn.Done():
		h.Logger.InfoContext(ctx, "NodeLink stream closed by the registry", "node_id", nodeID, "reason", errText(conn.Err()))
		if errors.Is(conn.Err(), errReenrolled) {
			return errNodeAuth()
		}
		if errors.Is(conn.Err(), errShutdown) {
			return connect.NewError(connect.CodeUnavailable, "panel shutting down; reconnect")
		}
		return connect.NewError(connect.CodeAborted, "stream replaced")
	case <-ctx.Done():
		return connect.NewError(connect.CodeDeadlineExceeded, "stream lifetime over; reconnect")
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// sendLoop writes the queued commands, acks and heartbeats. contract is the
// node's contract version at Connect: an older node receives each command as
// ForContract makes it. A command with server overrides its contract cannot
// express is never written (SPEC-0012 D41, TASK-0508). The command stays
// undelivered for its owner (expiry), as for a dropped stream.
func (h *Handler) sendLoop(ctx context.Context, stream daemonv1connect.NodeLinkConnectServerStream, conn *Conn, contract string, acks <-chan *daemonv1.ConnectResponse) error {
	ticker := time.NewTicker(h.Heartbeat)
	defer ticker.Stop()
	for {
		var msg *daemonv1.ConnectResponse
		select {
		case <-ctx.Done():
			return nil
		case <-conn.Done():
			return nil
		case ack := <-acks:
			msg = ack
		case cmd := <-conn.Out():
			out, ok := commandFor(cmd, contract)
			if !ok {
				h.Logger.WarnContext(ctx, "NodeLink command not sent: the node's contract does not know it",
					"node_id", conn.NodeID, "contract_version", contract, "command_id", cmd.GetCommandId())
				continue
			}
			msg = &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_Command{Command: out}}
		case <-ticker.C:
			msg = &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_Heartbeat{Heartbeat: &daemonv1.Heartbeat{SentAt: timestamppb.New(h.Clock.Now())}}}
		}
		if err := stream.Send(msg); err != nil {
			return err
		}
	}
}

func (h *Handler) receiveLoop(ctx context.Context, stream daemonv1connect.NodeLinkConnectServerStream, conn *Conn, contract string, session int64, acks chan<- *daemonv1.ConnectResponse) error {
	for {
		msg, err := stream.Receive()
		if err != nil {
			return err
		}
		// SPEC-0012 D41: apply the same version gate before processing
		// reports from an older node.
		stripped, ok := ForContract(msg, contract)
		if !ok {
			if !h.Registry.TakeBudget(conn.NodeID, h.Clock.Now()) {
				return linkError(connect.CodeResourceExhausted, apierrors.RateLimited, "inbound message budget exceeded")
			}
			if suppressed, ok := h.streamNewerLog.allow(conn.NodeID, h.Clock, commandDropLogInterval); ok {
				h.Logger.WarnContext(ctx, "NodeLink message newer than the node's contract dropped", "node_id", conn.NodeID,
					"contract_version", contract, "suppressed", suppressed)
			}
			continue
		}
		msg = stripped
		// The budget belongs to the node, not to this stream: a reconnect or
		// a replacing stream continues with what is left (AC-22).
		if !h.Registry.TakeBudget(conn.NodeID, h.Clock.Now()) {
			h.Logger.WarnContext(ctx, "NodeLink inbound budget exceeded; stream closed", "node_id", conn.NodeID)
			return linkError(connect.CodeResourceExhausted, apierrors.RateLimited, "inbound message budget exceeded")
		}
		if event := msg.GetOperationEvent(); event != nil {
			ack, err := h.ProcessOperation(ctx, conn.NodeID, conn.Epoch, event)
			if err != nil {
				return err
			}
			if ack == nil {
				continue
			}
			select {
			case acks <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_OperationEventAck{OperationEventAck: ack}}:
			case <-ctx.Done():
				return nil
			}
			continue
		}
		if batch := msg.GetActivityBatch(); batch != nil {
			ack, err := h.ProcessActivity(ctx, conn.NodeID, conn.Epoch, batch)
			if err != nil {
				return err
			}
			if ack == nil {
				continue
			}
			select {
			case acks <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_ActivityAck{ActivityAck: ack}}:
			case <-ctx.Done():
				return nil
			}
			continue
		}
		if usage := msg.GetBackupsDirUsage(); usage != nil {
			if err := h.backupsDir(ctx, conn.NodeID, conn.Epoch, usage); err != nil {
				return err
			}
			continue
		}
		ack, err := h.process(ctx, conn.NodeID, conn.Epoch, session, msg, func(fields []string) {
			h.Registry.SetUnsupportedNodeSettings(conn, session, fields)
		})
		if err != nil {
			return err
		}
		if ack != nil {
			select {
			case acks <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_EventAck{EventAck: ack}}:
			case <-ctx.Done():
				return nil
			}
		}
	}
}

// ValidateConnectRequest checks everything about a ConnectRequest that
// needs no state: the oneof is set, enums are not UNSPECIFIED, timestamps
// are valid, error codes have their form, sequence numbers are in range.
// Unknown or malformed IDs are not errors: they are dropped (and logged)
// during processing, like messages about other nodes (S-04).
func ValidateConnectRequest(msg *daemonv1.ConnectRequest) error {
	switch m := msg.GetMsg().(type) {
	case *daemonv1.ConnectRequest_Heartbeat:
		if ts := m.Heartbeat.GetSentAt(); ts != nil && !ts.IsValid() {
			return servers.ErrInvalidMessage
		}
		return nil
	case *daemonv1.ConnectRequest_CommandAccepted:
		if !m.CommandAccepted.GetExecutionDeadline().IsValid() {
			return servers.ErrInvalidMessage
		}
		return nil
	case *daemonv1.ConnectRequest_CommandResult:
		return servers.ValidateResult(m.CommandResult)
	case *daemonv1.ConnectRequest_StateChanged:
		ev := m.StateChanged
		if _, err := servers.RuntimeState(ev.GetState()); err != nil || ev.GetSeq() == 0 || ev.GetSeq() > 1<<62 || ev.GetEpoch() == 0 {
			return servers.ErrInvalidMessage
		}
		if ts := ev.GetOccurredAt(); ts != nil && !ts.IsValid() {
			return servers.ErrInvalidMessage
		}
		if !servers.ValidExitReason(ev) {
			return servers.ErrInvalidMessage
		}
		return nil
	case *daemonv1.ConnectRequest_ResourceReport:
		return servers.ValidateReport(m.ResourceReport)
	case *daemonv1.ConnectRequest_BackupProgress:
		return nil // droppable, bounded samples are validated by the consumer.
	case *daemonv1.ConnectRequest_ActivityBatch:
		// SPEC-0008 D51: a malformed batch is refused as a whole and
		// acknowledged with the committed cursor, never a stream error.
		return nil
	case *daemonv1.ConnectRequest_TransferProgress:
		// SPEC-0011 D22: a droppable sample; the consumer checks the
		// transfer's binding (D27) and the attempt.
		return nil
	case *daemonv1.ConnectRequest_UpdateStatus:
		// SPEC-0012 D16: a droppable sample; the consumer checks the run's
		// node and epoch (S-04) and the bounds.
		return nil
	case *daemonv1.ConnectRequest_DiagnosticsChunk:
		// TASK-0581: the consumer checks the run's node and epoch (S-04) and
		// the bounds; an invalid part ends its run, never the stream.
		return nil
	case *daemonv1.ConnectRequest_ServerRuntime:
		// SPEC-0014 D37: a sample; an invalid one is dropped (Process).
		return servers.ValidateServerRuntime(m.ServerRuntime)
	case *daemonv1.ConnectRequest_NodeRuntime:
		if infra.ValidateNodeRuntime(m.NodeRuntime) != nil {
			return servers.ErrInvalidMessage
		}
		return nil
	default:
		return servers.ErrInvalidMessage
	}
}

type streamCommandSummary struct {
	kind      string
	sampleIDs []string
}

type streamCommandLog struct {
	logThrottle
	pending map[string]streamCommandSummary
}

func (h *Handler) logUnknownStreamCommand(ctx context.Context, nodeID, kind, unknownID string) {
	if unknownID == "" {
		return
	}
	l := &h.streamDropLog
	l.mu.Lock()
	summary := l.pending[nodeID]
	switch {
	case summary.kind == "":
		summary.kind = kind
	case summary.kind != kind:
		summary.kind = "mixed"
	}
	if len(summary.sampleIDs) < commandDropSampleSize {
		summary.sampleIDs = append(summary.sampleIDs, unknownID)
	}
	suppressed, ok := l.allowLocked(nodeID, h.Clock, commandDropLogInterval)
	if !ok {
		if l.pending == nil {
			l.pending = make(map[string]streamCommandSummary)
		}
		l.pending[nodeID] = summary
		l.mu.Unlock()
		return
	}
	delete(l.pending, nodeID)
	l.mu.Unlock()
	h.Logger.WarnContext(ctx, "unknown NodeLink stream commands dropped", "node_id", nodeID, "kind", summary.kind,
		"count", suppressed+1, "sample_ids", summary.sampleIDs, "suppressed", suppressed)
}

// Process handles one ConnectRequest of the stream of nodeID in epoch and
// returns the cumulative ack to send, if any. An error closes the stream.
func (h *Handler) Process(ctx context.Context, nodeID string, epoch int64, msg *daemonv1.ConnectRequest) (*daemonv1.EventAck, error) {
	return h.process(ctx, nodeID, epoch, 0, msg, nil)
}

// process is Process for a stream that was opened in a Hello session; 0 is no
// stream.
func (h *Handler) process(ctx context.Context, nodeID string, epoch, session int64, msg *daemonv1.ConnectRequest, onRuntime func([]string)) (*daemonv1.EventAck, error) {
	if err := ValidateConnectRequest(msg); err != nil {
		if msg.GetResourceReport() != nil || msg.GetServerRuntime() != nil || msg.GetNodeRuntime() != nil {
			// A report is a droppable sample (SPEC-0004 D15): an invalid one
			// (S-07 bounds, enums, ranges) is dropped and logged, rate-limited
			// per node, and the link stays up, so one malformed report never
			// takes a node offline.
			h.dropReport(ctx, nodeID, err)
			return nil, nil
		}
		own := false
		if h.Backups != nil {
			var command string
			if result := msg.GetCommandResult(); result != nil {
				command = result.GetCommandId()
			} else if accepted := msg.GetCommandAccepted(); accepted != nil {
				command = accepted.GetCommandId()
			}
			// A malformed command ID can never be an own operation (S-04);
			// it must not reach PostgreSQL (a NUL byte fails the query).
			if ids.Valid(ids.Command, command) {
				var lookupErr error
				own, lookupErr = h.Backups.OwnOperation(ctx, nodeID, epoch, command)
				if lookupErr != nil {
					return nil, h.internal(ctx, "backup report binding", lookupErr)
				}
			}
		}
		if !own {
			return nil, invalidArgument("invalid message")
		}
	}
	switch m := msg.GetMsg().(type) {
	case *daemonv1.ConnectRequest_Heartbeat:
		return nil, h.streamErr(ctx, nodeID, h.Infra.Touch(ctx, nodeID, epoch))
	case *daemonv1.ConnectRequest_CommandAccepted:
		// Malformed command IDs are dropped like unknown ones (S-04) before
		// any handler sees them: a NUL byte would otherwise reach PostgreSQL
		// and fail the stream.
		if !ids.Valid(ids.Command, m.CommandAccepted.GetCommandId()) {
			return nil, nil
		}
		var unknownID string
		err := h.inEpoch(ctx, nodeID, epoch, func(tx pgx.Tx) error {
			if h.NodeSettings != nil {
				if found, err := h.NodeSettings.ApplyStatusTx(ctx, tx, nodeID, epoch, &daemonv1.CommandStatus{CommandId: m.CommandAccepted.GetCommandId(), Open: true}); err != nil || found {
					return err
				}
			}
			// SPEC-0012 D16: an accepted UpdateDaemon is an open entry of its
			// node run (it keeps the run running, like Hello's), not an
			// unknown servers command.
			if h.Updates != nil {
				if found, err := h.Updates.ApplyStatusTx(ctx, tx, nodeID, epoch, &daemonv1.CommandStatus{CommandId: m.CommandAccepted.GetCommandId(), Open: true}); err != nil || found {
					return err
				}
			}
			var deadline time.Time
			if ts := m.CommandAccepted.GetExecutionDeadline(); ts != nil && ts.IsValid() {
				deadline = ts.AsTime()
			}
			// Malformed command IDs are dropped like unknown ones (S-04): a
			// NUL byte would otherwise reach PostgreSQL and fail the stream.
			if h.Backups != nil && ids.Valid(ids.Command, m.CommandAccepted.GetCommandId()) {
				if found, err := h.Backups.ApplyOperationAcceptedTx(ctx, tx, nodeID, epoch, m.CommandAccepted.GetCommandId(), deadline); err != nil || found {
					return err
				}
				if found, err := h.Backups.ApplyManagementAcceptedTx(ctx, tx, nodeID, epoch, m.CommandAccepted.GetCommandId()); err != nil || found {
					return err
				}
			}
			if found, err := h.Revocations.ApplyAccepted(ctx, tx, nodeID, m.CommandAccepted.GetCommandId(), &deadline); err != nil || found {
				return err
			}
			_, err := h.Servers.ApplyAccepted(ctx, tx, nodeID, m.CommandAccepted, func(id string) { unknownID = id })
			return err
		})
		h.logUnknownStreamCommand(ctx, nodeID, "CommandAccepted", unknownID)
		return nil, err
	case *daemonv1.ConnectRequest_CommandResult:
		if !ids.Valid(ids.Command, m.CommandResult.GetCommandId()) {
			return nil, nil
		}
		var malformed malformedValues
		malformed.result(m.CommandResult)
		h.logMalformed(ctx, nodeID, "CommandResult", &malformed)
		// Audit follow-up of TASK-0033 (F11): a result whose processing needs
		// the node row lock (a late resource-update success runs
		// admission; a delete result releases allocations) takes it first,
		// before any command, server or core row; never an upgrade from
		// FOR SHARE after the command row is locked. So does an answer to the
		// node settings, which may restore the node's address (TASK-0539).
		in := h.inEpoch
		if m.CommandResult.GetNodeSettings() != nil || h.Servers.ResultNeedsExclusiveNode(ctx, nodeID, m.CommandResult.GetCommandId()) {
			in = h.inEpochNodeWrite
		}
		var unknownID string
		var nodeResult bool
		err := in(ctx, nodeID, epoch, func(tx pgx.Tx) error {
			// TASK-0581: the runs live in memory and change after the commit.
			if nodeResult = h.Infra.OwnsNodeCommand(nodeID, epoch, m.CommandResult.GetCommandId()); nodeResult {
				return nil
			}
			if h.NodeSettings != nil {
				if found, err := h.NodeSettings.ApplyResultTx(ctx, tx, nodeID, epoch, m.CommandResult); err != nil || found {
					return err
				}
			}
			if h.Updates != nil {
				if found, err := h.Updates.ApplyResultTx(ctx, tx, nodeID, epoch, updateResult(m.CommandResult)); err != nil || found {
					return err
				}
			}
			if h.LinkTokens != nil {
				if found, err := h.LinkTokens.ApplyResultTx(ctx, tx, nodeID, epoch, m.CommandResult); err != nil || found {
					return err
				}
			}
			if h.Backups != nil && ids.Valid(ids.Command, m.CommandResult.GetCommandId()) {
				if found, err := h.Backups.ApplyOperationResultTx(ctx, tx, nodeID, epoch, m.CommandResult); err != nil || found {
					return err
				}
				if found, err := h.Backups.ApplyManagementResultTx(ctx, tx, nodeID, epoch, m.CommandResult); err != nil || found {
					return err
				}
			}
			if found, err := h.Revocations.ApplyResult(ctx, tx, nodeID, m.CommandResult.GetCommandId(), resultCode(m.CommandResult)); err != nil || found {
				return err
			}
			_, err := h.Servers.ApplyStreamResult(ctx, tx, nodeID, m.CommandResult, func(id string) { unknownID = id })
			return err
		})
		if err == nil && nodeResult {
			h.Infra.ApplyNodeResult(nodeID, epoch, m.CommandResult)
		}
		if err == nil && answersSettings(m.CommandResult) {
			h.Infra.NodeAddressChanged()
		}
		h.logUnknownStreamCommand(ctx, nodeID, "CommandResult", unknownID)
		return nil, err
	case *daemonv1.ConnectRequest_DiagnosticsChunk:
		if !ids.Valid(ids.Command, m.DiagnosticsChunk.GetCommandId()) {
			return nil, nil
		}
		var unknownID string
		err := h.inEpoch(ctx, nodeID, epoch, func(pgx.Tx) error {
			if !h.Infra.ApplyDiagnosticsChunk(nodeID, epoch, m.DiagnosticsChunk) {
				unknownID = m.DiagnosticsChunk.GetCommandId()
			}
			return nil
		})
		h.logUnknownStreamCommand(ctx, nodeID, "DiagnosticsChunk", unknownID)
		return nil, err
	case *daemonv1.ConnectRequest_StateChanged:
		var malformed malformedValues
		malformed.exitReason(m.StateChanged)
		h.logMalformed(ctx, nodeID, "ServerStateChanged", &malformed)
		return h.event(ctx, nodeID, epoch, m.StateChanged)
	case *daemonv1.ConnectRequest_ResourceReport:
		var malformed malformedValues
		malformed.report(m.ResourceReport)
		h.logMalformed(ctx, nodeID, "ResourceReport", &malformed)
		return nil, h.resourceReport(ctx, nodeID, epoch, m.ResourceReport)
	case *daemonv1.ConnectRequest_ActivityBatch:
		_, err := h.ProcessActivity(ctx, nodeID, epoch, m.ActivityBatch)
		return nil, err
	case *daemonv1.ConnectRequest_BackupProgress:
		if h.Backups == nil {
			return nil, nil
		}
		var malformed malformedValues
		if !malformed.progress(m.BackupProgress) {
			h.logMalformed(ctx, nodeID, "BackupProgress", &malformed)
			return nil, nil
		}
		return nil, h.inEpoch(ctx, nodeID, epoch, func(tx pgx.Tx) error { return h.Backups.ApplyProgressTx(ctx, tx, nodeID, epoch, m.BackupProgress) })
	case *daemonv1.ConnectRequest_TransferProgress:
		// SPEC-0011 D22, D27: only from the node of that side (S-04).
		return nil, h.inEpoch(ctx, nodeID, epoch, func(tx pgx.Tx) error {
			return h.Servers.ApplyTransferProgress(ctx, tx, nodeID, m.TransferProgress)
		})
	case *daemonv1.ConnectRequest_UpdateStatus:
		// SPEC-0012 D16: a droppable sample, only for a run of this node.
		if h.Updates == nil {
			return nil, nil
		}
		return nil, h.inEpoch(ctx, nodeID, epoch, func(tx pgx.Tx) error {
			return h.Updates.ApplyUpdateStatusTx(ctx, tx, nodeID, epoch, m.UpdateStatus)
		})
	case *daemonv1.ConnectRequest_ServerRuntime:
		// SPEC-0014 D37: the latest sample wins, only for a server of this
		// node (S-04). A replaced stream can still hold one while the node has
		// said Hello again; the stream after that Hello reports every server.
		return nil, h.inNode(ctx, nodeID, epoch, nil, func(tx pgx.Tx, live infra.Liveness) error {
			if session != 0 && live.HelloSession != session {
				return nil
			}
			return h.Servers.ApplyServerRuntime(ctx, tx, nodeID, m.ServerRuntime)
		})
	case *daemonv1.ConnectRequest_NodeRuntime:
		// SPEC-0014 D2, D37, D59, SPEC-0017 D9: the asserted node's own state.
		moved := false
		err := h.inEpochNodeWrite(ctx, nodeID, epoch, func(tx pgx.Tx) error {
			err := h.Infra.SetNodeRuntimeTx(ctx, tx, nodeID, m.NodeRuntime)
			if err != nil || h.NodeSettings == nil {
				return err
			}
			moved, err = h.NodeSettings.ApplyOutcomeTx(ctx, tx, nodeID, epoch, m.NodeRuntime.GetNodeSettingsOutcome())
			return err
		})
		if err == nil {
			h.logHostFacts(ctx, nodeID, errors.Join(infra.CheckHostFacts(m.NodeRuntime), nodesettings.CheckDaemonRows(m.NodeRuntime)))
		}
		if moved && err == nil {
			h.Infra.NodeAddressChanged()
		}
		if err == nil && onRuntime != nil {
			onRuntime(m.NodeRuntime.GetUnsupportedNodeSettings())
		}
		return nil, err
	default:
		return nil, invalidArgument("message not set")
	}
}

// ProcessActivity applies one ActivityBatch of nodeID in its enrollment
// epoch (SPEC-0008 D9, D37, D51): the node's servers only (S-04), the batch
// and the inbox cursor in one transaction, and the cumulative ActivityAck
// returned only after that transaction committed.
func (h *Handler) ProcessActivity(ctx context.Context, nodeID string, epoch int64, b *daemonv1.ActivityBatch) (*daemonv1.ActivityAck, error) {
	if h.Activity == nil {
		return nil, nil
	}
	var out activity.Outcome
	var retry *activity.RetryError
	if err := h.inEpoch(ctx, nodeID, epoch, func(tx pgx.Tx) error {
		var err error
		out, err = h.Activity.ApplyTx(ctx, tx, nodeID, b)
		if errors.As(err, &retry) {
			return fmt.Errorf("%w: %w", errActivityRetry, err)
		}
		return err
	}); err != nil {
		if retry != nil && errors.Is(err, errActivityRetry) {
			// TASK-0068 R3: a retryable event failure rolls the batch back
			// and answers the committed cursor; the daemon resends after
			// its hold and the stream stays up. Ingest rejects an event
			// whose failure keeps recurring (activity.QuarantineAfter).
			h.Logger.WarnContext(ctx, "Node activity batch not applied; the node resends it", "node_id", nodeID, "seq", retry.Seq, "failures", retry.Failures, "error", retry.Err.Error())
			return retry.Ack, nil
		}
		return nil, err
	}
	if out.Refused != nil {
		h.Logger.WarnContext(ctx, "Node activity batch refused", "node_id", nodeID, "reason", out.Refused.Error())
	}
	return out.Ack, nil
}

// inEpoch runs fn in a transaction bound to the node's current epoch; a
// message from a stream of an older epoch is dropped and closes the stream
// (D27). fn must not write the node row: that would upgrade the share lock
// after other rows are locked (inEpochNodeWrite takes it first).
func (h *Handler) inEpoch(ctx context.Context, nodeID string, epoch int64, fn func(tx pgx.Tx) error) error {
	return h.inEpochAfter(ctx, nodeID, epoch, nil, fn)
}

// inEpochNodeWrite is inEpoch for a message that updates the node row or
// that no other transaction of the node may run beside: it takes the node
// row lock (infra.Service.LockNode, the mode of that UPDATE) from the start
// (lock order, internal/panel/doc.go).
func (h *Handler) inEpochNodeWrite(ctx context.Context, nodeID string, epoch int64, fn func(tx pgx.Tx) error) error {
	return h.inEpochAfter(ctx, nodeID, epoch, func(tx pgx.Tx) error { return h.Infra.LockNode(ctx, tx, nodeID) }, fn)
}

// inEpochAfter is inEpoch after lock, which takes the node row in a stronger
// mode than FOR SHARE; nil takes none.
func (h *Handler) inEpochAfter(ctx context.Context, nodeID string, epoch int64, lock, fn func(tx pgx.Tx) error) error {
	return h.inNode(ctx, nodeID, epoch, lock, func(tx pgx.Tx, _ infra.Liveness) error { return fn(tx) })
}

// inNode is inEpochAfter with the liveness of the locked node row.
func (h *Handler) inNode(ctx context.Context, nodeID string, epoch int64, lock func(tx pgx.Tx) error, fn func(tx pgx.Tx, live infra.Liveness) error) error {
	err := db.InTx(ctx, h.Pool, func(tx pgx.Tx) error {
		if lock != nil {
			if err := lock(tx); err != nil {
				return err
			}
		}
		live, err := h.Infra.LockLiveness(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if live.Epoch != epoch {
			return errEpoch
		}
		return fn(tx, live)
	})
	return h.streamErr(ctx, nodeID, err)
}

func (h *Handler) streamErr(ctx context.Context, nodeID string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errEpoch), errors.Is(err, infra.ErrEpochMismatch), errors.Is(err, infra.ErrNodeNotFound):
		h.Logger.WarnContext(ctx, "NodeLink message of an old enrollment epoch dropped; stream closed", "node_id", nodeID)
		return errNodeAuth()
	case errors.Is(err, errActivityRetry):
		return err // answered by ProcessActivity, never a stream error (R3)
	case errors.Is(err, errGap):
		return linkError(connect.CodeFailedPrecondition, apierrors.BadRequest, "event sequence gap")
	case errors.Is(err, servers.ErrInvalidMessage):
		return invalidArgument("invalid message")
	default:
		return h.internal(ctx, "process", err)
	}
}

var errGap = errors.New("nodelink: event sequence gap")

// errActivityRetry marks a retryable node activity event failure (R3).
var errActivityRetry = errors.New("nodelink: activity event retry")

// event processes one ServerStateChanged in order: only the cursor's epoch
// and seq = cursor + 1, in the same transaction as its effect (D6, D19).
// Duplicates are ignored; a gap closes the stream with failed_precondition;
// another epoch closes it with node_auth_failed.
func (h *Handler) event(ctx context.Context, nodeID string, epoch int64, ev *daemonv1.ServerStateChanged) (*daemonv1.EventAck, error) {
	var ack *daemonv1.EventAck
	err := db.InTx(ctx, h.Pool, func(tx pgx.Tx) error {
		live, err := h.Infra.LockLiveness(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		q := store.New(tx)
		cur, err := q.LockCursor(ctx, nodeID)
		if err != nil {
			return fmt.Errorf("cursor: %w", err)
		}
		if live.Epoch != epoch || cur.Epoch != epoch || ev.GetEpoch() != uint64(epoch) { //nolint:gosec // epoch >= 1
			return errEpoch
		}
		seq := int64(ev.GetSeq()) //nolint:gosec // bounded above
		switch {
		case seq <= cur.Seq:
			ack = &daemonv1.EventAck{Epoch: ev.GetEpoch(), Seq: uint64(cur.Seq)} //nolint:gosec // seq >= 0
			return nil
		case seq > cur.Seq+1:
			return errGap
		}
		if _, err := h.Servers.ApplyStateChange(ctx, tx, nodeID, ev); err != nil {
			return err
		}
		n, err := q.AdvanceCursor(ctx, store.AdvanceCursorParams{NodeID: nodeID, Epoch: epoch, Seq: seq})
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("cursor moved concurrently")
		}
		ack = &daemonv1.EventAck{Epoch: ev.GetEpoch(), Seq: ev.GetSeq()}
		return nil
	})
	if err := h.streamErr(ctx, nodeID, err); err != nil {
		return nil, err
	}
	return ack, nil
}

// Prune deletes jti records past their retention plus JTIPruneGrace.
func (h *Handler) Prune(ctx context.Context) error {
	_, err := store.New(h.Pool).PruneJTIs(ctx, h.Clock.Now().Add(-JTIPruneGrace))
	return err
}
