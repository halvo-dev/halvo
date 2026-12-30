// Package servers is the servers module (P-SRV-01/03/04, SPEC-0001
// § Behavior 4–6, § Command lifecycle): server creation through the
// transactional outbox, power commands with last_command, console tokens,
// and the panel side of the command lifecycle (D18, D25, D27).
//
// provisioning, runtime_state and last_command are separate; a command
// result never writes runtime_state (only events and the Hello snapshot do).
package servers

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups/restoreview"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// Limits (SPEC-0001 § Limits, § Command lifecycle).
const (
	MaxServersPerNode = 100 // D23, a quota under S-11 (D26)
	PowerExpiry       = 60 * time.Second
	CreateExpiry      = 72 * time.Hour
	// ResendAfter: the delivery job resends a command without
	// CommandAccepted after this.
	ResendAfter = 60 * time.Second
	// LostGrace: an accepted command without result this long after its
	// execution deadline becomes command_lost.
	LostGrace = 60 * time.Second
)

// Actions, statuses and states as stored and sent.
const (
	ActionCreate    = "create"
	ActionStart     = "start"
	ActionStop      = "stop"
	ActionInstall   = "install"
	ActionReinstall = "reinstall"
	// SPEC-0005 D31, D32.
	ActionRestart = "restart"
	ActionKill    = "kill"
	ActionDelete  = "delete"

	StatusPending   = "pending"
	StatusSent      = "sent"
	StatusAccepted  = "accepted"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusExpired   = "expired"

	ProvisioningPending = "pending"
	ProvisioningReady   = "ready"
	ProvisioningFailed  = "failed"

	StateUnknown = "unknown"
)

var errNotFound = problem.New(apierrors.NotFound, "The server does not exist.")

// Limits of a server.
type Limits struct {
	MemoryMiB  int32
	CPUPercent int32
	DiskMiB    int32
	// Explicit unlimited flags (SPEC-0004 D40); the numbers stay stored.
	UnlimitedDisk bool
	UnlimitedCPU  bool
	// SwapMiB is extra swap above RAM: 0 disables swap, -1 is unlimited.
	// Pids is the server's PID limit, 0 inherits the node default
	// (TASK-0508, TASK-0534).
	SwapMiB int32
	Pids    int32
}

// Command is the last command of a server.
type Command struct {
	ID          string
	Action      string
	Status      string
	ErrorCode   *string
	CreatedAt   time.Time
	CompletedAt *time.Time
}

// Server is a server as the API shows it.
type Server struct {
	BackupLimit   int64
	DatabaseLimit int64
	// ScheduleCount is the number of the server's schedules (at most 20,
	// SPEC-0007; TASK-0063 follow-up, filled by TASK-0072).
	ScheduleCount         int64
	RestoreState          *string
	RestoreID             *string
	RestoreProgress       json.RawMessage
	RestoreResult         *restoreview.Result
	ID                    string
	Name                  string
	NodeID                string
	OwnerID               string
	Egg                   string // deprecated field (D30): halvo-test-server or egg_id
	EggID                 string
	ImageLabel            string
	StartupLabel          string
	ContainerPort         int32
	Limits                Limits
	Container             ContainerSettings
	Generation            int64
	Provisioning          string
	ProvisioningErrorCode *string
	RuntimeState          string
	InstallState          string
	InstallErrorCode      *string
	Install               InstallInfo
	CreatedAt             time.Time
	LastCommand           *Command
	NodeOnline            bool
	NodeLastSeenAt        *time.Time
	// SPEC-0004 (TASK-0033).
	CPU                       CPU
	JVM                       JVMSettings
	RestartRequired           bool
	RestartRequiredFields     []string
	RestartRequiredGeneration *int64
	LastExit                  *Exit
	EffectiveStartup          json.RawMessage
	Applied                   *Applied
	QuotaRepairPending        bool
	StorageMigration          *infra.Migration
	// SPEC-0005 (TASK-0043): allocations and network (D1, D8, D10), the
	// read schema of suspension and deletion (D61).
	ObservedGeneration  int64
	PrimaryAllocationID *string
	AllocationLimit     *int32
	ForceOutgoingIP     bool
	SuspendedAt         *time.Time
	DeletionState       *string
	// NetworkMode is one of the modes in network.go (SPEC-0013 D1,
	// SPEC-0017 D3, D4). NetworkName is the Docker network of a custom server,
	// else nil.
	NetworkMode string
	NetworkName *string
	// StartupCommand is the server's own startup line, unrendered; nil while
	// the egg's is in force. With SkipInstall no install runs a script
	// (TASK-0535).
	StartupCommand *string
	SkipInstall    bool
	// ConfigGeneration counts the changes made on the server (TASK-0535). The API
	// shows it as generation and checks expected_generation against it.
	// Generation is the number the node knows, which the panel also raises on its
	// own to make the node load the spec again.
	ConfigGeneration int64
	// SPEC-0005 (TASK-0047): the caller's view, filled by personalize
	// (D22, D43, D52).
	Access               string
	SubuserID            *string
	EffectivePermissions []permissions.Permission
	// SPEC-0005 (TASK-0048): details (D24), the custom image (D26) and the
	// deletion state's error and re-queue state (D32, D62).
	Description       string
	ExternalID        *string
	CustomImage       *string
	DeletionErrorCode *string
	DeletionAttempts  int32
	DeletionRetryAt   *time.Time
	// SPEC-0011 D1, D29 (P-SRV-04): a non-terminal transfer exists; filled
	// by decorate.
	Transferring bool
	// NodeMaintenance is SPEC-0014 D70 (TASK-0183): the server's node is in
	// maintenance mode; filled by decorate.
	NodeMaintenance bool
	// IconUpdatedAt is when the server's own icon was last set and
	// EffectiveIconUpdatedAt when the icon Icon returns was: the own one's,
	// else the egg's. nil without one; filled by decorate (TASK-0571).
	IconUpdatedAt          *time.Time
	EffectiveIconUpdatedAt *time.Time
	// renderPrimaryIP and renderPrimaryPort are the primary allocation's
	// address and port for the panel's render check only (withPrimary);
	// "" and 0 without a primary, as the daemon renders them.
	renderPrimaryIP   string
	renderPrimaryPort int32
	// storedStartup is effective_startup as stored, also a key-only entry
	// (the ordering of start outcomes, reports.go).
	storedStartup json.RawMessage
	// SPEC-0014 D1, D23, D37, D56 (TASK-0136), filled by decorate: the
	// crash policy, the IO weight, the latest runtime report and whether
	// the node's contract minor is too old for the server or its egg.
	CrashPolicy  CrashPolicy
	IOWeight     int32
	Runtime      Runtime
	NodeOutdated bool
	// Lifecycle are the stored settings (TASK-0535), filled by decorate;
	// CrashPolicy is the policy in force on the node.
	Lifecycle Lifecycle
	// specSyncOnly: what the node does not have yet is only what a spec sync
	// brings (spec_sync.go); filled by decorate.
	specSyncOnly bool
	// ReportsPendingStart: the node says when a start waits (TASK-0653), so
	// Runtime.PendingStart nil means that none does.
	ReportsPendingStart bool
	// Filled by decorate: values computed from the node, the egg and the
	// other resource tables.
	Extra *Extra
}

// Exit is the last exit of a server (D19).
type Exit struct {
	Reason     string
	ExitCode   *int32
	OccurredAt time.Time
}

// InstallInfo is the current install attempt of a server (D43); only
// AdminServer shows it.
type InstallInfo struct {
	CommandID    *string
	ExitCode     *int32
	LogTail      []string
	LogTruncated bool
	StartedAt    *time.Time
	FinishedAt   *time.Time
}

// DeliverCommandArgs is the River job that delivers one command (the
// transactional outbox, D2).
type DeliverCommandArgs struct {
	CommandID string `json:"command_id"`
}

// Kind implements river.JobArgs.
func (DeliverCommandArgs) Kind() string { return "servers.deliver_command" }

// Inserter enqueues River jobs inside a transaction.
type Inserter interface {
	InsertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error
}

// CommandSender hands a command to a node's NodeLink stream (the
// connection registry). It is called only by the delivery job, never inside
// a transaction.
type CommandSender interface {
	Send(ctx context.Context, nodeID string, cmd *daemonv1.Command) error
}

// SigningKey signs data-path tokens.
type SigningKey interface {
	Sign(req tokens.DataPathRequest, now time.Time) (secret.Secret, tokens.DataPathClaims, error)
}

