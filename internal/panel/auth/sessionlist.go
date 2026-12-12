package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The sessions overview and session revocation (SPEC-0009 D11, D41, D72;
// S-03, T-D02).
//
// Deleting a session and revoke-others run in one transaction under the
// user row lock (FOR UPDATE): the sessions go, auth_version is bumped, the
// SPEC-0003 RevokeUser entry is written (revocation log head last) and the
// acting session is re-stamped to the new version on a rotated ID with its
// sudo ticket (rotateSession, keepSudo, D62). Every data-path token of the
// user carries the old av and dies at its next check — also those of the
// acting session, whose SPA issues new ones (D72). Every other session of
// the user has the old version, can never authenticate again and is
// deleted in the same transaction.

// HookSessionsRevoked: a session revocation wrote everything (sessions,
// auth_version, rotation, revocation log), before its event and commit.
const HookSessionsRevoked = "auth.sessions.revoked"

// ErrSessionNotFound answers an unknown session ID.
var ErrSessionNotFound = problem.New(apierrors.NotFound, "")

// ErrCurrentSession answers a deletion of the acting session: that is
// logout's job.
var ErrCurrentSession = problem.New(apierrors.Conflict, "Use logout to end the current session.")

// SessionInfo is one row of the sessions overview.
type SessionInfo struct {
	PublicID   string
	State      string
	Method     string
	Remember   bool
	CreatedAt  time.Time
	LastSeenAt time.Time
	IP         string
	// UserAgent is the stored user agent (the account export, TASK-0148
	// FT-P1); "" once the retention pruned it (FT-P2).
	UserAgent   string
	DeviceLabel string
	Current     bool
}

// ListSessions returns one keyset page (public IDs after after, at most
// limit) of the live sessions of sess's user.
func (s *Service) ListSessions(ctx context.Context, sess Session, after string, limit int) ([]SessionInfo, error) {
	return s.listSessions(ctx, sess.User.ID, sess.ID, after, limit)
}

func (s *Service) listSessions(ctx context.Context, userID string, currentSessionID int64, after string, limit int) ([]SessionInfo, error) {
	var out []SessionInfo
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		// Sessions written by an earlier release get their public ID here
		// (00070, expand only).
		legacy, err := q.SessionsWithoutPublicID(ctx, userID)
		if err != nil {
			return err
		}
		for _, id := range legacy {
			if err := q.SetSessionPublicID(ctx, store.SetSessionPublicIDParams{PublicID: new(ids.New(ids.Session)), ID: id}); err != nil {
				return err
			}
		}
		rows, err := q.ListUserSessions(ctx, store.ListUserSessionsParams{
			UserID: userID, Now: s.clock.Now(), After: after, Max: int32(limit), //nolint:gosec // limit ≤ 100
		})
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, SessionInfo{
				PublicID: r.PublicID, State: r.State, Method: r.AuthMethod, Remember: r.Remember,
				CreatedAt: r.CreatedAt, LastSeenAt: r.LastSeenAt, IP: r.Ip, UserAgent: r.UserAgent, DeviceLabel: DeviceLabel(r.UserAgent),
				Current: r.ID == currentSessionID,
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("auth: list sessions: %w", err)
	}
	return out, nil
}

// RevokeSession deletes the session publicID of sess's user (DELETE
// /api/client/account/sessions/{session_id}, sudo) and returns the acting
// session on its rotated ID.
func (s *Service) RevokeSession(ctx context.Context, sess Session, publicID string, c Client) (*LoginResult, error) {
	if !ids.Valid(ids.Session, publicID) {
		return nil, ErrSessionNotFound
	}
	res, _, err := s.revokeSessions(ctx, sess, publicID, c)
	return res, err
}

// RevokeOtherSessions deletes every other session of sess's user (POST
// /api/client/account/sessions/revoke-others, sudo) and returns the number
// of sessions it ended and the acting session on its rotated ID.
func (s *Service) RevokeOtherSessions(ctx context.Context, sess Session, c Client) (*LoginResult, int, error) {
	return s.revokeSessions(ctx, sess, "", c)
}

// revokeSessions is D41: target "" is revoke-others.
func (s *Service) revokeSessions(ctx context.Context, sess Session, target string, c Client) (*LoginResult, int, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return nil, 0, ErrUnauthorized
	}
	if s.revoker == nil {
		return nil, 0, errors.New("auth: no revoker wired; refusing a session revocation without revocation")
	}
	var res *LoginResult
	count := 0
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		av, err := q.LockUserForUpdate(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if err := s.requireSudo(ctx, tx, sess, av, s.clock.Now()); err != nil {
			return err
		}
		if target != "" {
			id, err := q.FindUserSessionByPublicID(ctx, store.FindUserSessionByPublicIDParams{UserID: sess.User.ID, PublicID: &target})
			if db.IsNoRows(err) {
				return ErrSessionNotFound
			}
			if err != nil {
				return err
			}
			if id == sess.ID {
				return ErrCurrentSession
			}
		}
		next, err := q.BumpAuthVersion(ctx, sess.User.ID)
		if err != nil {
			return err
		}
		deleted, err := q.DeleteOtherUserSessions(ctx, store.DeleteOtherUserSessionsParams{UserID: sess.User.ID, Keep: sess.ID})
		if err != nil {
			return err
		}
		if res, err = s.rotateSession(ctx, tx, sess.User.ID, sess.ID, next, true); err != nil {
			return err
		}
		if err := s.revoker.RevokeUser(ctx, tx, sess.User.ID, next); err != nil {
			return err
		}
		s.Hooks.Run(ctx, HookSessionsRevoked)
		count = len(deleted)
		if target != "" {
			count = 1
		}
		props, err := activity.AccountSessionRevokeProperties{Count: int64(count)}.Build()
		if err != nil {
			return err
		}
		ev := userEvent(activity.AccountSessionRevoke, sess.User.ID, c, props)
		if target != "" {
			ev.Subjects = append(ev.Subjects, activity.Subject{Type: "session", ID: target})
		}
		ev.Actor.IsAdmin = res.Session.User.RootAdmin
		return s.record(ctx, tx, ev)
	})
	switch {
	case errors.Is(err, ErrUnauthorized), errors.Is(err, ErrSudoRequired), errors.Is(err, ErrSessionNotFound), errors.Is(err, ErrCurrentSession):
		return nil, 0, err
	case err != nil:
		return nil, 0, fmt.Errorf("auth: revoke sessions: %w", err)
	}
	s.logger.InfoContext(ctx, "sessions revoked; every other session and credential of the user ended",
		"user_id", sess.User.ID, "auth_version", res.Session.AuthVersion, "count", count)
	return res, count, nil
}

