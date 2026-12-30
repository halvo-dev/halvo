package infra

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"regexp"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/logredact"
)

// Node operations (TASK-0581, SPEC-0010 D58; NodeLink v1.13): the Docker disk
// usage, the image prune and the diagnostics bundle of a node. An admin starts
// a run, the node answers over its stream, and the admin reads the latest run.
// The runs are kept in memory only (single instance, ADR-0026): they inform,
// nothing else depends on them, and a stored bundle would end up in the
// backups of the database. After a restart no run was started, and a late
// result of an earlier one belongs to no run and is dropped.

// NodeOperationsContractVersion is the first minor whose nodes know these
// commands; like the rest of v1.13 it is not negotiated yet.
const NodeOperationsContractVersion = DeleteFilesContractVersion

// NodeOperation is one kind of run; a node has one pending run of each.
type NodeOperation int

// The node operations.
const (
	OperationDiskUsage NodeOperation = iota
	OperationImagePrune
	OperationDiagnostics
	nodeOperationCount
)

// States of a NodeRun, as the API names them.
const (
	RunPending   = "pending"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
)

const (
	// commandDelivery is how long a command may take to reach the node.
	commandDelivery = time.Minute
	// DiagnosticsTTL is how long the panel keeps a bundle.
	DiagnosticsTTL = time.Hour
	// Bounds of a bundle (node_link.proto).
	maxDiagnosticsBytes = 1 << 20
	maxDiagnosticsChunk = 256 << 10
	maxRedactedNames    = 64
	// Bounds of an image prune (node_link.proto).
	maxPrunedImages   = 100
	maxImageNameBytes = 512
	// maxRunBytes bounds the texts and names of all runs. One node holds at
	// most two bundles, the latest one and the one it is sending.
	maxRunBytes = 32 << 20
	// Log lines of a bundle (NodeDiagnosticsRequest.log_lines).
	MaxDiagnosticsLogLines     = 500
	DefaultDiagnosticsLogLines = 200
)

// runLifetime ends a run whose result does not come: the delivery, the time
// the daemon gives itself (internal/daemon/link) and a margin.
var runLifetime = [nodeOperationCount]time.Duration{
	OperationDiskUsage:   3 * time.Minute,
	OperationImagePrune:  15 * time.Minute,
	OperationDiagnostics: 3 * time.Minute,
}

// DiagnosticsOptions are what an admin asks to be in a bundle.
type DiagnosticsOptions struct {
	IncludeEndpoints bool
	IncludeLogs      bool
	LogLines         int
}

// same reports whether both ask for the same bundle: without the log the
// number of its lines has no meaning.
func (o DiagnosticsOptions) same(p DiagnosticsOptions) bool {
	if !o.IncludeLogs {
		o.LogLines, p.LogLines = 0, 0
	}
	return o == p
}

// DiskUsage is what Docker uses on a node.
type DiskUsage struct {
	ContainersBytes, ImagesBytes, BuildCacheBytes int64
	ImagesTotal, ImagesActive                     int
	MeasuredAt                                    time.Time
}

// ImagePrune is what a prune removed, or would remove in a dry run.
type ImagePrune struct {
	DryRun         bool
	ImagesRemoved  int
	ReclaimedBytes int64
	Images         []string
}

// Diagnostics is a bundle, redacted by the daemon and again by the panel.
type Diagnostics struct {
	Content  string
	SHA256   string
	Redacted []string
}

// NodeRun is one run of a node operation. Of the results only the one of its
// operation is set, once it succeeded; they are never changed afterwards.
type NodeRun struct {
	State string
	// Error is set for a failed run.
	Error      apierrors.Code
	CreatedAt  time.Time
	FinishedAt *time.Time

	DryRun  bool               // OperationImagePrune
	Options DiagnosticsOptions // OperationDiagnostics

	DiskUsage   *DiskUsage
	ImagePrune  *ImagePrune
	Diagnostics *Diagnostics
}

// NodeStreams are the streams of the nodes (nodelink.Registry).
type NodeStreams interface {
	// ConnectedEpoch reports whether the node has a stream in epoch.
	ConnectedEpoch(nodeID string, epoch int64) bool
	// SendEpoch queues a command on that stream without blocking.
	SendEpoch(ctx context.Context, nodeID string, epoch int64, cmd *daemonv1.Command) error
}

