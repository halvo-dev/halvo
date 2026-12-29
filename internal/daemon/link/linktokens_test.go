package link

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type linkStore struct {
	added []store.LinkToken
	err   error
	block <-chan struct{}
}

func (s *linkStore) AddLinkToken(ctx context.Context, l store.LinkToken, _ time.Time) error {
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if s.err == nil {
		s.added = append(s.added, l)
	}
	return s.err
}

func grantLink(node string, now time.Time, change func(*daemonv1.GrantLinkToken)) *daemonv1.Command {
	g := &daemonv1.GrantLinkToken{TokenSha256: make([]byte, 32), NodeId: node, ServerId: ids.New(ids.Server), UserId: ids.New(ids.User),
		Operation: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_DOWNLOAD, Path: "logs/latest.log", ExpiresAt: timestamppb.New(now.Add(tokens.LinkLifetime)), AuthVersion: 2, GrantGeneration: 3}
	if change != nil {
		change(g)
	}
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(now.Add(time.Minute)), Action: &daemonv1.Command_GrantLinkToken{GrantLinkToken: g}}
}

func upload(g *daemonv1.GrantLinkToken) {
	g.Operation, g.Path = daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_UPLOAD, "."
}

func backupLink(g *daemonv1.GrantLinkToken) {
	g.Operation, g.Path, g.BackupId, g.DownloadJti = daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_BACKUP_DOWNLOAD, "", ids.New(ids.Backup), strings.Repeat("a", 22)
}

