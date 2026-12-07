package auth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Local account recovery (SPEC-0009 D45, D80; AC-07, AC-19).
//
// `halvo auth recover <username>` (the CLI binding is TASK-0086's) calls
// Recover: one transaction under the user row lock (FOR UPDATE; not the
// root guard, D65) removes the user's factors and recovery codes (the
// factor services' FactorReset), bumps auth_version, deletes every session
// and open recovery ticket of the user, writes the SPEC-0003 revocation and
// a recovery_login ticket bound to the user and the new auth_version
// (256 bits, 15 min, single use), and records admin:user.recovered with
// actor system and the OS user. The ticket is printed once inside the link
// <public URL>/recover#token=<ticket> (fragment only, D80).
//
// Redeeming it (POST /api/client/auth/recover) sets a new password and
// creates the session through EstablishSession, so enforcement leads to
// mfa_setup_required; it is not a password login and works with
// auth.password_login = disabled. The per-IP limit (30 per hour) is charged
// only after the lookup found an open ticket (D80, SPEC-0008 D61).

// ErrRecoveryTicketInvalid answers an unknown, used, expired or stale
// recovery ticket; its body equals challenge_invalid's.
var ErrRecoveryTicketInvalid = problem.New(apierrors.RecoveryTicketInvalid, "The confirmation is invalid or has expired.")

// ErrNoSuchAccount answers a recovery for an unknown username.
var ErrNoSuchAccount = errors.New("auth: no such account")

// MaxOSUser bounds the OS user name of admin:user.recovered.
const MaxOSUser = 64

// Recover issues a recovery_login ticket for username (D45) and returns it;
// osUser is the OS account that ran the CLI.
func (s *Service) Recover(ctx context.Context, username, osUser string) (secret.Secret, error) {
	if s.revoker == nil {
		return secret.Secret{}, errors.New("auth: no revoker wired; refusing a recovery without revocation")
	}
	username = NormalizeIdentifier(username)
	var ticket Ticket
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		u, err := q.LockUserByUsernameForUpdate(ctx, username)
		if db.IsNoRows(err) {
			return ErrNoSuchAccount
		}
		if err != nil {
			return err
		}
		if err := s.resetFactors(ctx, tx, u.ID); err != nil {
			return err
		}
		next, err := q.BumpAuthVersion(ctx, u.ID)
		if err != nil {
			return err
		}
		if _, err := q.DeleteUserSessions(ctx, u.ID); err != nil {
			return err
		}
		if _, err := q.DeleteUserTickets(ctx, store.DeleteUserTicketsParams{UserID: &u.ID, Purpose: PurposeRecoveryLogin}); err != nil {
			return err
		}
		if ticket, err = s.IssueTicket(ctx, tx, TicketBinding{Purpose: PurposeRecoveryLogin, UserID: u.ID, AuthVersion: next}, RecoveryTicketTTL); err != nil {
			return err
		}
		if err := s.revoker.RevokeUser(ctx, tx, u.ID, next); err != nil {
			return err
		}
		props, err := activity.AdminUserRecoveredProperties{OsUser: truncate(osUser, MaxOSUser)}.Build()
		if err != nil {
			return err
		}
		return s.record(ctx, tx, activity.Event{
			Name: activity.AdminUserRecovered, Actor: activity.Actor{Kind: activity.SystemActor},
			Subjects: []activity.Subject{{Type: "user", ID: u.ID}}, Properties: props,
		})
	})
	if errors.Is(err, ErrNoSuchAccount) {
		return secret.Secret{}, err
	}
	if err != nil {
		return secret.Secret{}, fmt.Errorf("auth: recover: %w", err)
	}
	s.logger.InfoContext(ctx, "recovery ticket issued; factors removed and every session and credential of the user revoked", "username", username)
	return ticket.Token, nil
}

// RecoveryLink is the link the CLI prints: the ticket only in the fragment
// (D80).
func RecoveryLink(public *url.URL, ticket secret.Secret) secret.Secret {
	base := strings.TrimSuffix(public.String(), "/")
	return secret.New(base + "/recover#token=" + ticket.Reveal())
}

// RedeemInput is one POST /api/client/auth/recover.
type RedeemInput struct {
	Ticket      secret.Secret
	NewPassword secret.Secret
	Client      Client
	// Presented is a session token the client sent along; it is replaced.
	Presented secret.Secret
}

// RedeemRecoveryTicket consumes a recovery_login ticket, sets the new
// password (auth_version + 1, every session and open token deleted, the
// revocation written) and establishes the session (D45). It records
// auth:recovery.redeem.
func (s *Service) RedeemRecoveryTicket(ctx context.Context, in RedeemInput) (*LoginResult, error) {
	if s.revoker == nil {
		return nil, errors.New("auth: no revoker wired; refusing to set a password without revocation")
	}
	h, ok := hashTicket(in.Ticket)
	if !ok {
		return nil, ErrRecoveryTicketInvalid
	}
	if err := ValidatePassword(in.NewPassword); err != nil {
		return nil, problem.Validation(problem.Field("/new_password", apierrors.ValidationFailed))
	}
	pre, err := store.New(s.pool).FindOpenTicket(ctx, store.FindOpenTicketParams{TokenSha256: h, Purpose: PurposeRecoveryLogin, Now: s.clock.Now()})
	if db.IsNoRows(err) || (err == nil && pre.UserID == nil) {
		return nil, ErrRecoveryTicketInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("auth: find ticket: %w", err)
	}
	if err := limit(ctx, limitKey{s.recoveryIP, ipSubject(in.Client.IP)}); err != nil {
		return nil, err
	}
	hash, err := s.hashPassword(ctx, in.NewPassword)
	if err != nil {
		return nil, err
	}
	userID := *pre.UserID
	var res *LoginResult
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		av, err := q.LockUserForUpdate(ctx, userID)
		if db.IsNoRows(err) {
			return ErrRecoveryTicketInvalid
		}
		if err != nil {
			return err
		}
		if _, err := s.ConsumeTicket(ctx, tx, in.Ticket, TicketBinding{Purpose: PurposeRecoveryLogin, UserID: userID, AuthVersion: av}); err != nil {
			if errors.Is(err, ErrChallengeInvalid) {
				return ErrRecoveryTicketInvalid
			}
			return err
		}
		now := s.clock.Now()
		next, err := q.SetPassword(ctx, store.SetPasswordParams{PasswordHash: &hash, Now: &now, ID: userID, AuthVersion: av})
		if err != nil {
			return err
		}
		if _, err := q.DeleteUserSessions(ctx, userID); err != nil {
			return err
		}
		if _, err := q.DeleteOpenTokens(ctx, userID); err != nil {
			return err
		}
		if err := s.revoker.RevokeUser(ctx, tx, userID, next); err != nil {
			return err
		}
		u, err := q.GetUserState(ctx, userID)
		if err != nil {
			return err
		}
		res, err = s.EstablishSession(ctx, tx, EstablishInput{
			User: User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin}, Method: MethodRecovery,
			Satisfied: FactorSet{SatisfiedPassword}, Client: in.Client, AuthVersion: next, Replace: in.Presented,
		})
		if err != nil {
			return err
		}
		return s.record(ctx, tx, userEvent(activity.AuthRecoveryRedeem, userID, in.Client, noProps()))
	})
	if errors.Is(err, ErrRecoveryTicketInvalid) {
		return nil, ErrRecoveryTicketInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("auth: redeem recovery ticket: %w", err)
	}
	s.logger.InfoContext(ctx, "recovery ticket redeemed; password set", "user_id", userID, "state", res.Session.State)
	return res, nil
}