// SetNodeStreams wires the NodeLink registry (set once at startup).
func (s *Service) SetNodeStreams(streams NodeStreams) {
	s.runs.mu.Lock()
	defer s.runs.mu.Unlock()
	s.runs.streams = streams
}

// SupportsNodeOperations reports whether the current enrollment negotiated a
// minor with the node operations.
func (n Node) SupportsNodeOperations() bool {
	return n.LastSeenAt != nil && n.knowsContract(NodeOperationsContractVersion)
}

// StartDiskUsage asks the node what Docker uses on it.
func (s *Service) StartDiskUsage(ctx context.Context, nodeID string) (NodeRun, error) {
	return s.startRun(ctx, nodeID, OperationDiskUsage, NodeRun{}, nil)
}

// StartImagePrune asks the node to remove the images nothing on it uses, or
// with dryRun to name them.
func (s *Service) StartImagePrune(ctx context.Context, nodeID string, dryRun bool) (NodeRun, error) {
	return s.startRun(ctx, nodeID, OperationImagePrune, NodeRun{DryRun: dryRun}, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordNodeRun(ctx, tx, nodeID, genactivity.AdminNodeImagePrune, genactivity.AdminNodeImagePruneProperties{DryRun: dryRun})
	})
}

// StartDiagnostics asks the node for a diagnostics bundle.
func (s *Service) StartDiagnostics(ctx context.Context, nodeID string, o DiagnosticsOptions) (NodeRun, error) {
	return s.startRun(ctx, nodeID, OperationDiagnostics, NodeRun{Options: o}, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordNodeRun(ctx, tx, nodeID, genactivity.AdminNodeDiagnosticsCreate,
			genactivity.AdminNodeDiagnosticsCreateProperties{IncludeEndpoints: o.IncludeEndpoints, IncludeLogs: o.IncludeLogs})
	})
}

func (s *Service) recordNodeRun(ctx context.Context, tx pgx.Tx, nodeID string, name genactivity.Name, properties any) error {
	p, err := activity.Properties(properties)
	if err != nil {
		return err
	}
	return s.record(ctx, tx, activity.With(activity.Origin(ctx, authz.SubjectFrom(ctx)), name, p, genactivity.Subject{Type: "node", ID: nodeID}))
}

// startRun starts a run, or returns the pending one that does the same.
// record writes the activity event of a new run (nil: none), which commits
// before the command leaves the panel.
func (s *Service) startRun(ctx context.Context, nodeID string, op NodeOperation, want NodeRun, record func(context.Context, pgx.Tx) error) (NodeRun, error) {
	node, err := s.GetNode(ctx, nil, nodeID)
	if err != nil {
		return NodeRun{}, err
	}
	switch {
	case !node.Online(s.clock.Now()) || !s.runs.connected(nodeID, node.Epoch):
		return NodeRun{}, errNodeOffline()
	case !node.SupportsNodeOperations():
		p := problem.New(apierrors.FeatureUnavailable, "The node needs a newer daemon for this (NodeLink "+NodeOperationsContractVersion+").")
		p.Reason = "node_outdated"
		return NodeRun{}, p
	}
	run := &nodeRun{NodeRun: want, operation: op, nodeID: nodeID, epoch: node.Epoch, command: ids.New(ids.Command)}
	return s.runs.start(ctx, run, func() error {
		if record != nil {
			if err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error { return record(ctx, tx) }); err != nil {
				return err
			}
		}
		if err := s.runs.deliver(ctx, run); err != nil {
			s.logger.InfoContext(ctx, "node command not sent", "node_id", nodeID, "command_id", run.command, "error", err.Error())
			return errNodeOffline()
		}
		return nil
	})
}

func errNodeOffline() error { return problem.New(apierrors.NodeOffline, "The node is offline.") }

// LatestRun returns the latest run of op on the node, finished or not.
func (s *Service) LatestRun(ctx context.Context, nodeID string, op NodeOperation) (NodeRun, error) {
	node, err := s.GetNode(ctx, nil, nodeID)
	if err != nil {
		return NodeRun{}, err
	}
	run, ok := s.runs.latest(nodeID, node.Epoch, op, s.clock.Now())
	if !ok {
		return NodeRun{}, problem.New(apierrors.NotFound, "No run was started on this node, or its result is no longer kept.")
	}
	return run, nil
}

