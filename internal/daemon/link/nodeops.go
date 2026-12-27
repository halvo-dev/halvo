package link

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Bounds of the node operations (node_link.proto, S-07). The panel gives up
// on a run later than the daemon does.
const (
	diskUsageTimeout   = 55 * time.Second
	diagnosticsTimeout = 60 * time.Second
	// PruneBudget ends an image prune between two images. pruneTimeout also
	// covers the image that is being removed then.
	PruneBudget  = 8 * time.Minute
	pruneTimeout = 11 * time.Minute

	maxPrunedImages     = 100
	maxPrunedImageName  = 512
	maxDiagnostics      = 1 << 20
	maxDiagnosticsLines = 500
	diagnosticsChunk    = 256 << 10
	maxRedactedNames    = 64
)

// The journal actions of the node operations. An older daemon reads only
// finished rows with them, which it reports and never runs.
const (
	actionDiskUsage   = "docker-disk-usage"
	actionPruneImages = "image-prune"
	actionDiagnostics = "diagnostics"
)

// NodeOperator runs the commands of NodeLink v1.13 that concern the node and
// none of its servers (TASK-0581).
type NodeOperator interface {
	DiskUsage(ctx context.Context) (*daemonv1.ReadDockerDiskUsageOutcome, error)
	PruneImages(ctx context.Context, dryRun bool) (*daemonv1.PruneImagesOutcome, error)
	// Diagnostics returns the redacted bundle and the names of what it
	// redacted.
	Diagnostics(ctx context.Context, options *daemonv1.CollectDiagnostics) (text string, redacted []string, err error)
}

// NodeOperations runs the node operations beside the command dispatcher, one
// of each kind at a time: they take minutes and have no server whose queue
// they could wait in. A run outlives the stream that asked for it.
//
// Only a finished run is journaled, so a redelivered command gets its result
// and never runs twice. A daemon that stops journals its runs as lost.
// The text of a diagnostics bundle is never journaled: it leaves in chunks
// ahead of the result, and a panel that missed them fails the run.
type NodeOperations struct {
	operator NodeOperator
	db       *store.Store
	log      *slog.Logger
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup

	mu      sync.Mutex
	running map[string]string // action → command ID
	stream  *nodeStream
}

// nodeStream is the outgoing side of one stream to the panel.
type nodeStream struct {
	ctx      context.Context
	outgoing chan<- *daemonv1.ConnectRequest
}

func (s *nodeStream) send(ctx context.Context, m *daemonv1.ConnectRequest) bool {
	select {
	case s.outgoing <- m:
		return true
	case <-s.ctx.Done():
	case <-ctx.Done():
	}
	return false
}

// NewNodeOperations returns the node operations of a daemon; Close ends them.
func NewNodeOperations(ctx context.Context, operator NodeOperator, db *store.Store, log *slog.Logger) *NodeOperations {
	ctx, cancel := context.WithCancel(ctx)
	return &NodeOperations{operator: operator, db: db, log: log, ctx: ctx, cancel: cancel, running: map[string]string{}}
}

// Close stops the running operations and waits for them, also for their
// journal rows; the store must still be open.
func (o *NodeOperations) Close() {
	o.cancel()
	o.wg.Wait()
}

// attach makes s the stream that chunks leave on; detach undoes it.
func (o *NodeOperations) attach(s *nodeStream) (detach func()) {
	o.mu.Lock()
	o.stream = s
	o.mu.Unlock()
	return func() {
		o.mu.Lock()
		if o.stream == s {
			o.stream = nil
		}
		o.mu.Unlock()
	}
}

// nodeRun does the work of one command and fills its result.
type nodeRun func(ctx context.Context, result *daemonv1.CommandResult) error

// plan returns the action, time limit and work of a node operation; an empty
// action means that the command is none.
func (o *NodeOperations) plan(c *daemonv1.Command) (action string, limit time.Duration, run nodeRun, err error) {
	switch a := c.GetAction().(type) {
	case *daemonv1.Command_ReadDockerDiskUsage:
		return actionDiskUsage, diskUsageTimeout, o.diskUsage, nil
	case *daemonv1.Command_PruneImages:
		dryRun := a.PruneImages.GetDryRun()
		return actionPruneImages, pruneTimeout, func(ctx context.Context, r *daemonv1.CommandResult) error {
			return o.pruneImages(ctx, dryRun, r)
		}, nil
	case *daemonv1.Command_CollectDiagnostics:
		options := a.CollectDiagnostics
		if lines := options.GetLogLines(); lines > maxDiagnosticsLines || lines == 0 && options.GetIncludeLogs() {
			err = runtime.Failure("validation_failed")
		}
		return actionDiagnostics, diagnosticsTimeout, func(ctx context.Context, r *daemonv1.CommandResult) error {
			return o.diagnostics(ctx, options, r)
		}, err
	}
	return "", 0, nil, nil
}