// Deps are the service's collaborators.
type Deps struct {
	Backups  BackupLifecycle
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Infra    *infra.Service
	Auth     *auth.Service
	Authz    *authz.Authorizer
	Inserter Inserter
	Sender   CommandSender
	Signer   SigningKey
	Eggs     EggSource
	// Icons processes and fetches icon pictures (TASK-0571); it is shared
	// with the eggs module.
	Icons *icon.Service

	// Node settings are read or sent outside server write transactions.
	NodeSettingsSnapshot func(context.Context, string, int64) (*daemonv1.NodeSettings, error)
	PushNodeSettings     func(context.Context, string)

	// Resolver resolves allocation hostnames (SPEC-0005 D2); nil uses the
	// system resolver.
	Resolver infra.Resolver
	// Subusers is the subuser service of authz (SPEC-0005 § Behavior 4),
	// wired after the revoker (SetSubusers).
	Subusers *authz.Subusers
	// Wait blocks for d or until ctx ends (the response floor of D52);
	// nil uses a timer. Tests inject a recorder (no real sleep).
	Wait func(ctx context.Context, d time.Duration) error
	// Revoker is authz.RevokeServer for the lifecycle triggers of S-03
	// (owner change, suspension, deletion; SPEC-0005 D19), wired after the
	// revoker (SetRevoker).
	Revoker ServerRevoker
	// Databases drops a deleted server's game databases (SPEC-0007 D23);
	// nil without the databases module.
	Databases DatabaseLifecycle
	// Recorder records the module's activity events in the change's
	// transaction (SPEC-0008 D6, D57); nil records nothing.
	Recorder genactivity.Recorder
	// ScheduleCount counts the schedules of a page of servers for
	// Server.schedule_count through the schedules module, which owns that
	// schema (D57; review N2), in one statement (TASK-0228), wired after it
	// (SetScheduleCount); nil counts 0, a server absent from the map 0.
	ScheduleCount func(ctx context.Context, q db.DBTX, serverIDs []string) (map[string]int64, error)
	// SPEC-0011 (TASK-0105): the backup module's side of a transfer, the
	// transfers.concurrency setting (nil: the default 2) and the master key
	// that seals a transfer attempt's stream token (S-13).
	TransferBackups     TransferBackups
	TransferConcurrency func(ctx context.Context, q db.DBTX) (int, error)
	Master              secret.Secret
	// EditorMaxBytes reads the setting files.editor_max_bytes for the files
	// token (TASK-0691); nil leaves the limit out of it.
	EditorMaxBytes func(ctx context.Context, q db.DBTX) (int64, error)
}

// SetScheduleCount wires the schedules module's count (set once at startup).
func (s *Service) SetScheduleCount(fn func(ctx context.Context, q db.DBTX, serverIDs []string) (map[string]int64, error)) {
	s.ScheduleCount = fn
}

// Service is the servers module's public interface.
type Service struct {
	Deps
	// Hooks are the pause points of the credential race tests (SPEC-0003
	// AC-36).
	Hooks hook.Hooks
	// beforeCommit, if set, runs at the end of the create and power
	// transactions (rollback tests, AC-24).
	beforeCommit atomic.Pointer[func(ctx context.Context, tx pgx.Tx) error]
	// renderChecks counts the runs of the shared create-path validator
	// (SPEC-0005 D51, the test seam of AC-48).
	renderChecks atomic.Int64
	// txGrants is the transaction-backed grant source of the locked
	// re-checks (lockedauthz.go).
	txGrants TxGrants
	// OwnerChanged, if set, runs in the owner change's transaction after
	// the server row lock (SPEC-0008 D46 (4): the webhooks module
	// deactivates the server's webhooks).
	OwnerChanged func(ctx context.Context, tx pgx.Tx, serverID string) error
	// DescriptionEditable reads servers.description_editable (SPEC-0010
	// D18, P-BASE-04; TASK-0092): false refuses a description change on
	// the client route (the admin details route is unaffected); nil allows
	// it.
	DescriptionEditable func(ctx context.Context) (bool, error)
}

// asProblem is errors.As for a problem.
func asProblem(err error, p **problem.Error) bool { return errors.As(err, p) }