// DownloadDiagnostics returns the latest bundle of the node and records the
// download.
func (s *Service) DownloadDiagnostics(ctx context.Context, nodeID string) (Diagnostics, error) {
	bundle, err := s.latestDiagnostics(ctx, nodeID)
	if err != nil {
		return Diagnostics{}, err
	}
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		return s.recordNodeRun(ctx, tx, nodeID, genactivity.AdminNodeDiagnosticsDownload,
			genactivity.AdminNodeDiagnosticsDownloadProperties{Bytes: int64(len(bundle.Content))})
	})
	return bundle, err
}

// DiagnosticsText returns the text of the latest bundle of the node for the
// preview and the upload to the paste target, which records its own event.
func (s *Service) DiagnosticsText(ctx context.Context, nodeID string) (string, error) {
	bundle, err := s.latestDiagnostics(ctx, nodeID)
	return bundle.Content, err
}

func (s *Service) latestDiagnostics(ctx context.Context, nodeID string) (Diagnostics, error) {
	node, err := s.GetNode(ctx, nil, nodeID)
	if err != nil {
		return Diagnostics{}, err
	}
	bundle, ok := s.runs.bundle(nodeID, node.Epoch, s.clock.Now())
	if !ok {
		return Diagnostics{}, problem.New(apierrors.NotFound, "The panel holds no diagnostics bundle of this node.")
	}
	return bundle, nil
}

// OwnsNodeCommand reports whether commandID belongs to the latest run of an
// operation that this panel started, or is about to have started, on the node
// in epoch (S-04).
func (s *Service) OwnsNodeCommand(nodeID string, epoch int64, commandID string) bool {
	s.runs.mu.Lock()
	defer s.runs.mu.Unlock()
	return s.runs.find(nodeID, epoch, commandID) != nil
}

// ApplyDiagnosticsChunk adds a part of a bundle that the node sent in epoch.
// known is false for a chunk of no run of that node and epoch (S-04). A part
// that does not continue the text ends the run.
func (s *Service) ApplyDiagnosticsChunk(nodeID string, epoch int64, c *daemonv1.DiagnosticsChunk) (known bool) {
	r := s.runs
	now := s.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settle(now)
	run := r.find(nodeID, epoch, c.GetCommandId())
	if run == nil || run.operation != OperationDiagnostics {
		return false
	}
	if run.State != RunPending {
		return true
	}
	size, offset := len(c.GetData()), uint64(len(run.text))
	if size == 0 || size > maxDiagnosticsChunk || c.GetOffset() != offset || len(run.text)+size > maxDiagnosticsBytes || !r.fit(size) {
		run.fail(apierrors.CommandLost, now)
		return true
	}
	run.text = append(run.text, c.GetData()...)
	return true
}

// ApplyNodeResult finishes the run of a result the node sent in epoch. A
// result without a run of that node and epoch has no effect (S-04).
func (s *Service) ApplyNodeResult(nodeID string, epoch int64, res *daemonv1.CommandResult) {
	r := s.runs
	r.mu.Lock()
	r.settle(s.clock.Now())
	run := r.find(nodeID, epoch, res.GetCommandId())
	if run == nil || run.State != RunPending {
		r.mu.Unlock()
		return
	}
	text := run.text
	r.mu.Unlock()

	// Without the lock: redacting a bundle takes a while. The options of a
	// run never change, and a chunk behind the result cannot change text.
	code := apierrors.CommandLost
	done := NodeRun{}
	if res.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		done = run.outcome(res, text)
	} else if _, ok := apierrors.Describe(apierrors.Code(res.GetErrorCode())); ok {
		code = apierrors.Code(res.GetErrorCode())
	}

	now := s.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if run.State != RunPending || r.find(nodeID, epoch, res.GetCommandId()) != run {
		return
	}
	run.text = nil
	if done.DiskUsage == nil && done.ImagePrune == nil && done.Diagnostics == nil || !r.fit(done.size()) {
		run.fail(code, now)
		return
	}
	run.State, run.FinishedAt = RunSucceeded, &now
	run.DiskUsage, run.ImagePrune, run.Diagnostics = done.DiskUsage, done.ImagePrune, done.Diagnostics
	if run.Diagnostics != nil {
		r.nodes[nodeID].bundle = run
		r.settleAfter(DiagnosticsTTL)
	}
}