// The node stores what the message says and answers for its own node only;
// everything out of bounds is refused before the store.
//
// Task: TASK-0615 AC-01 AC-03 (S-04)
func TestAttackGrantLinkToken(t *testing.T) {
	node, now := ids.New(ids.Node), time.Unix(1_800_000_000, 0)
	submit := func(c *daemonv1.Command, storeErr error) (*linkStore, string) {
		t.Helper()
		s := &linkStore{err: storeErr}
		b := WithLinkTokens(testBackend{}, &LinkTokens{Store: s, NodeID: node, Now: func() time.Time { return now }})
		r, err := b.Submit(t.Context(), c)
		if err != nil {
			return s, runtime.Code(err)
		}
		if res := r.GetCommandResult(); res.GetCommandId() != c.GetCommandId() || res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal(res)
		}
		return s, ""
	}
	for name, change := range map[string]func(*daemonv1.GrantLinkToken){
		"file": nil, "upload into the root": upload, "backup": backupLink,
		"upload that replaces": func(g *daemonv1.GrantLinkToken) { upload(g); g.Path, g.Replace = "world", true },
		"the clock difference": func(g *daemonv1.GrantLinkToken) {
			g.ExpiresAt = timestamppb.New(now.Add(tokens.LinkLifetime + tokens.LinkClockSkew))
		},
		"the last moment of it": func(g *daemonv1.GrantLinkToken) { g.ExpiresAt = timestamppb.New(now.Add(1)) },
	} {
		c := grantLink(node, now, change)
		g := c.GetGrantLinkToken()
		s, code := submit(c, nil)
		want := store.LinkToken{NodeID: node, ServerID: g.GetServerId(), UserID: g.GetUserId(), Operation: g.GetOperation(), Path: g.GetPath(), Replace: g.GetReplace(),
			BackupID: g.GetBackupId(), DownloadJTI: g.GetDownloadJti(), ExpiresAt: g.GetExpiresAt().AsTime(), AuthVersion: 2, GrantGeneration: 3}
		if code != "" || !slices.Equal(s.added, []store.LinkToken{want}) {
			t.Errorf("%s: %q, stored %+v", name, code, s.added)
		}
	}
	for name, c := range map[string]struct {
		change func(*daemonv1.GrantLinkToken)
		code   string
	}{
		"another node":         {func(g *daemonv1.GrantLinkToken) { g.NodeId = ids.New(ids.Node) }, "not_found"},
		"no node":              {func(g *daemonv1.GrantLinkToken) { g.NodeId = "" }, "validation_failed"},
		"no hash":              {func(g *daemonv1.GrantLinkToken) { g.TokenSha256 = nil }, "validation_failed"},
		"a short hash":         {func(g *daemonv1.GrantLinkToken) { g.TokenSha256 = make([]byte, 31) }, "validation_failed"},
		"a long hash":          {func(g *daemonv1.GrantLinkToken) { g.TokenSha256 = make([]byte, 33) }, "validation_failed"},
		"a server ID":          {func(g *daemonv1.GrantLinkToken) { g.ServerId = "srv_x" }, "validation_failed"},
		"a user ID":            {func(g *daemonv1.GrantLinkToken) { g.UserId = g.GetServerId() }, "validation_failed"},
		"no operation":         {func(g *daemonv1.GrantLinkToken) { g.Operation = 0 }, "validation_failed"},
		"an unknown operation": {func(g *daemonv1.GrantLinkToken) { g.Operation = 4 }, "validation_failed"},
		"no path":              {func(g *daemonv1.GrantLinkToken) { g.Path = "" }, "validation_failed"},
		"the root as a file":   {func(g *daemonv1.GrantLinkToken) { g.Path = "." }, "validation_failed"},
		"an absolute path":     {func(g *daemonv1.GrantLinkToken) { g.Path = "/etc/passwd" }, "validation_failed"},
		"a way out":            {func(g *daemonv1.GrantLinkToken) { g.Path = "a/../../b" }, "validation_failed"},
		"a NUL":                {func(g *daemonv1.GrantLinkToken) { g.Path = "a\x00b" }, "validation_failed"},
		"an upload way out":    {func(g *daemonv1.GrantLinkToken) { upload(g); g.Path = "../x" }, "validation_failed"},
		"a download replaces":  {func(g *daemonv1.GrantLinkToken) { g.Replace = true }, "validation_failed"},
		"a file with a backup": {func(g *daemonv1.GrantLinkToken) { g.BackupId = ids.New(ids.Backup) }, "validation_failed"},
		"a backup with a path": {func(g *daemonv1.GrantLinkToken) { backupLink(g); g.Path = "a" }, "validation_failed"},
		"a backup without ID":  {func(g *daemonv1.GrantLinkToken) { backupLink(g); g.BackupId = "" }, "validation_failed"},
		"a backup without jti": {func(g *daemonv1.GrantLinkToken) { backupLink(g); g.DownloadJti = "" }, "validation_failed"},
		"no expiry":            {func(g *daemonv1.GrantLinkToken) { g.ExpiresAt = nil }, "validation_failed"},
		"expired":              {func(g *daemonv1.GrantLinkToken) { g.ExpiresAt = timestamppb.New(now) }, "validation_failed"},
		"too long a life": {func(g *daemonv1.GrantLinkToken) {
			g.ExpiresAt = timestamppb.New(now.Add(tokens.LinkLifetime + tokens.LinkClockSkew + 1))
		}, "validation_failed"},
		"no auth version":       {func(g *daemonv1.GrantLinkToken) { g.AuthVersion = 0 }, "validation_failed"},
		"no generation":         {func(g *daemonv1.GrantLinkToken) { g.GrantGeneration = 0 }, "validation_failed"},
		"an impossible version": {func(g *daemonv1.GrantLinkToken) { g.AuthVersion = 1 << 63 }, "validation_failed"},
	} {
		if s, code := submit(grantLink(node, now, c.change), nil); code != c.code || len(s.added) != 0 {
			t.Errorf("%s: %q, want %q; stored %d", name, code, c.code, len(s.added))
		}
	}
	late := grantLink(node, now, nil)
	late.ExpiresAt = timestamppb.New(now)
	if s, code := submit(late, nil); code != "command_expired" || len(s.added) != 0 {
		t.Error("an expired command", code)
	}
	if _, code := submit(grantLink(node, now, nil), runtime.Failure("rate_limited")); code != "rate_limited" {
		t.Error("a full store", code)
	}
}