// NewService returns the servers service.
func NewService(d Deps) (*Service, error) {
	if d.Pool == nil || d.Clock == nil || d.Infra == nil || d.Auth == nil || d.Authz == nil || d.Inserter == nil || d.Eggs == nil {
		return nil, errors.New("servers: missing dependency")
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{Deps: d}, nil
}

// SetSender wires the connection registry (set once at startup).
func (s *Service) SetSender(sender CommandSender) { s.Sender = sender }

// SetSubusers wires the subuser service (set once at startup; it needs the
// revoker, which needs this service).
func (s *Service) SetSubusers(sub *authz.Subusers) { s.Subusers = sub }

// CreateInput is a validated create request.
type CreateInput struct {
	BackupLimit  int     `json:"backup_limit"`
	FromBackupID *string `json:"from_backup_id"`
	Name         string  `json:"name"`
	NodeID       string  `json:"node_id"`
	Egg          string  `json:"egg"`
	OwnerID      *string `json:"owner_id"`
	Limits       struct {
		MemoryMiB     int32 `json:"memory_mib"`
		CPUPercent    int32 `json:"cpu_percent"`
		DiskMiB       int32 `json:"disk_mib"`
		UnlimitedDisk bool  `json:"unlimited_disk"`
		UnlimitedCPU  bool  `json:"unlimited_cpu"`
		// omitempty keeps the request hash of an Idempotency-Key stored
		// before TASK-0534.
		SwapMiB int32 `json:"swap_mib,omitempty"`
		Pids    int32 `json:"pids,omitempty"`
	} `json:"limits"`
	// Container is TASK-0534: nil inherits every node default.
	Container *ContainerSettings `json:"container_settings,omitempty"`
	// SPEC-0004: CPU mode (default shared), JVM settings (default auto) and
	// the contention acknowledgement of D46/D51.
	CPU           CPU         `json:"cpu"`
	JVM           JVMSettings `json:"jvm"`
	Confirm       bool        `json:"confirm_unlimited_cpu_contention"`
	EggID         *string     `json:"egg_id"`
	ContainerPort *int32      `json:"container_port"`
	ImageLabel    *string     `json:"image_label"`
	StartupLabel  *string     `json:"startup_label"`
	// Variables are secret.Secret: any of them may be a hidden variable
	// (D19, D41, S-13); they are never logged.
	Variables []VariableInput `json:"-"`
	// StartupCommand needs admin.servers.startup as well. omitempty here and
	// below keeps the request hash of a key stored before TASK-0535.
	StartupCommand    *string `json:"startup_command,omitempty"`
	SkipInstall       bool    `json:"skip_install"`
	StartOnCompletion bool    `json:"start_on_completion,omitempty"`
	// CustomImage takes the place of the egg's image and needs
	// admin.servers.startup as well; IOWeight nil is the default (TASK-0528).
	CustomImage *string `json:"custom_image,omitempty"`
	IOWeight    *int32  `json:"io_weight,omitempty"`
	// The lifecycle settings (SPEC-0017 D1, D2); nil is the default.
	OOMKiller *bool           `json:"oom_killer,omitempty"`
	Crash     *CrashOverrides `json:"crash_overrides,omitempty"`
	Timezone  *string         `json:"timezone,omitempty"`
	Autostart *bool           `json:"autostart,omitempty"`
	// NetworkMode "" is the default network of the node (SPEC-0017 D3 to D5);
	// NetworkName is the Docker network of the mode custom.
	NetworkMode string `json:"network_mode,omitempty"`
	NetworkName string `json:"network_name,omitempty"`
	// SPEC-0005 (TASK-0043): allocations at create (D5), the client
	// self-service limit (D8) and forced egress (D10).
	Allocations     *AllocationSelection `json:"allocations"`
	AllocationLimit *int32               `json:"allocation_limit"`
	ForceOutgoingIP bool                 `json:"force_outgoing_ip"`
	// SPEC-0005 (TASK-0048): description and external ID (D24).
	Description string  `json:"description"`
	ExternalID  *string `json:"external_id"`
	// SPEC-0007 D18: 0–100, absent means 0 (databases disabled).
	DatabaseLimit int `json:"database_limit"`
	// Deploy is SPEC-0014 D21, D65 (TASK-0136): the panel picks the node
	// (NodeID empty until then) and one allocation.
	Deploy *DeployInput `json:"deploy"`
}

// lifecycle are the requested lifecycle settings over the defaults.
func (in CreateInput) lifecycle() Lifecycle {
	l := DefaultLifecycle()
	if in.OOMKiller != nil {
		l.OOMKiller = *in.OOMKiller
	}
	if in.Crash != nil {
		l.Crash = *in.Crash
	}
	if in.Autostart != nil {
		l.Autostart = *in.Autostart
	}
	l.Timezone = in.Timezone
	return l
}

// VariableInput is one requested variable value.
type VariableInput struct {
	EnvName string
	Value   secret.Secret
}

// Encoder renders the 201 response body of a created server; the bytes are
// stored for Idempotency-Key replays.
type Encoder func(Server) ([]byte, error)

// CreateResult is the response of a create: the stored body is replayed
// as-is for a repeated Idempotency-Key.
type CreateResult struct {
	Body     []byte
	Replayed bool
}

var errReplay = errors.New("idempotent replay")

// Create inserts the server, its CreateServer command and the delivery job
// in one transaction (AC-24) after checking admin.servers.create (S-01) and
// the per-node quota under the node row lock (S-11, D26). Nothing is sent
// to the node before commit.
func (s *Service) Create(ctx context.Context, subj authz.Subject, in CreateInput, idemKey *string, encode Encoder) (CreateResult, error) {
	// SPEC-0014 D65: exactly one of node_id and deploy; deploy is never
	// combined with a backup source (node-local) or explicit allocations.
	var deployScope authz.NodeScope
	switch {
	case in.Deploy != nil && in.NodeID != "":
		return CreateResult{}, problem.Validation(problem.Field("/deploy", apierrors.ValidationFailed))
	case in.Deploy == nil && in.NodeID == "":
		return CreateResult{}, problem.Validation(problem.Field("/node_id", apierrors.ValidationFailed))
	case in.Deploy != nil && in.FromBackupID != nil:
		return CreateResult{}, problem.Validation(problem.Field("/deploy", apierrors.ValidationFailed))
	case in.Deploy != nil && in.Allocations != nil:
		return CreateResult{}, problem.Validation(problem.Field("/allocations", apierrors.ValidationFailed))
	case in.Deploy != nil:
		var err error
		if deployScope, err = s.deployScope(ctx, subj, createPermissions(in)...); err != nil {
			return CreateResult{}, err
		}
	}
	// S-01, D40: every permission the values need, before one is used.
	if in.Deploy == nil {
		for _, p := range createPermissions(in) {
			if err := s.adminTargetNodeCheck(ctx, subj, p, in.NodeID); err != nil {
				return CreateResult{}, err
			}
		}
	}
	// A restore replaces the first install only, so it is not the stored switch.
	skipInstall := in.SkipInstall
	if in.FromBackupID != nil {
		if err := s.adminTargetNodeCheck(ctx, subj, permissions.AdminBackupsManage, in.NodeID); err != nil {
			return CreateResult{}, err
		}
		in.SkipInstall = true
	}
	if in.BackupLimit < 0 || in.BackupLimit > 1000 {
		return CreateResult{}, problem.Validation(problem.Field("/backup_limit", apierrors.ValidationFailed))
	}
	if in.DatabaseLimit < 0 || in.DatabaseLimit > 100 {
		return CreateResult{}, problem.Validation(problem.Field("/database_limit", apierrors.ValidationFailed))
	}
	if in.CPU.Mode == "" {
		in.CPU.Mode = CPUShared
	}
	if in.JVM.Mode == "" {
		in.JVM = DefaultJVM()
	}
	if in.JVM.ExtraFlags == nil {
		in.JVM.ExtraFlags = []string{}
	}
	owner := subj.UserID
	if in.OwnerID != nil {
		owner = *in.OwnerID
	}
	if err := checkForcedEgress(in.NetworkMode); err != nil && in.ForceOutgoingIP {
		return CreateResult{}, err
	}
	reqHash := hashInput(in)
	now := s.Clock.Now()
	srv := Server{
		ID: ids.New(ids.Server), Name: in.Name, NodeID: in.NodeID, OwnerID: owner, Egg: in.Egg,
		Limits: Limits{MemoryMiB: in.Limits.MemoryMiB, CPUPercent: in.Limits.CPUPercent, DiskMiB: in.Limits.DiskMiB,
			UnlimitedDisk: in.Limits.UnlimitedDisk, UnlimitedCPU: in.Limits.UnlimitedCPU,
			SwapMiB: in.Limits.SwapMiB, Pids: in.Limits.Pids},
		CPU: in.CPU, JVM: in.JVM, RestartRequiredFields: []string{},
		Generation: 1, ConfigGeneration: 1, Provisioning: ProvisioningPending, RuntimeState: StateUnknown, CreatedAt: now,
		Install:        InstallInfo{LogTail: []string{}},
		StartupCommand: in.StartupCommand, SkipInstall: skipInstall, Lifecycle: in.lifecycle(), CustomImage: in.CustomImage,
	}
	if in.Container != nil {
		srv.Container = *in.Container
	}
	cmdID := ids.New(ids.Command)
	srv.LastCommand = &Command{ID: cmdID, Action: ActionCreate, Status: StatusPending, CreatedAt: now}

	var res CreateResult
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		// There is no server row yet: the key comes after the node and the egg.
		// Whoever holds one of them can wait for a server.
		var values []VariableInput
		var def format.Definition
		replay, err := s.withIdempotencyKey(ctx, tx, subj, idemKey, reqHash, func() error {
			// SPEC-0014 D21 (S-11): the deploy choice, under the candidates'
			// node locks in node-ID order, held until commit.
			if in.Deploy != nil {
				if err := validateCPU(resourceInput{Limits: srv.Limits, CPU: srv.CPU, JVM: srv.JVM}); err != nil {
					return err
				}
				if err := s.placeDeploy(ctx, tx, subj, deployScope, &in, srv); err != nil {
					return err
				}
				srv.NodeID = in.NodeID
			}
			if err := s.Infra.LockNode(ctx, tx, in.NodeID); err != nil {
				return err
			}
			// SPEC-0006 D114: no new server on a decommissioned node.
			if lost, err := s.Infra.Decommissioned(ctx, tx, in.NodeID); err != nil {
				return err
			} else if lost {
				return problem.New(apierrors.Conflict, "The node is decommissioned; re-enroll it before creating servers on it.")
			}
			n, err := q.CountServersOnNode(ctx, in.NodeID)
			if err != nil {
				return err
			}
			if n >= MaxServersPerNode {
				return problem.New(apierrors.NodeFull, "The node already has the maximum number of servers.")
			}
			if values, def, err = s.resolveEgg(ctx, tx, in, &srv); err != nil {
				return err
			}
			if err := lockUsers(ctx, tx, owner, subj.UserID); err != nil {
				return err
			}
			if ok, err := s.Auth.UserExists(ctx, tx, owner); err != nil {
				return err
			} else if !ok {
				return problem.New(apierrors.NotFound, "The owner does not exist.")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if replay != nil {
			res = *replay
			return errReplay
		}
		network, err := s.networkForCreate(ctx, tx, subj, in)
		if err != nil {
			return err
		}
		srv.NetworkMode, srv.NetworkName = network.Mode, network.stored()
		// SPEC-0002 D72: before the server or anything that belongs to it is
		// written. The node row is locked, so the answer holds until commit.
		node, err := s.Infra.GetNode(ctx, tx, srv.NodeID)
		if err != nil {
			return err
		}
		if err := cmp.Or(requireContainerSupport(node, srv), requireEggSupport(node, def), requireLifecycleSupport(node, DefaultLifecycle(), srv.Lifecycle)); err != nil {
			return err
		}
		if err := validateCPU(resourceInput{Limits: srv.Limits, CPU: srv.CPU, JVM: srv.JVM}); err != nil {
			return err
		}
		nodeRes, err := s.Infra.NodeResources(ctx, tx, srv.NodeID)
		if err != nil {
			return err
		}
		vals := make(map[string]string, len(values))
		for _, v := range values {
			vals[v.EnvName] = v.Value.Reveal()
		}
		// SPEC-0005 D5, D37, D46: the allocations are locked after the egg
		// and before the server row; the node row is held exclusively.
		var allocs []infra.Allocation
		if network.pool != nil {
			var a infra.Allocation
			a, err = s.addressForCreate(ctx, tx, srv, network, in.Allocations)
			allocs = []infra.Allocation{a}
		} else {
			allocs, err = s.selectForCreate(ctx, tx, srv.ID, srv.NodeID, nodeRes, in.Allocations)
		}
		if err != nil {
			return err
		}
		// The render check sees the primary the daemon will render
		// (server.primary_ip, server.primary_port; SPEC-0005 D6).
		check := srv
		if len(allocs) > 0 {
			check.renderPrimaryIP, check.renderPrimaryPort = allocs[0].IP, allocs[0].Port
		}
		if err := s.validateRender(def, check, vals, nodeRes); err != nil {
			return err
		}
		if err := q.InsertServer(ctx, store.InsertServerParams{
			ID: srv.ID, Name: srv.Name, NodeID: srv.NodeID, OwnerID: owner, Egg: srv.Egg,
			MemoryMib: srv.Limits.MemoryMiB, CpuPercent: srv.Limits.CPUPercent, DiskMib: srv.Limits.DiskMiB,
			LastCommandID: &cmdID, CreatedAt: now, EggID: &srv.EggID, ImageLabel: &srv.ImageLabel,
			StartupLabel: &srv.StartupLabel, ContainerPort: &srv.ContainerPort, InstallState: &srv.InstallState,
			UnlimitedDisk: srv.Limits.UnlimitedDisk, UnlimitedCpu: srv.Limits.UnlimitedCPU, CpuMode: srv.CPU.Mode,
			DedicatedCores: srv.CPU.DedicatedCores, JvmMode: srv.JVM.Mode, JvmProfile: srv.JVM.Profile,
			JvmExtraFlags: flagsJSON(srv.JVM.ExtraFlags), Description: in.Description, ExternalID: in.ExternalID,
			SwapMib: srv.Limits.SwapMiB, Pids: optPids(srv.Limits.Pids), ContainerSettings: srv.Container.stored(),
		}); err != nil {
			if externalIDViolation(err) {
				return errExternalIDTaken
			}
			return err
		}
		srv.Description, srv.ExternalID = in.Description, in.ExternalID
		if _, err := tx.Exec(ctx, `UPDATE servers.servers SET backup_limit=$2,from_backup_id=$3,database_limit=$4 WHERE id=$1`, srv.ID, in.BackupLimit, in.FromBackupID, in.DatabaseLimit); err != nil {
			return err
		}
		if err := q.SetServerStartupSettings(ctx, store.SetServerStartupSettingsParams{ID: srv.ID, StartupCommand: srv.StartupCommand, SkipInstall: srv.SkipInstall}); err != nil {
			return dbErr("set startup settings", err)
		}
		if in.CustomImage != nil || in.IOWeight != nil {
			if _, err := tx.Exec(ctx, `UPDATE servers.servers SET custom_image = $2, io_weight = coalesce($3, io_weight) WHERE id = $1`, srv.ID, in.CustomImage, in.IOWeight); err != nil {
				return dbErr("set image and io weight", err)
			}
		}
		if err := setNetworkMode(ctx, tx, srv); err != nil {
			return err
		}
		if err := setLifecycle(ctx, tx, srv.ID, srv.Lifecycle); err != nil {
			return err
		}
		// S-11, D42, D46, D49: memory, disk and core admission under the
		// node row lock, the new server counted with its values.
		if err := s.admit(ctx, tx, subj, nodeRes, Server{ID: srv.ID, NodeID: srv.NodeID}, srv, in.Confirm, nil, false); err != nil {
			return err
		}
		for _, v := range values {
			if err := q.InsertServerVariable(ctx, store.InsertServerVariableParams{
				ServerID: srv.ID, EggID: srv.EggID, EnvName: v.EnvName, Value: v.Value.Reveal(),
			}); err != nil {
				return err
			}
		}
		// D45: the server exists without a primary; assign, primary last.
		if err := s.assignForCreate(ctx, tx, srv, allocs, in.AllocationLimit, in.ForceOutgoingIP); err != nil {
			return err
		}
		if len(allocs) > 0 {
			srv.PrimaryAllocationID = &allocs[0].ID
		}
		srv.AllocationLimit, srv.ForceOutgoingIP = in.AllocationLimit, in.ForceOutgoingIP
		if in.FromBackupID != nil {
			if s.Backups == nil {
				return problem.New(apierrors.BackupTargetUnavailable, "Backup service unavailable.")
			}
			if err := s.Backups.ValidateSourceTx(ctx, tx, in.NodeID, *in.FromBackupID); err != nil {
				return err
			}
		}
		if err := s.insertCommand(ctx, tx, cmdID, srv, ActionCreate, now.Add(CreateExpiry), now); err != nil {
			return err
		}
		if in.StartOnCompletion {
			if err := q.SetStartOnCompletion(ctx, srv.ID); err != nil {
				return err
			}
		}
		p, err := activity.Properties(genactivity.AdminServerCreateProperties{CommandId: cmdID, NodeId: srv.NodeID, EggId: srv.EggID})
		if err != nil {
			return err
		}
		if err := s.recordAdmin(ctx, tx, subj, srv.ID, genactivity.AdminServerCreate, p,
			serverSubject(srv.ID), subject("node", srv.NodeID), subject("egg", srv.EggID)); err != nil {
			return err
		}
		srv.NodeOnline, srv.NodeLastSeenAt = node.Online(now), node.LastSeenAt
		view := []Server{srv}
		if err := s.decorate(ctx, tx, view); err != nil {
			return err
		}
		if err := s.personalize(ctx, tx, subj, view); err != nil {
			return err
		}
		body, err := encode(view[0])
		if err != nil {
			return err
		}
		if err := s.storeIdempotency(ctx, tx, subj, idemKey, body); err != nil {
			return err
		}
		res = CreateResult{Body: body}
		if fn := s.beforeCommit.Load(); fn != nil && *fn != nil {
			return (*fn)(ctx, tx)
		}
		return nil
	})
	if errors.Is(err, errReplay) {
		return res, nil
	}
	if err != nil {
		if externalIDViolation(err) {
			return CreateResult{}, errExternalIDTaken // D24: a concurrent create took it
		}
		return CreateResult{}, err
	}
	return res, nil
}

func (s *Service) insertCommand(ctx context.Context, tx pgx.Tx, cmdID string, srv Server, action string, expires, now time.Time) error {
	if err := store.New(tx).InsertCommand(ctx, store.InsertCommandParams{
		ID: cmdID, ServerID: srv.ID, NodeID: srv.NodeID, Action: action, Generation: srv.Generation,
		ExpiresAt: expires, CreatedAt: now,
	}); err != nil {
		return err
	}
	return s.Inserter.InsertTx(ctx, tx, DeliverCommandArgs{CommandID: cmdID}, nil)
}

// hashInput hashes the whole request for Idempotency-Key replays; the
// variable values are part of the hash, never of a log or error.
func hashInput(in CreateInput) [32]byte {
	type v struct{ EnvName, Value string }
	vars := make([]v, 0, len(in.Variables))
	for _, x := range in.Variables {
		vars = append(vars, v{x.EnvName, x.Value.Reveal()})
	}
	b, _ := json.Marshal(struct { //nolint:errchkjson // plain structs
		In   CreateInput
		Vars []v
	}{in, vars})
	return sha256.Sum256(b)
}

func ptr[T any](v T) *T { return &v }

// denied maps an authz result to the API: ErrDenied is 403, anything else
// fails closed as internal.
func denied(err error) error {
	if errors.Is(err, authz.ErrDenied) {
		return problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	return err
}

func (s *Service) load(ctx context.Context, dbtx db.DBTX, serverID string) (Server, error) {
	if !ids.Valid(ids.Server, serverID) {
		return Server{}, errNotFound
	}
	r, err := store.New(dbtx).GetServer(ctx, serverID)
	if db.IsNoRows(err) {
		return Server{}, errNotFound
	}
	if err != nil {
		return Server{}, err
	}
	return fromRow(store.ListServersByOwnerRow(r)), nil
}

func fromRow(r store.ListServersByOwnerRow) Server {
	srv := Server{
		ID: r.ID, Name: r.Name, NodeID: r.NodeID, OwnerID: r.OwnerID, Egg: r.Egg,
		Limits:     Limits{MemoryMiB: r.MemoryMib, CPUPercent: r.CpuPercent, DiskMiB: r.DiskMib},
		Generation: r.Generation, ConfigGeneration: r.ConfigGeneration, Provisioning: r.Provisioning, ProvisioningErrorCode: r.ProvisioningErrorCode,
		RuntimeState: r.RuntimeState, CreatedAt: r.CreatedAt,
		// A row written by M1 code (self-update rollback) has no egg columns:
		// it is a server of the migrated test-server egg (D30).
		EggID: eggs.TestServerEggID, ImageLabel: testServerImage, StartupLabel: testServerStartup,
		ContainerPort: defaultLegacyPort, InstallState: InstallSkipped, InstallErrorCode: r.InstallErrorCode,
		Install: InstallInfo{
			CommandID: r.InstallCommandID, ExitCode: r.InstallExitCode, LogTail: parseTail(r.InstallLogTail),
			LogTruncated: r.InstallLogTruncated, StartedAt: r.InstallStartedAt, FinishedAt: r.InstallFinishedAt,
		},
	}
	srv.Limits.UnlimitedDisk, srv.Limits.UnlimitedCPU = r.UnlimitedDisk, r.UnlimitedCpu
	srv.Limits.SwapMiB = r.SwapMib
	if r.Pids != nil {
		srv.Limits.Pids = *r.Pids
	}
	srv.Container = parseContainerSettings(r.ContainerSettings)
	srv.CPU = CPU{Mode: r.CpuMode, DedicatedCores: r.DedicatedCores}
	srv.JVM = JVMSettings{Mode: r.JvmMode, Profile: r.JvmProfile, ExtraFlags: parseFlags(r.JvmExtraFlags)}
	srv.RestartRequired, srv.RestartRequiredFields, srv.RestartRequiredGeneration = r.RestartRequired, r.RestartRequiredFields, r.RestartRequiredGeneration
	if srv.RestartRequiredFields == nil {
		srv.RestartRequiredFields = []string{}
	}
	if r.LastExitReason != nil && r.LastExitAt != nil {
		srv.LastExit = &Exit{Reason: *r.LastExitReason, ExitCode: r.LastExitCode, OccurredAt: *r.LastExitAt}
	}
	srv.EffectiveStartup, srv.storedStartup = visibleStartup(r.EffectiveStartup), r.EffectiveStartup
	srv.ObservedGeneration = r.ObservedGeneration
	srv.PrimaryAllocationID, srv.AllocationLimit, srv.ForceOutgoingIP = r.PrimaryAllocationID, r.AllocationLimit, r.ForceOutgoingIp
	srv.SuspendedAt, srv.DeletionState = r.SuspendedAt, r.DeletionState
	srv.Description, srv.ExternalID, srv.CustomImage = r.Description, r.ExternalID, r.CustomImage
	srv.NetworkMode = r.NetworkMode // SPEC-0013 D1 (TASK-0123)
	// A panel before TASK-0535 leaves the name behind when it changes the mode.
	if r.NetworkMode == NetworkCustom {
		srv.NetworkName = r.NetworkName
	}
	srv.StartupCommand, srv.SkipInstall = r.StartupCommand, r.SkipInstall
	srv.DeletionErrorCode, srv.DeletionAttempts, srv.DeletionRetryAt = r.DeletionErrorCode, r.DeletionAttempts, r.DeletionRetryAt
	srv.Applied = parseApplied(r.AppliedResources)
	srv.QuotaRepairPending = r.QuotaRepairPending
	if len(r.StorageMigration) > 0 {
		var m infra.Migration
		if json.Unmarshal(r.StorageMigration, &m) == nil {
			srv.StorageMigration = &m
		}
	}
	if r.EggID != nil {
		srv.EggID = *r.EggID
	}
	if r.ImageLabel != nil {
		srv.ImageLabel = *r.ImageLabel
	}
	if r.StartupLabel != nil {
		srv.StartupLabel = *r.StartupLabel
	}
	if r.ContainerPort != nil {
		srv.ContainerPort = *r.ContainerPort
	}
	if r.InstallState != nil {
		srv.InstallState = *r.InstallState
	}
	if r.CmdID != nil && r.CmdAction != nil && r.CmdStatus != nil && r.CmdCreatedAt != nil {
		srv.LastCommand = &Command{ID: *r.CmdID, Action: *r.CmdAction, Status: *r.CmdStatus,
			ErrorCode: r.CmdErrorCode, CreatedAt: *r.CmdCreatedAt, CompletedAt: r.CmdCompletedAt}
	}
	return srv
}

// withNode fills the node fields. runtime_state is unknown while the node
// is offline: the panel has no current observation then (§ State machine).
func withNode(srv Server, node infra.Node, now time.Time) Server {
	srv.NodeOnline = node.Online(now)
	srv.NodeLastSeenAt = node.LastSeenAt
	if !srv.NodeOnline {
		srv.RuntimeState = StateUnknown
	}
	return srv
}

// visible loads a server the subject may see (server.details.read); every
// other case is the same 404 as a missing server (P-PERM-04).
func (s *Service) visible(ctx context.Context, subj authz.Subject, serverID string) (Server, error) {
	srv, err := s.load(ctx, s.Pool, serverID)
	if err != nil {
		return Server{}, err
	}
	switch err := s.Authz.Check(ctx, subj, permissions.ServerDetailsRead, srv.resource()); {
	case errors.Is(err, authz.ErrDenied):
		return Server{}, errNotFound
	case err != nil:
		return Server{}, err
	}
	return srv, nil
}

// Get returns a server the subject may see.
func (s *Service) Get(ctx context.Context, subj authz.Subject, serverID string) (Server, error) {
	srv, err := s.visible(ctx, subj, serverID)
	if err != nil {
		return Server{}, err
	}
	node, err := s.Infra.GetNode(ctx, nil, srv.NodeID)
	if err != nil {
		return Server{}, err
	}
	view := []Server{withNode(srv, node, s.Clock.Now())}
	if err := s.decorate(ctx, s.Pool, view); err != nil {
		return Server{}, err
	}
	if err := s.personalize(ctx, s.Pool, subj, view); err != nil {
		return Server{}, err
	}
	return view[0], nil
}

// List returns, after the cursor and ordered by ID, the servers the
// subject owns or is a subuser of (SPEC-0005 D22), each one that passes
// server.details.read on its state (a server in a deletion state drops
// out, D15), with access, subuser_id and effective_permissions (D43).
// next is the ID to continue after ("" on the last page); it is the last
// ID of the page even when that server was filtered out. The page costs a
// fixed number of queries, independent of its size (TASK-0228). f narrows
// the list and never adds a server to it (TASK-0534).
func (s *Service) List(ctx context.Context, subj authz.Subject, f ListFilter) (list []Server, next string, err error) {
	out, next, err := s.visiblePage(ctx, subj, f)
	if err != nil {
		return nil, "", err
	}
	if err := s.decorate(ctx, s.Pool, out); err != nil {
		return nil, "", err
	}
	if err := s.personalize(ctx, s.Pool, subj, out); err != nil {
		return nil, "", err
	}
	return out, next, nil
}

// ListStates is List without the per-server view (Extra, limits,
// personalization): the same visibility and paging, with the fields of the
// page row (owner, provisioning, install, suspension and runtime state,
// unknown on an offline node). The client dashboard counts with it
// (TASK-0228, PANEL-05).
func (s *Service) ListStates(ctx context.Context, subj authz.Subject, after string, limit int) (list []Server, next string, err error) {
	return s.visiblePage(ctx, subj, ListFilter{After: after, Limit: limit})
}

// Ownership values of ListFilter (listServers ownership).
const (
	OwnershipAll    = "all"
	OwnershipOwner  = "owner"
	OwnershipOthers = "others"
)

// ListFilter is one page of List: at most Limit servers after the ID After.
// Ownership keeps the caller's own servers or those shared with them ("" is
// all). Search is a substring of the name or, only for the caller's own
// servers, of the ID or an allocation's address or alias (TASK-0534).
type ListFilter struct {
	Ownership string
	Search    string
	After     string
	Limit     int
}

// visiblePage is one page of List before its view: the owned and member
// rows (the member rows in one statement), their nodes and the
// server.details.read filter.
func (s *Service) visiblePage(ctx context.Context, subj authz.Subject, f ListFilter) (list []Server, next string, err error) {
	search, limit := strings.TrimSpace(f.Search), f.Limit
	if search != "" || f.Ownership != "" && f.Ownership != OwnershipAll {
		return s.filteredPage(ctx, subj, f, search)
	}
	byID, err := s.visibleRows(ctx, subj, f.After, limit+1)
	if err != nil {
		return nil, "", err
	}
	order := slices.Sorted(maps.Keys(byID))
	if len(order) > limit {
		order = order[:limit]
		next = order[limit-1]
	}
	list, err = s.readable(ctx, subj, byID, order)
	return list, next, err
}

// readable returns the servers of order whose details the subject may read.
func (s *Service) readable(ctx context.Context, subj authz.Subject, byID map[string]Server, order []string) ([]Server, error) {
	nodeIDs := make([]string, 0, len(order))
	for _, id := range order {
		nodeIDs = append(nodeIDs, byID[id].NodeID)
	}
	nodes, err := s.Infra.GetNodes(ctx, nodeIDs)
	if err != nil {
		return nil, err
	}
	now := s.Clock.Now()
	out := make([]Server, 0, len(order))
	for _, id := range order {
		srv := byID[id]
		if !s.Authz.Has(ctx, subj, permissions.ServerDetailsRead, srv.resource()) {
			continue
		}
		out = append(out, withNode(srv, nodes[srv.NodeID], now))
	}
	return out, nil
}

// visibleRows loads at least the first limit servers after the ID after that
// the subject owns or is a subuser of.
func (s *Service) visibleRows(ctx context.Context, subj authz.Subject, after string, limit int) (map[string]Server, error) {
	q := store.New(s.Pool)
	rows, err := q.ListServersByOwner(ctx, store.ListServersByOwnerParams{
		OwnerID: subj.UserID, After: after, Max: int32(limit), //nolint:gosec // limit ≤ 101
	})
	if err != nil {
		return nil, err
	}
	byID := make(map[string]Server, len(rows))
	for _, r := range rows {
		byID[r.ID] = fromRow(r)
	}
	if s.Subusers == nil {
		return byID, nil
	}
	member, err := s.Subusers.ServerIDsFor(ctx, s.Pool, subj.UserID, after, limit)
	if err != nil {
		return nil, err
	}
	missing := make([]string, 0, len(member))
	for _, id := range member {
		if _, dup := byID[id]; !dup && ids.Valid(ids.Server, id) {
			missing = append(missing, id)
		}
	}
	return byID, s.addRows(ctx, byID, missing)
}

// filteredPage is a page of the servers that match the filter. It fills the
// page from the servers the subject may read alone, so that neither a short
// page nor its cursor tells of a match on another one.
func (s *Service) filteredPage(ctx context.Context, subj authz.Subject, f ListFilter, search string) (list []Server, next string, err error) {
	p := store.FilterVisibleServerIDsParams{UserID: subj.UserID, After: f.After, Ownership: cmp.Or(f.Ownership, OwnershipAll),
		Max: int32(f.Limit + 1)} //nolint:gosec // limit ≤ 100
	if search != "" {
		p.Pattern = ptr(likeEscaper.Replace(search))
	}
	list = []Server{}
	for len(list) <= f.Limit {
		found, err := store.New(s.Pool).FilterVisibleServerIDs(ctx, p)
		if err != nil {
			return nil, "", dbErr("filter servers", err)
		}
		byID := make(map[string]Server, len(found))
		if err := s.addRows(ctx, byID, found); err != nil {
			return nil, "", err
		}
		servers, err := s.readable(ctx, subj, byID, slices.Sorted(maps.Keys(byID)))
		if err != nil {
			return nil, "", err
		}
		list = append(list, servers...)
		if len(found) < int(p.Max) {
			break
		}
		// Only an API key without server.details.read gets here.
		p.After, p.Max = found[len(found)-1], 500
	}
	if len(list) > f.Limit {
		list = list[:f.Limit]
		next = list[f.Limit-1].ID
	}
	return list, next, nil
}

// addRows loads the servers idList into byID in one statement; a server
// deleted meanwhile is absent.
func (s *Service) addRows(ctx context.Context, byID map[string]Server, idList []string) error {
	if len(idList) == 0 {
		return nil
	}
	loaded, err := store.New(s.Pool).GetServersByIDs(ctx, idList)
	if err != nil {
		return err
	}
	for _, r := range loaded {
		byID[r.ID] = fromRow(store.ListServersByOwnerRow(r))
	}
	return nil
}

// PowerPermission maps a power action to its permission
// (x-halvo-permission-by-field).
func PowerPermission(action string) (permissions.Permission, bool) {
	switch action {
	case ActionStart:
		return permissions.ServerPowerStart, true
	case ActionStop:
		return permissions.ServerPowerStop, true
	case ActionRestart:
		return permissions.ServerPowerRestart, true // SPEC-0005 D31
	case ActionKill:
		return permissions.ServerPowerStop, true // SPEC-0005 D31
	default:
		return "", false
	}
}

// Power queues a start, stop, restart or kill command (SPEC-0001
// § Behavior 5.2, SPEC-0005 D31, D50) behind the power gate of SPEC-0002
// § Behavior 7. The server row is locked before the checks, so a start and
// a reinstall racing each other are serialized. A start and a restart
// create the pending port holds of their command (SPEC-0005 D59).
func (s *Service) Power(ctx context.Context, subj authz.Subject, serverID, action string) (string, error) {
	return s.power(ctx, subj, serverID, action, ids.New(ids.Command), nil, false)
}

// SystemPower is Power for the local CLI (`halvo server power`, SPEC-0010
// D15, D41; TASK-0092): local database access is full trust, so no grant
// is checked; every state gate (deletion, suspension, node online,
// provisioning, install, busy) and the port holds of a start apply as for
// Power, and the event's actor is system (its source api: the catalog has
// no CLI source).
func (s *Service) SystemPower(ctx context.Context, serverID, action string) (string, error) {
	return s.power(ctx, authz.Subject{}, serverID, action, ids.New(ids.Command), nil, true)
}

// power queues one power command; system (SystemPower only) skips the
// grant checks and records the system actor.
func (s *Service) power(ctx context.Context, subj authz.Subject, serverID, action, cmdID string, link func(pgx.Tx) error, system bool) (string, error) {
	perm, ok := PowerPermission(action)
	if !ok {
		return "", problem.Validation(problem.Field("/action", apierrors.ValidationFailed))
	}
	if system && subj.Authenticated() {
		return "", errors.New("servers: a system power action carries no subject")
	}
	var srv Server
	var err error
	// D76: manual root-admin and CLI stop/kill remain available during
	// suspension. Scheduled actions and every start/restart stay refused.
	suspendedStop := (action == ActionStop || action == ActionKill) && (system || subj.RootAdmin) && link == nil
	if system {
		srv, err = s.load(ctx, s.Pool, serverID)
	} else {
		srv, err = s.visible(ctx, subj, serverID)
	}
	if err != nil {
		return "", err
	}
	if srv.SuspendedAt != nil && !suspendedStop {
		return "", errSuspended
	}
	if !system {
		s.Hooks.Run(ctx, HookClientChecked)
	}
	if !system {
		if err := s.Authz.Check(ctx, subj, perm, srv.resource()); err != nil {
			return "", denied(err)
		}
		// SPEC-0014 D70: client power (and scheduled power) is refused while
		// the node is in maintenance mode; the local CLI is not.
		if err := nodemaint.Check(ctx, s.Pool, srv.ID); err != nil {
			return "", err
		}
	}
	c := powerCall{serverID: srv.ID, nodeID: srv.NodeID, action: action, cmdID: cmdID, perm: perm, link: link, system: system, suspendedStop: suspendedStop}
	if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error { return s.powerTx(ctx, tx, subj, c) }); err != nil {
		return "", err
	}
	return cmdID, nil
}

// powerCall is one power command of powerTx.
type powerCall struct {
	serverID, nodeID, action, cmdID string
	perm                            permissions.Permission
	link                            func(pgx.Tx) error
	system                          bool // no grant checks, the system actor
	application                     bool // an application route: exempt from the client maintenance gate
	suspendedStop                   bool // D76: may stop a suspended server
	// grants holds the server grants instead of the caller: the creator of
	// an application key (NodePower). nil is the caller.
	grants *authz.Subject
}

// powerTx queues one power command in tx after every check on the locked
// rows.
func (s *Service) powerTx(ctx context.Context, tx pgx.Tx, subj authz.Subject, c powerCall) error {
	starts := c.action == ActionStart || c.action == ActionRestart
	// SPEC-0005 D37, D59: a start creates its port holds; the node row
	// (FOR SHARE: no desired set can change meanwhile) and the
	// allocation rows come before the server row.
	var allocs []infra.Allocation
	if starts {
		if err := s.Infra.LockNodeShare(ctx, tx, c.nodeID); err != nil {
			return err
		}
		var err error
		if allocs, err = s.lockServerAllocations(ctx, tx, c.serverID); err != nil {
			return err
		}
	}
	srv, err := s.lockAndLoad(ctx, tx, c.serverID)
	if err != nil {
		return err
	}
	if c.link != nil {
		if err := c.link(tx); err != nil {
			return err
		}
	}
	// S-01, D15, D30: decide again on the locked row with fresh grants.
	if !c.system {
		holder := subj
		if c.grants != nil {
			holder = *c.grants
		}
		if err := s.recheckPower(ctx, tx, holder, srv, c.perm, c.suspendedStop); err != nil {
			return err
		}
		if !c.application {
			if err := nodemaint.Check(ctx, tx, srv.ID); err != nil {
				return err
			}
		}
	}
	if err := restoreConflict(ctx, tx, srv.ID, starts); err != nil {
		return err
	}
	node, err := s.Infra.GetNode(ctx, tx, srv.NodeID)
	if err != nil {
		return err
	}
	now := s.Clock.Now()
	switch {
	case srv.DeletionState != nil:
		return errNotFound // D15: entered a deletion state meanwhile
	case srv.SuspendedAt != nil && !c.suspendedStop:
		return errSuspended
	case !node.Online(now):
		return problem.New(apierrors.NodeOffline, "The node is offline.")
	case srv.Provisioning != ProvisioningReady:
		return problem.New(apierrors.ServerNotReady, "The server is not provisioned.")
	case starts && (srv.InstallState == InstallPending || srv.InstallState == InstallRunning):
		return problem.New(apierrors.ServerInstalling, "The server is being installed.")
	case starts && srv.InstallState == InstallFailed:
		return problem.New(apierrors.ServerNotReady, "The install of the server failed; reinstall it.")
	case starts && srv.NetworkMode == NetworkMacvlan && !node.Supported():
		// SPEC-0013 D1, D28 (TASK-0123 review F2): a previous-minor
		// daemon would get the spec without ServerSpec.network and start
		// a port-less bridge container; powerServer's x-halvo-errors
		// carry no macvlan code, so this is server_not_ready.
		return errMacvlanPreviousMinor
	case starts && needsNetworkConsent(srv.NetworkMode) && !node.SupportsNetworkModes():
		// Only a node that went back to an older daemon. A consent that its
		// operator took back is the daemon's to refuse.
		return errNetworkOutdated()
	case starts && !limitsSupported(node, srv.Limits): // likewise
		return requireLimitSupport(node, srv.Limits)
	case c.action == ActionStart && srv.RuntimeState == "stopping":
		return problem.New(apierrors.ServerBusy, "The server is stopping.")
	}
	if starts {
		if err := s.requireEggOn(ctx, tx, node, srv.EggID); err != nil { // SPEC-0002 D72
			return err
		}
		// D50: a restart joins the open stop of a stopping server (daemon),
		// but not an open start. A server that is still starting without one
		// can be restarted: its started line may never match.
		if err := s.checkNoUnresolvedStart(ctx, tx, srv); err != nil {
			return err
		}
		// SPEC-0014 D67 (TASK-0136 review F2): decided on the locked
		// row, so a crash report committed before the lock is seen; a
		// schedule (link) never defeats the lock.
		var locked bool
		if err := tx.QueryRow(ctx, `SELECT crash_locked FROM servers.servers WHERE id = $1`, srv.ID).Scan(&locked); err != nil {
			return dbErr("crash lock", err)
		}
		if locked && c.link != nil {
			return ErrCrashLocked
		}
		if srv, err = s.raiseForStart(ctx, tx, srv, c.action); err != nil {
			return err
		}
	}
	if err := s.insertCommand(ctx, tx, c.cmdID, srv, c.action, now.Add(PowerExpiry), now); err != nil {
		return err
	}
	if starts {
		if err := s.holdsForStart(ctx, tx, srv, allocs, c.cmdID); err != nil {
			return err
		}
		// SPEC-0014 D37, D67 (TASK-0136): a manual start or restart
		// (never a schedule: refused above) clears the crash lock (the
		// daemon clears its own on the same command); the next runtime
		// report confirms it.
		if _, err := tx.Exec(ctx, `UPDATE servers.servers SET crash_locked = false WHERE id = $1 AND crash_locked`, srv.ID); err != nil {
			return dbErr("clear crash lock", err)
		}
	}
	if err := store.New(tx).SetLastCommand(ctx, store.SetLastCommandParams{ID: srv.ID, LastCommandID: &c.cmdID}); err != nil {
		return err
	}
	// D9: a scheduled power action is recorded by the panel with
	// source schedule (the step's link marks it), an API one with api.
	source := "api"
	if c.link != nil && !c.system {
		source = "schedule"
	}
	// T-P07: the event links the actor to the queued command.
	if err := s.recordServer(ctx, tx, subj, srv, powerEvents[c.action], map[string]any{"command_id": c.cmdID, "source": source}); err != nil {
		return err
	}
	if fn := s.beforeCommit.Load(); fn != nil && *fn != nil {
		return (*fn)(ctx, tx)
	}
	return nil
}

// powerEvents maps a power action to its catalog event (D5).
var powerEvents = map[string]genactivity.Name{
	ActionStart: genactivity.ServerPowerStart, ActionStop: genactivity.ServerPowerStop,
	ActionRestart: genactivity.ServerPowerRestart, ActionKill: genactivity.ServerPowerKill,
}

// lockAndLoad locks the server row (FOR UPDATE) and reads it in tx.
func (s *Service) lockAndLoad(ctx context.Context, tx pgx.Tx, serverID string) (Server, error) {
	if _, err := store.New(tx).LockServer(ctx, serverID); err != nil {
		if db.IsNoRows(err) {
			return Server{}, errNotFound
		}
		return Server{}, dbErr("lock server", err)
	}
	return s.load(ctx, tx, serverID)
}

// Reinstall queues InstallServer{reinstall: true} as the new current
// install attempt, or retries CreateServer when provisioning failed
// (SPEC-0001 Q11, admin.servers.reinstall). A suspended
// server is 409 server_suspended, one in a deletion state 409
// server_deleting (SPEC-0005 D30, D73).
func (s *Service) Reinstall(ctx context.Context, subj authz.Subject, serverID string) (string, error) {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersReinstall, serverID); err != nil {
		return "", err
	}
	if _, err := s.load(ctx, s.Pool, serverID); err != nil {
		return "", err
	}
	return s.reinstall(ctx, subj, serverID, true, func(tx pgx.Tx, srv Server) error {
		if err := s.recheckAdmin(ctx, tx, subj, srv, permissions.AdminServersReinstall); err != nil {
			return err
		}
		switch {
		case srv.DeletionState != nil:
			return errDeleting
		case srv.SuspendedAt != nil:
			return errSuspended
		}
		return nil
	})
}

// ClientReinstall is the client reinstall (SPEC-0005 D25,
// server.settings.reinstall): the same command path as Reinstall.
func (s *Service) ClientReinstall(ctx context.Context, subj authz.Subject, serverID string) (string, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return "", err
	}
	if err := s.require(ctx, subj, srv, permissions.ServerSettingsReinstall); err != nil {
		return "", err
	}
	// SPEC-0014 D70: the client reinstall reaches the node.
	if err := nodemaint.Check(ctx, s.Pool, srv.ID); err != nil {
		return "", err
	}
	return s.reinstall(ctx, subj, srv.ID, false, func(tx pgx.Tx, cur Server) error {
		// S-01, D15, D30: decide again on the locked row with fresh grants.
		if err := s.recheckClient(ctx, tx, subj, cur, permissions.ServerSettingsReinstall); err != nil {
			return err
		}
		return nodemaint.Check(ctx, tx, cur.ID)
	})
}