// nodeRun is a NodeRun with its binding: the node, the enrollment and the
// command it was sent as (S-04).
type nodeRun struct {
	NodeRun
	operation NodeOperation
	nodeID    string
	epoch     int64
	command   string
	deadline  time.Time
	text      []byte        // the parts of the bundle so far
	started   chan struct{} // closed when the run was sent or given up
}

func (r *nodeRun) fail(code apierrors.Code, at time.Time) {
	r.State, r.Error, r.FinishedAt, r.text = RunFailed, code, &at, nil
}

// size is the memory of a result beyond its fixed part.
func (r NodeRun) size() int {
	n := 0
	if r.Diagnostics != nil {
		n += len(r.Diagnostics.Content)
	}
	if r.ImagePrune != nil {
		for _, name := range r.ImagePrune.Images {
			n += len(name)
		}
	}
	return n
}

var redactedName = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// outcome checks the outcome of a succeeded command and returns it as the
// result of the run; no result is set for an outcome that is missing, belongs
// to another operation or is out of bounds (S-07).
func (r *nodeRun) outcome(res *daemonv1.CommandResult, text []byte) NodeRun {
	switch r.operation {
	case OperationDiskUsage:
		return NodeRun{DiskUsage: diskUsage(res.GetReadDockerDiskUsage())}
	case OperationImagePrune:
		if o := res.GetPruneImages(); o.GetDryRun() == r.DryRun {
			return NodeRun{ImagePrune: imagePrune(o)}
		}
	case OperationDiagnostics:
		return NodeRun{Diagnostics: diagnosticsBundle(res.GetCollectDiagnostics(), text)}
	}
	return NodeRun{}
}

func diskUsage(o *daemonv1.ReadDockerDiskUsageOutcome) *DiskUsage {
	if o == nil || max(o.GetContainersBytes(), o.GetImagesBytes(), o.GetBuildCacheBytes()) > maxHostBytes ||
		o.GetImagesTotal() > math.MaxInt32 || o.GetImagesActive() > o.GetImagesTotal() || !o.GetMeasuredAt().IsValid() {
		return nil
	}
	return &DiskUsage{
		ContainersBytes: int64(o.GetContainersBytes()), ImagesBytes: int64(o.GetImagesBytes()), BuildCacheBytes: int64(o.GetBuildCacheBytes()), //nolint:gosec // at most maxHostBytes
		ImagesTotal: int(o.GetImagesTotal()), ImagesActive: int(o.GetImagesActive()), MeasuredAt: o.GetMeasuredAt().AsTime(),
	}
}

func imagePrune(o *daemonv1.PruneImagesOutcome) *ImagePrune {
	names := o.GetImages()
	if o == nil || o.GetReclaimedBytes() > maxHostBytes || o.GetImagesRemoved() > math.MaxInt32 ||
		len(names) > min(int(o.GetImagesRemoved()), maxPrunedImages) ||
		slices.ContainsFunc(names, func(name string) bool { return name == "" || len(name) > maxImageNameBytes || hasControl(name) }) {
		return nil
	}
	return &ImagePrune{DryRun: o.GetDryRun(), ImagesRemoved: int(o.GetImagesRemoved()), ReclaimedBytes: int64(o.GetReclaimedBytes()), //nolint:gosec // at most maxHostBytes
		Images: append([]string{}, names...)}
}

// diagnosticsBundle checks that text arrived whole and redacts it a second
// time (S-13): the panel does not rely on the daemon for it.
func diagnosticsBundle(o *daemonv1.CollectDiagnosticsOutcome, text []byte) *Diagnostics {
	sum := sha256.Sum256(text)
	redacted := slices.Clone(o.GetRedacted())
	if o == nil || o.GetSizeBytes() != uint64(len(text)) || o.GetSha256() != hex.EncodeToString(sum[:]) || !utf8.Valid(text) ||
		len(redacted) > maxRedactedNames || slices.ContainsFunc(redacted, func(name string) bool { return !redactedName.MatchString(name) }) {
		return nil
	}
	content := logredact.New().String(string(text))
	if content != string(text) {
		redacted = append(redacted, "credentials")
		sum = sha256.Sum256([]byte(content))
	}
	slices.Sort(redacted)
	redacted = slices.Compact(redacted)
	if len(content) > maxDiagnosticsBytes || len(redacted) > maxRedactedNames {
		return nil
	}
	return &Diagnostics{Content: content, SHA256: hex.EncodeToString(sum[:]), Redacted: append([]string{}, redacted...)}
}