// A link that a wrong clock makes unusable names the clock in the log of the
// node, without the hash and the path. Any other refusal does not.
//
// Task: TASK-0615 AC-05
func TestTASK0615LinkTokenNamesAWrongClock(t *testing.T) {
	node, now := ids.New(ids.Node), time.Unix(1_800_000_000, 0)
	for name, tc := range map[string]struct {
		offset time.Duration // of the node's clock
		change func(*daemonv1.GrantLinkToken)
		log    string
	}{
		"right":            {0, nil, ""},
		"another reason":   {0, func(g *daemonv1.GrantLinkToken) { g.Path = "../x" }, ""},
		"within the grace": {-tokens.LinkClockSkew, nil, ""},
		"behind":           {-tokens.LinkClockSkew - 1, nil, "the clock of this node is behind"},
		"ahead":            {time.Minute, nil, "the clock of this node is ahead"},
	} {
		var log strings.Builder
		c := grantLink(node, now, tc.change)
		b := WithLinkTokens(testBackend{}, &LinkTokens{Store: &linkStore{}, NodeID: node, Now: func() time.Time { return now.Add(tc.offset) }, Logger: slog.New(slog.NewJSONHandler(&log, nil))})
		_, err := b.Submit(t.Context(), c)
		if (err == nil) != (tc.log == "" && tc.change == nil) {
			t.Errorf("%s: %v", name, err)
		}
		got := log.String()
		if tc.log == "" && got != "" || !strings.Contains(got, tc.log) || got != "" && !strings.Contains(got, c.GetCommandId()) {
			t.Errorf("%s: logged %q", name, got)
		}
		for _, private := range []string{"latest.log", "sha256", "AAAA"} {
			if strings.Contains(got, private) {
				t.Errorf("%s: the log holds %q", name, private)
			}
		}
	}
}

// Links have a queue of their own: neither do they take the slots of power
// commands, nor do the links of one server hold back those of another.
//
// Task: TASK-0615 AC-01 (S-09)
func TestTASK0615LinkTokenDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node, release := ids.New(ids.Node), make(chan struct{})
		links := &linkStore{block: release}
		var got []*daemonv1.CommandResult
		answers := make(chan *daemonv1.CommandResult, 64)
		d := &dispatcher{ctx: t.Context(), backend: WithLinkTokens(testBackend{}, &LinkTokens{Store: links, NodeID: node}), send: func(r *daemonv1.ConnectRequest) { answers <- r.GetCommandResult() }}
		first := grantLink(node, time.Now(), nil)
		id := first.GetGrantLinkToken().GetServerId()
		same := func(g *daemonv1.GrantLinkToken) { g.ServerId = id }
		d.submit(first)
		for range linkTokenSlots - 1 {
			d.submit(grantLink(node, time.Now(), same))
		}
		synctest.Wait()
		if len(answers) != 0 || d.normal != 0 {
			t.Fatal("answers", len(answers), "counted", d.normal)
		}
		over := grantLink(node, time.Now(), same)
		d.submit(over)
		if r := <-answers; r.GetCommandId() != over.GetCommandId() || r.GetErrorCode() != "server_busy" {
			t.Fatal(r)
		}
		start := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: id, Generation: 1}}}
		d.submit(start)
		synctest.Wait()
		if len(answers) != 1 {
			t.Fatal("waiting links hold back a start of the same server")
		}
		<-answers
		close(release)
		d.wg.Wait()
		close(answers)
		for r := range answers {
			got = append(got, r)
		}
		if len(got) != linkTokenSlots || len(links.added) != linkTokenSlots || len(d.slots) != 0 {
			t.Fatal(len(got), "answers", len(links.added), "stored")
		}
	})
}

// A command that names no server never gets a queue.
//
// Task: TASK-0615 AC-03
func TestTASK0615LinkTokenWithoutServer(t *testing.T) {
	var got *daemonv1.CommandResult
	d := &dispatcher{ctx: t.Context(), backend: &refusingBackend{err: errors.New("reached")}, send: func(r *daemonv1.ConnectRequest) { got = r.GetCommandResult() }}
	d.submit(grantLink(ids.New(ids.Node), time.Now(), func(g *daemonv1.GrantLinkToken) { g.ServerId = "" }))
	d.submit(&daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_GrantLinkToken{}})
	if got.GetErrorCode() != "validation_failed" || len(d.slots) != 0 {
		t.Fatal(got)
	}
}