// reinstall locks the server row, runs state (the caller's state check on
// the locked row) and the reinstall gate, and queues the install.
func (s *Service) reinstall(ctx context.Context, subj authz.Subject, serverID string, retryProvisioning bool, state func(pgx.Tx, Server) error) (string, error) {
	cmdID := ids.New(ids.Command)
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		srv, err := s.lockAndLoad(ctx, tx, serverID)
		if err != nil {
			return err
		}
		if err := state(tx, srv); err != nil {
			return err
		}
		retry := retryProvisioning && srv.Provisioning == ProvisioningFailed
		if err := s.reinstallGateFor(ctx, tx, srv, retry); err != nil {
			return err
		}
		now := s.Clock.Now()
		if retry {
			if err := s.insertCommand(ctx, tx, cmdID, srv, ActionCreate, now.Add(CreateExpiry), now); err != nil {
				return err
			}
			q := store.New(tx)
			if err := q.SetProvisioning(ctx, store.SetProvisioningParams{ID: srv.ID, Provisioning: ProvisioningPending}); err != nil {
				return err
			}
			if err := q.SetLastCommand(ctx, store.SetLastCommandParams{ID: srv.ID, LastCommandID: &cmdID}); err != nil {
				return err
			}
		} else {
			if err := s.queueInstall(ctx, tx, cmdID, srv, ActionReinstall, now.Add(ReinstallExpiry), now); err != nil {
				return err
			}
		}
		// D56: the admin reinstall records server:reinstall too, with
		// actor_is_admin for an admin outside the server (D4).
		if err := s.recordServer(ctx, tx, subj, srv, genactivity.ServerReinstall, map[string]any{"command_id": cmdID}); err != nil {
			return err
		}
		if fn := s.beforeCommit.Load(); fn != nil && *fn != nil {
			return (*fn)(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return cmdID, nil
}

// reinstallGate is the gate of SPEC-0002 § Behavior 6.6 on a locked row:
// the node online, the server provisioned and suspended neither, no install
// pending or running, and a node that can run the server's egg (D72).
func (s *Service) reinstallGate(ctx context.Context, tx pgx.Tx, srv Server) error {
	return s.reinstallGateFor(ctx, tx, srv, false)
}

// A provisioning retry shares the availability checks, but has not reached
// the first install yet. Clients and startup updates use the regular gate.
func (s *Service) reinstallGateFor(ctx context.Context, tx pgx.Tx, srv Server, retry bool) error {
	if err := restoreConflict(ctx, tx, srv.ID, false); err != nil {
		return err
	}
	node, err := s.Infra.GetNode(ctx, tx, srv.NodeID)
	if err != nil {
		return err
	}
	switch {
	case srv.SuspendedAt != nil:
		return errSuspended
	case !node.Online(s.Clock.Now()):
		return problem.New(apierrors.NodeOffline, "The node is offline.")
	case !retry && srv.Provisioning != ProvisioningReady:
		return problem.New(apierrors.ServerNotReady, "The server is not provisioned.")
	case !retry && (srv.InstallState == InstallPending || srv.InstallState == InstallRunning):
		return problem.New(apierrors.ServerInstalling, "An install of the server is pending or running.")
	}
	if err := requireLimitSupport(node, srv.Limits); err != nil {
		return err
	}
	return s.requireEggOn(ctx, tx, node, srv.EggID)
}

// queueInstall inserts an install command and its job and makes it the
// current install attempt and the last command (D11, D43).
func (s *Service) queueInstall(ctx context.Context, tx pgx.Tx, cmdID string, srv Server, action string, expires, now time.Time) error {
	if err := s.insertCommand(ctx, tx, cmdID, srv, action, expires, now); err != nil {
		return err
	}
	q := store.New(tx)
	if err := q.SetInstallAttempt(ctx, store.SetInstallAttemptParams{ID: srv.ID, InstallCommandID: &cmdID}); err != nil {
		return dbErr("set install attempt", err)
	}
	return dbErr2("set last command", q.SetLastCommand(ctx, store.SetLastCommandParams{ID: srv.ID, LastCommandID: &cmdID}))
}

// AdminVariable is one variable of AdminServer, also a hidden one.
type AdminVariable struct {
	EnvName    string
	Name       string
	Value      secret.Secret
	UserAccess string
}

// AdminView is AdminServer: the server, its variables and its install
// status, for admin.servers.read only (AC-21).
type AdminView struct {
	Server    Server
	Variables []AdminVariable
}

// AdminServer returns any server with its variable values and install
// status (admin.servers.read).
func (s *Service) AdminServer(ctx context.Context, subj authz.Subject, serverID string) (AdminView, error) {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersRead, serverID); err != nil {
		return AdminView{}, err
	}
	// One coherent state, as GetServer: read the server, lock its egg FOR
	// SHARE, read the server and its values again in the same transaction.
	var srv Server
	var def format.Definition
	var values map[string]string
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		first, err := s.load(ctx, tx, serverID)
		if err != nil {
			return err
		}
		if def, err = s.lockedDefinition(ctx, tx, first); err != nil {
			return err
		}
		if srv, err = s.load(ctx, tx, serverID); err != nil {
			return err
		}
		if srv.DeletionState != nil && *srv.DeletionState == DeletionForced {
			return errNotFound // SPEC-0005 D32: a tombstone is in no API but the node's deletion list
		}
		values, err = s.variableValues(ctx, tx, srv, def)
		return err
	})
	if err != nil {
		return AdminView{}, err
	}
	node, err := s.Infra.GetNode(ctx, nil, srv.NodeID)
	if err != nil {
		return AdminView{}, err
	}
	view := []Server{withNode(srv, node, s.Clock.Now())}
	if err := s.decorate(ctx, s.Pool, view); err != nil {
		return AdminView{}, err
	}
	if err := s.personalize(ctx, s.Pool, subj, view); err != nil {
		return AdminView{}, err
	}
	srv = view[0]
	out := AdminView{Server: srv, Variables: make([]AdminVariable, 0, len(def.Variables))}
	for _, v := range def.Variables {
		out.Variables = append(out.Variables, AdminVariable{EnvName: v.EnvName, Name: v.Name, Value: secret.New(values[v.EnvName]), UserAccess: v.UserAccess})
	}
	return out, nil
}