// nodeRuns are the runs of all nodes; safe for concurrent use.
type nodeRuns struct {
	clock clock.Clock
	mu    sync.Mutex
	nodes map[string]*nodeRunSet
	room  int // maxRunBytes

	streams NodeStreams
}

type nodeRunSet struct {
	latest [nodeOperationCount]*nodeRun
	// starting are the runs whose command is not sent yet. Nobody sees them:
	// one that is not sent has never been. The node may answer one before the
	// sender returns, so results find it.
	starting [nodeOperationCount]*nodeRun
	// bundle is the latest succeeded diagnostics run: it stays available
	// while a newer one is pending or after that one failed.
	bundle *nodeRun
}

func newNodeRuns(clk clock.Clock) *nodeRuns {
	return &nodeRuns{clock: clk, nodes: map[string]*nodeRunSet{}, room: maxRunBytes}
}

// all returns every run of the set once.
func (n *nodeRunSet) all() []*nodeRun {
	runs := make([]*nodeRun, 0, len(n.latest)+len(n.starting)+1)
	for _, run := range slices.Concat(n.latest[:], n.starting[:], []*nodeRun{n.bundle}) {
		if run != nil && !slices.Contains(runs, run) {
			runs = append(runs, run)
		}
	}
	return runs
}

// start sends run and makes it the latest one of its node and operation, or
// returns the pending one that does the same. While another caller is starting
// one it waits for the outcome: the run of that caller, or its own.
func (r *nodeRuns) start(ctx context.Context, run *nodeRun, send func() error) (NodeRun, error) {
	for {
		pending, starting, end := r.begin(run, r.clock.Now())
		switch {
		case starting != nil:
			select {
			case <-starting:
				continue
			case <-ctx.Done():
				return NodeRun{}, ctx.Err()
			}
		case pending != nil && (pending.DryRun != run.DryRun || !pending.Options.same(run.Options)):
			return NodeRun{}, problem.New(apierrors.Conflict, "The node is still busy with a run that has other options.")
		case pending != nil:
			return *pending, nil
		}
		sent := false
		defer func() { end(sent) }()
		out := run.NodeRun // the node may answer before this returns
		if err := send(); err != nil {
			return NodeRun{}, err
		}
		sent = true
		return out, nil
	}
}

// begin takes the operation of the node for run, whose time starts now; end
// makes run the latest one if its command was sent, and gives it up otherwise.
// It returns the pending run of the same enrollment instead, or a channel that
// closes when the run that another caller is starting is through.
func (r *nodeRuns) begin(run *nodeRun, now time.Time) (pending *NodeRun, starting <-chan struct{}, end func(sent bool)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settle(now)
	set := r.nodes[run.nodeID]
	if set == nil {
		set = &nodeRunSet{}
		r.nodes[run.nodeID] = set
	}
	if other := set.starting[run.operation]; other != nil {
		return nil, other.started, nil
	}
	for _, old := range set.all() {
		if old.epoch < run.epoch {
			set.drop(old) // of an earlier enrollment
		}
	}
	if latest := set.latest[run.operation]; latest != nil && latest.epoch == run.epoch && latest.State == RunPending {
		return new(latest.NodeRun), nil, nil
	}
	run.State, run.CreatedAt, run.deadline = RunPending, now, now.Add(runLifetime[run.operation])
	run.started = make(chan struct{})
	set.starting[run.operation] = run
	return nil, nil, func(sent bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		set.starting[run.operation] = nil
		if sent {
			set.latest[run.operation] = run
		}
		close(run.started)
		r.settle(r.clock.Now())
	}
}