// submit takes a node operation; false leaves the command to the dispatcher.
// It never waits for the operation.
func (o *NodeOperations) submit(ctx context.Context, c *daemonv1.Command, send func(*daemonv1.ConnectRequest)) bool {
	action, limit, run, err := o.plan(c)
	if action == "" {
		return false
	}
	log := o.log.With("command_id", c.GetCommandId(), "action", action)
	if err == nil {
		err = o.start(ctx, c, action, limit, run, send)
	}
	if err != nil {
		log.Warn("command rejected", "error_code", runtime.Code(err))
		send(commandFailure(c, err))
		return true
	}
	log.Info("command received")
	return true
}

func (o *NodeOperations) start(ctx context.Context, c *daemonv1.Command, action string, limit time.Duration, run nodeRun, send func(*daemonv1.ConnectRequest)) error {
	id := c.GetCommandId()
	if !ids.Valid(ids.Command, id) || c.GetExpiresAt() == nil || c.GetExpiresAt().CheckValid() != nil {
		return runtime.Failure("validation_failed")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.running[action] == id {
		return nil // a redelivery; the result follows
	}
	done, err := o.db.Command(ctx, id)
	if err != nil {
		return runtime.Failure("storage_failed")
	}
	if done != nil {
		send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: done.Result()}})
		return nil
	}
	now := time.Now()
	switch {
	case !now.Before(c.GetExpiresAt().AsTime()):
		return runtime.Failure("command_expired")
	case o.running[action] != "" || o.ctx.Err() != nil:
		return runtime.Failure("server_busy")
	}
	o.running[action] = id
	o.wg.Go(func() {
		defer func() {
			o.mu.Lock()
			delete(o.running, action)
			o.mu.Unlock()
		}()
		o.finish(id, action, now, limit, run)
	})
	return nil
}

// finish runs the operation and journals its result. The journal wakes the
// stream, which then sends the result, behind the chunks that run queued.
func (o *NodeOperations) finish(id, action string, received time.Time, limit time.Duration, run nodeRun) {
	log := o.log.With("command_id", id, "action", action)
	result := &daemonv1.CommandResult{CommandId: id}
	ctx, cancel := context.WithTimeout(o.ctx, limit)
	err := run(ctx, result)
	if err != nil {
		log.Warn("node operation failed", "error", err.Error())
		if o.ctx.Err() != nil {
			err = runtime.Failure("command_lost")
		}
	}
	cancel()
	row := &store.Command{ID: id, Action: action, Phase: "done", ReceivedAt: received, CompletedAt: time.Now(), Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED}
	if err != nil {
		row.Outcome, row.ErrorCode = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, runtime.Code(err)
	} else if row.Transfer, err = proto.Marshal(result); err != nil {
		// Transfer is the journal's field for a whole result.
		log.Error("node operation not journaled", "error", err.Error())
		return
	}
	// A daemon that stops still writes the row.
	ctx, cancel = context.WithTimeout(context.WithoutCancel(o.ctx), 10*time.Second)
	defer cancel()
	if err = o.db.Commit(ctx, nil, []*store.Command{row}, nil); err != nil {
		// Without a row there is no result; the panel's run ends by its time
		// limit.
		log.Error("node operation not journaled", "error", err.Error())
	}
}

func (o *NodeOperations) diskUsage(ctx context.Context, r *daemonv1.CommandResult) (err error) {
	r.ReadDockerDiskUsage, err = o.operator.DiskUsage(ctx)
	if err == nil && r.ReadDockerDiskUsage.GetMeasuredAt() == nil {
		r.ReadDockerDiskUsage.MeasuredAt = timestamppb.Now()
	}
	return err
}

func (o *NodeOperations) pruneImages(ctx context.Context, dryRun bool, r *daemonv1.CommandResult) error {
	out, err := o.operator.PruneImages(ctx, dryRun)
	if err != nil {
		return err
	}
	out.DryRun = dryRun
	var names []string
	for _, name := range out.GetImages() {
		if len(names) < maxPrunedImages && name != "" && len(name) <= maxPrunedImageName {
			names = append(names, name)
		}
	}
	out.Images = names
	r.PruneImages = out
	return nil
}

func (o *NodeOperations) diagnostics(ctx context.Context, options *daemonv1.CollectDiagnostics, r *daemonv1.CommandResult) error {
	text, redacted, err := o.operator.Diagnostics(ctx, options)
	if err != nil {
		return err
	}
	if text == "" || len(text) > maxDiagnostics {
		return errors.New("the bundle is empty or too large")
	}
	sum := sha256.Sum256([]byte(text))
	r.CollectDiagnostics = &daemonv1.CollectDiagnosticsOutcome{SizeBytes: uint64(len(text)), Sha256: hex.EncodeToString(sum[:]), Redacted: redacted[:min(len(redacted), maxRedactedNames)]}
	o.mu.Lock()
	stream := o.stream
	o.mu.Unlock()
	if stream == nil {
		return nil // the panel misses the text and fails the run
	}
	for offset := 0; offset < len(text); offset += diagnosticsChunk {
		chunk := &daemonv1.DiagnosticsChunk{CommandId: r.GetCommandId(), Offset: uint64(offset), Data: []byte(text[offset:min(offset+diagnosticsChunk, len(text))])}
		if !stream.send(ctx, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_DiagnosticsChunk{DiagnosticsChunk: chunk}}) {
			return ctx.Err() // nil for a lost stream, see above
		}
	}
	return nil
}