// ConsoleToken is an issued data-path token.
type ConsoleToken struct {
	Token     secret.Secret
	ExpiresAt time.Time
	SocketURL string
}

// IssueConsoleToken signs a console data-path token (SPEC-0001 § Behavior
// 6.1). A caller without server.console.read gets the same 404 as for an
// invisible server (contract: this operation never returns 403). It is
// signed in the transaction of SPEC-0003 D28/D43 with the user's
// auth_version as av and the server's grant_generation as gg.
func (s *Service) IssueConsoleToken(ctx context.Context, subj authz.Subject, serverID string) (ConsoleToken, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return ConsoleToken{}, err
	}
	if err := s.consoleVisible(s.requestCheck(ctx), subj, srv.resource()); err != nil {
		return ConsoleToken{}, err
	}
	// SPEC-0014 D70: no console token while the node is in maintenance mode.
	if err := nodemaint.Check(ctx, s.Pool, srv.ID); err != nil {
		return ConsoleToken{}, err
	}
	node, err := s.Infra.GetNode(ctx, nil, srv.NodeID)
	if err != nil {
		return ConsoleToken{}, err
	}
	if !node.Online(s.Clock.Now()) {
		return ConsoleToken{}, problem.New(apierrors.NodeOffline, "The node is offline.")
	}
	s.Hooks.Run(ctx, hook.TokenChecked)
	tok, claims, err := s.signLocked(ctx, subj, srv.ID, func(row lockedServer, c lockedCheck) (tokens.DataPathRequest, error) {
		res, err := s.visibleLocked(c, subj, row)
		if err != nil {
			return tokens.DataPathRequest{}, err
		}
		if err := s.consoleVisible(c, subj, res); err != nil {
			return tokens.DataPathRequest{}, err
		}
		if row.Maintenance {
			return tokens.DataPathRequest{}, nodemaint.ErrMaintenance
		}
		perms := []string{}
		// SPEC-0011 D29: console commands are in the transfer conflict
		// state; the console read stays.
		if c.has(subj, permissions.ServerConsoleCommand, res) && !row.Transferring {
			perms = append(perms, tokens.PermConsoleCommand)
		}
		return tokens.DataPathRequest{Scope: tokens.ScopeConsole, Perms: perms}, nil
	})
	if err != nil {
		return ConsoleToken{}, err
	}
	return ConsoleToken{Token: tok, ExpiresAt: claims.ExpiresAt, SocketURL: SocketURL(node.PublicURL, srv.ID)}, nil
}