// deliver sends the command of run.
func (r *nodeRuns) deliver(ctx context.Context, run *nodeRun) error {
	cmd := &daemonv1.Command{CommandId: run.command, ExpiresAt: timestamppb.New(r.clock.Now().Add(commandDelivery))}
	switch run.operation {
	case OperationDiskUsage:
		cmd.Action = &daemonv1.Command_ReadDockerDiskUsage{ReadDockerDiskUsage: &daemonv1.ReadDockerDiskUsage{}}
	case OperationImagePrune:
		cmd.Action = &daemonv1.Command_PruneImages{PruneImages: &daemonv1.PruneImages{DryRun: run.DryRun}}
	case OperationDiagnostics:
		o := &daemonv1.CollectDiagnostics{IncludeEndpoints: run.Options.IncludeEndpoints, IncludeLogs: run.Options.IncludeLogs}
		if o.IncludeLogs {
			o.LogLines = uint32(run.Options.LogLines) //nolint:gosec // 1 to MaxDiagnosticsLogLines
		}
		cmd.Action = &daemonv1.Command_CollectDiagnostics{CollectDiagnostics: o}
		r.settleAfter(runLifetime[run.operation])
	}
	r.mu.Lock()
	streams := r.streams
	r.mu.Unlock()
	return streams.SendEpoch(ctx, run.nodeID, run.epoch, cmd)
}

func (r *nodeRuns) connected(nodeID string, epoch int64) bool {
	r.mu.Lock()
	streams := r.streams
	r.mu.Unlock()
	return streams != nil && streams.ConnectedEpoch(nodeID, epoch)
}

func (r *nodeRuns) latest(nodeID string, epoch int64, op NodeOperation, now time.Time) (NodeRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settle(now)
	if set := r.nodes[nodeID]; set != nil && set.latest[op] != nil && set.latest[op].epoch == epoch {
		return set.latest[op].NodeRun, true
	}
	return NodeRun{}, false
}

func (r *nodeRuns) bundle(nodeID string, epoch int64, now time.Time) (Diagnostics, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settle(now)
	if set := r.nodes[nodeID]; set != nil && set.bundle != nil && set.bundle.epoch == epoch {
		return *set.bundle.Diagnostics, true
	}
	return Diagnostics{}, false
}

// find returns the latest run of the node that was sent as command in epoch,
// also while its sender is still at it.
func (r *nodeRuns) find(nodeID string, epoch int64, command string) *nodeRun {
	if set := r.nodes[nodeID]; set != nil {
		for _, run := range slices.Concat(set.latest[:], set.starting[:]) {
			if run != nil && run.epoch == epoch && run.command == command {
				return run
			}
		}
	}
	return nil
}

// settle ends what the time ended: pending runs past their deadline and
// bundles older than DiagnosticsTTL.
func (r *nodeRuns) settle(now time.Time) {
	for id, set := range r.nodes {
		runs := set.all()
		for _, run := range runs {
			if run.State == RunPending && !now.Before(run.deadline) {
				run.fail(apierrors.CommandExpired, run.deadline)
			}
			if run.Diagnostics != nil && !now.Before(run.FinishedAt.Add(DiagnosticsTTL)) {
				set.drop(run)
			}
		}
		if len(set.all()) == 0 {
			delete(r.nodes, id)
		}
	}
}

// settleAfter drops a text on time when nobody asks for it.
func (r *nodeRuns) settleAfter(d time.Duration) {
	time.AfterFunc(d, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.settle(r.clock.Now())
	})
}

func (n *nodeRunSet) drop(run *nodeRun) {
	for op := range n.latest {
		if n.latest[op] == run {
			n.latest[op] = nil
		}
	}
	if n.bundle == run {
		n.bundle = nil
	}
}

// fit makes room for size more bytes: the oldest finished results go first.
// It reports false when the texts still arriving take the whole room.
func (r *nodeRuns) fit(size int) bool {
	for {
		used := size
		var oldest *nodeRun
		var holder *nodeRunSet
		for _, set := range r.nodes {
			for _, run := range set.all() {
				used += len(run.text) + run.size()
				if run.size() > 0 && (oldest == nil || run.FinishedAt.Before(*oldest.FinishedAt)) {
					oldest, holder = run, set
				}
			}
		}
		if used <= r.room {
			return true
		}
		if oldest == nil {
			return false
		}
		holder.drop(oldest)
	}
}