// MaxDeviceLabel bounds the device label of the sessions overview (D11).
const MaxDeviceLabel = 128

// DeviceLabel derives a short device label from a User-Agent (D11): the
// browser and the operating system when they are recognizable, otherwise
// the User-Agent itself, at most MaxDeviceLabel bytes of valid UTF-8.
func DeviceLabel(ua string) string {
	browser := firstMatch(ua, []string{"Edg/", "Edge/", "OPR/", "Firefox/", "Chrome/", "Safari/"},
		map[string]string{"Edg/": "Edge", "Edge/": "Edge", "OPR/": "Opera", "Firefox/": "Firefox", "Chrome/": "Chrome", "Safari/": "Safari"})
	os := firstMatch(ua, []string{"Android", "iPhone", "iPad", "Windows", "Mac OS X", "Macintosh", "CrOS", "Linux"},
		map[string]string{"Mac OS X": "macOS", "Macintosh": "macOS", "CrOS": "ChromeOS", "iPhone": "iOS", "iPad": "iPadOS"})
	switch {
	case browser != "" && os != "":
		return browser + " on " + os
	case browser != "":
		return browser
	case os != "":
		return os
	}
	label := strings.TrimSpace(eventUserAgent(ua))
	if label == "" {
		return "Unknown device"
	}
	return truncate(label, MaxDeviceLabel)
}

func firstMatch(s string, keys []string, rename map[string]string) string {
	for _, k := range keys {
		if strings.Contains(s, k) {
			if r, ok := rename[k]; ok {
				return r
			}
			return k
		}
	}
	return ""
}
