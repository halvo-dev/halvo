package servers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

const (
	consoleDeliveryWindow = 10 * time.Second
	consoleResultTimeout  = 15 * time.Second
	consoleResultPoll     = 100 * time.Millisecond
)

func validConsoleLine(line string) bool {
	return line != "" && len(line) <= 1024 && utf8.ValidString(line) && !strings.ContainsFunc(line, unicode.IsControl)
}

func (s *Service) queueConsole(ctx context.Context, tx pgx.Tx, subj authz.Subject, srv Server, id, line, source string, window time.Duration) error {
	now := s.Clock.Now()
	if err := s.insertCommand(ctx, tx, id, srv, "console", now.Add(window), now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.commands SET console_line=$2 WHERE id=$1`, id, line); err != nil {
		return dbErr("store queued console command", err)
	}
	return s.recordServer(ctx, tx, subj, srv, genactivity.ServerConsoleCommand,
		map[string]any{"command_id": id, "length": int64(len(line)), "source": source})
}

// SendConsole admits a REST command and waits for the daemon's confirmed
// outcome after commit. A retry with the same key observes the same command.
func (s *Service) SendConsole(ctx context.Context, subj authz.Subject, serverID, line string, key *string) error {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return err
	}
	if err := s.require(ctx, subj, srv, permissions.ServerConsoleCommand); err != nil {
		return err
	}
	if !validConsoleLine(line) {
		return problem.Validation(problem.Field("/line", apierrors.ValidationFailed))
	}
	// Scope the stored key to this endpoint, server and credential. The
	// leading control character cannot occur in a client-supplied key.
	if key != nil {
		credential := ""
		if subj.Key != nil {
			credential = subj.Key.ID()
		}
		digest := sha256.Sum256([]byte(serverID + "\x00" + credential + "\x00" + *key))
		key = ptr("\x01console:" + hex.EncodeToString(digest[:]))
	}
	hash := sha256.Sum256([]byte(line))
	id := ids.New(ids.Command)
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// The server comes before the key (withIdempotencyKey), also for a
		// repeated request: it answers only a caller who still may do this.
		cur, err := s.lockAndLoad(ctx, tx, srv.ID)
		if err != nil {
			return err
		}
		replay, err := s.claimIdempotency(ctx, tx, subj, key, hash)
		if err != nil {
			return err
		}
		if err := s.recheckClient(ctx, tx, subj, cur, permissions.ServerConsoleCommand); err != nil {
			return err
		}
		if replay != nil {
			if err := json.Unmarshal(replay.Body, &id); err != nil {
				return dbErr("decode console replay", err)
			}
			return errReplay
		}
		if err := nodemaint.Check(ctx, tx, cur.ID); err != nil {
			return err
		}
		if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
			return err
		}
		if err := restoreConflict(ctx, tx, cur.ID, false); err != nil {
			return err
		}
		online, err := Online(ctx, tx, cur.ID)
		if err != nil {
			return dbErr("server online", err)
		}
		if !online || cur.InstallState == InstallPending || cur.InstallState == InstallRunning {
			return problem.New(apierrors.ServerNotRunning, "")
		}
		node, err := s.Infra.GetNode(ctx, tx, cur.NodeID)
		if err != nil {
			return err
		}
		if !node.Online(s.Clock.Now()) {
			return problem.New(apierrors.NodeOffline, "")
		}
		if err := s.queueConsole(ctx, tx, subj, cur, id, line, "api", consoleDeliveryWindow); err != nil {
			return err
		}
		if key != nil {
			if err := store.New(tx).SetIdempotencyResponse(ctx, store.SetIdempotencyResponseParams{
				CallerID: subj.UserID, Key: *key, Status: ptr(int32(204)), Response: marshal(id),
			}); err != nil {
				return err
			}
		}
		return s.runBeforeCommit(ctx, tx)
	})
	if err != nil && !errors.Is(err, errReplay) {
		return err
	}
	return s.waitConsole(ctx, id)
}

func (s *Service) waitConsole(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, consoleResultTimeout)
	defer cancel()
	ticker := time.NewTicker(consoleResultPoll)
	defer ticker.Stop()
	uncertain := problem.New(apierrors.ConsoleWriteUncertain, "")
	for {
		cmd, err := store.New(s.Pool).GetCommand(ctx, id)
		switch {
		case ctx.Err() != nil || db.IsNoRows(err):
			return uncertain
		case err != nil:
			return dbErr("read console result", err)
		case cmd.Status == StatusSucceeded:
			return nil
		case cmd.Status == StatusExpired:
			return uncertain
		case cmd.Status == StatusFailed:
			if cmd.ErrorCode != nil {
				switch code := apierrors.Code(*cmd.ErrorCode); code {
				case apierrors.ServerNotRunning, apierrors.ValidationFailed, apierrors.NotFound:
					return problem.New(code, "")
				}
			}
			return uncertain
		}
		select {
		case <-ctx.Done():
			return uncertain
		case <-ticker.C:
		}
	}
}