// consoleVisible maps a missing server.console.read to 404.
func (s *Service) consoleVisible(c lockedCheck, subj authz.Subject, res authz.Resource) error {
	switch err := c.check(subj, permissions.ServerConsoleRead, res); {
	case errors.Is(err, authz.ErrDenied):
		return errNotFound
	case err != nil:
		return err
	}
	return nil
}

// SocketURL is <public_url>/api/servers/{id}/console with ws or wss.
func SocketURL(publicURL, serverID string) string {
	base := strings.TrimSuffix(publicURL, "/")
	switch {
	case strings.HasPrefix(base, "https://"):
		base = "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		base = "ws://" + strings.TrimPrefix(base, "http://")
	}
	return base + "/api/servers/" + serverID + "/console"
}

// ServerSpec returns the spec of a server of the asserted node, built from
// its egg; a server of another node is the same not-found as a missing one
// (S-04, AC-19).
//
// tx is the caller's transaction, which holds the node row (lock order,
// doc.go): every read happens on its connection. The spec is one coherent
// state: after the first read of the server its egg is locked FOR SHARE,
// so no egg update (which bumps the generation, changes the definition and
// the variable rows, D17) can commit any more, and the server and its
// variable values are read again under that lock.
func (s *Service) ServerSpec(ctx context.Context, tx pgx.Tx, nodeID, serverID string) (*daemonv1.ServerSpec, error) {
	own := func() (Server, error) {
		srv, err := s.load(ctx, tx, serverID)
		if err != nil {
			return Server{}, errNotFound
		}
		if srv.NodeID != nodeID {
			s.Logger.WarnContext(ctx, "GetServer for a server of another node dropped", "node_id", nodeID, "server_id", serverID)
			return Server{}, errNotFound
		}
		return srv, nil
	}
	srv, err := own()
	if err != nil {
		return nil, err
	}
	def, err := s.lockedDefinition(ctx, tx, srv)
	if err != nil {
		return nil, err
	}
	if srv, err = own(); err != nil {
		return nil, err
	}
	values, err := s.variableValues(ctx, tx, srv, def)
	if err != nil {
		return nil, err
	}
	spec, err := BuildSpec(srv, def, values)
	if err != nil {
		return nil, err
	}
	if err := s.addRuntimeSpec(ctx, tx, spec, srv); err != nil {
		return nil, err
	}
	r, err := s.Infra.NodeResources(ctx, tx, nodeID)
	if err != nil {
		return nil, err
	}
	cores, err := committedCoreIndexes(ctx, tx, srv)
	if err != nil {
		return nil, err
	}
	addResources(spec, srv, def, cores, r)
	if err := s.addNetwork(ctx, tx, spec, srv); err != nil {
		return nil, err
	}
	// SPEC-0011 D19 (TASK-0106): the server's effective mounts.
	if err := s.addMounts(ctx, tx, spec, srv); err != nil {
		return nil, err
	}
	return spec, nil
}

// ErrorType renders a stored error code as its problem type URI.
func ErrorType(code *string) *string {
	if code == nil {
		return nil
	}
	t := problem.TypeURI(*code)
	if t == "" {
		t = problem.TypeURI(string(apierrors.Internal))
	}
	return &t
}

func dbErr(op string, err error) error { return fmt.Errorf("servers: %s: %w", op, err) }

// SetBeforeCommit installs a hook at the end of the create, power and
// reinstall transactions. Only tests use it (rollback and race tests of
// this and other modules); nil removes it.
func (s *Service) SetBeforeCommit(fn func(ctx context.Context, tx pgx.Tx) error) {
	s.beforeCommit.Store(&fn)
}
