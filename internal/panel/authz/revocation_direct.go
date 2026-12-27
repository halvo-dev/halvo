package authz

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The way of a RevokeSessions command to its node (S-03, TASK-0659). The
// transaction of a revocation notifies RevocationChannel with the command
// IDs. PostgreSQL delivers that at the commit and never after a rollback, so
// no caller has to report its commit. DirectDelivery listens and makes one
// attempt at once. The job in RevocationQueue is the safety net: it delivers
// whatever the direct attempt did not, so an attempt may be dropped or lost
// at any point.
const (
	// RevocationChannel carries the IDs of new revocation commands.
	RevocationChannel = "halvo_revocation"
	// RevocationQueue is the River queue of the delivery jobs: a full default
	// queue cannot delay them.
	RevocationQueue = "authz_revocations"

	// revocationSendTimeout bounds handing a command to a node's stream.
	revocationSendTimeout = 5 * time.Second

	// directWorkers bounds the parallel direct attempts and with them their
	// pool connections; directBacklog bounds the waiting ones.
	directWorkers = 4
	directBacklog = 256
	// directAttemptTimeout bounds one direct attempt.
	directAttemptTimeout = 10 * time.Second

	listenConnectTimeout = 10 * time.Second
	listenCheckInterval  = time.Minute
	listenBackoffMin     = time.Second
	listenBackoffMax     = time.Minute
)

// RevocationQueueConfig is the layout of RevocationQueue. One worker is
// enough, because a delivery only writes to a stream; the short cooldown lets
// it start up to 100 jobs per second instead of River's default of 10.
func RevocationQueueConfig() river.QueueConfig {
	return river.QueueConfig{MaxWorkers: 1, FetchCooldown: 10 * time.Millisecond}
}

// notifyCommands announces the commands at the commit of tx. The channel is a
// constant and a payload is one ID, so the call stays far below PostgreSQL's
// limits (63 and 8000 bytes), and it needs no privilege: its failure would
// undo the revocation.
func notifyCommands(ctx context.Context, tx pgx.Tx, commands []string) error {
	if len(commands) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, id) FROM unnest($2::text[]) AS id`, RevocationChannel, commands); err != nil {
		return fmt.Errorf("authz: announce revocation: %w", err)
	}
	return nil
}

var errNodeBusy = errors.New("authz: another delivery to the node is still open")

// DirectDelivery is the direct attempt after the commit of a revocation.
type DirectDelivery struct {
	Revoker *Revoker
	Logger  *slog.Logger
	// Connect opens the connection that listens. It is not a pool
	// connection, because it is held for as long as the panel runs.
	Connect func(ctx context.Context) (*pgx.Conn, error)
	// Wait pauses between two attempts to connect.
	Wait func(ctx context.Context, d time.Duration) error
	// CheckInterval is how long a silent connection is trusted.
	CheckInterval time.Duration

	mu   sync.Mutex
	busy map[string]bool // nodes a direct attempt is sending to
}

// NewDirectDelivery returns the direct delivery of r's revocations.
func NewDirectDelivery(r *Revoker) *DirectDelivery {
	return &DirectDelivery{Revoker: r, Logger: r.Logger, Connect: connectLike(r.Pool), Wait: wait, CheckInterval: listenCheckInterval, busy: map[string]bool{}}
}

func connectLike(pool *pgxpool.Pool) func(ctx context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		return pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	}
}

func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Run listens until ctx ends and returns once its attempts have ended. A lost
// connection is opened again with a growing pause and logged once. What was
// announced in between is not looked up: the jobs deliver it.
func (d *DirectDelivery) Run(ctx context.Context) {
	commands := make(chan string, directBacklog)
	var workers sync.WaitGroup
	defer workers.Wait()
	defer close(commands)
	for range directWorkers {
		workers.Go(func() {
			for id := range commands {
				d.attempt(ctx, id)
			}
		})
	}
	down, pause := false, listenBackoffMin
	for {
		err := d.listen(ctx, commands, func() {
			if down {
				d.Logger.InfoContext(ctx, "Direct delivery of revocations works again")
			}
			down, pause = false, listenBackoffMin
		})
		if ctx.Err() != nil {
			return
		}
		if !down {
			d.Logger.WarnContext(ctx, "Direct delivery of revocations is interrupted; the job queue delivers them until the database connection is back", "error", err.Error())
			down = true
		}
		if d.Wait(ctx, pause) != nil {
			return
		}
		pause = min(2*pause, listenBackoffMax)
	}
}

// listen hands announced commands to the workers until the connection fails.
func (d *DirectDelivery) listen(ctx context.Context, commands chan<- string, connected func()) error {
	conn, err := d.connect(ctx)
	if err != nil {
		return err
	}
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = conn.Close(closing)
	}()
	connected()
	for {
		n, err := d.waitForNotification(ctx, conn)
		if err != nil {
			return err
		}
		// Every login of the database can notify the channel, so the payload
		// is only a hint: an ID that names no open command does nothing.
		if n == nil || !ids.Valid(ids.Command, n.Payload) {
			continue
		}
		select {
		case commands <- n.Payload:
		default:
			d.Logger.DebugContext(ctx, "Direct delivery of a revocation left to its job: too many at once", "command_id", n.Payload)
		}
	}
}

func (d *DirectDelivery) connect(ctx context.Context) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, listenConnectTimeout)
	defer cancel()
	conn, err := d.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, "LISTEN "+RevocationChannel); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	return conn, nil
}

// waitForNotification returns nil without an error after a silent interval in
// which the connection still answered.
func (d *DirectDelivery) waitForNotification(ctx context.Context, conn *pgx.Conn) (*pgconn.Notification, error) {
	waiting, cancel := context.WithTimeout(ctx, d.CheckInterval)
	defer cancel()
	n, err := conn.WaitForNotification(waiting)
	if err == nil {
		return n, nil
	}
	if ctx.Err() != nil || waiting.Err() == nil || conn.IsClosed() {
		return nil, err
	}
	checking, stop := context.WithTimeout(ctx, listenConnectTimeout)
	defer stop()
	return nil, conn.Ping(checking)
}

// attempt delivers one command. It fails quietly: the job tries again.
func (d *DirectDelivery) attempt(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(ctx, directAttemptTimeout)
	defer cancel()
	if _, err := d.Revoker.deliver(ctx, id, d.send); err != nil {
		d.Logger.DebugContext(ctx, "Direct delivery of a revocation left to its job", "command_id", id, "error", err.Error())
	}
}

// send hands the command to the node unless another direct attempt is still
// doing that: a node that does not take its command holds one worker, not all.
func (d *DirectDelivery) send(ctx context.Context, nodeID string, cmd *daemonv1.Command) error {
	d.mu.Lock()
	if d.busy[nodeID] {
		d.mu.Unlock()
		return errNodeBusy
	}
	d.busy[nodeID] = true
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.busy, nodeID)
		d.mu.Unlock()
	}()
	return d.Revoker.send(ctx, nodeID, cmd)
}
