package bridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

const (
	// TicketLife is how long a ticket opens a connection, and how long the
	// connection then lasts without a new one.
	TicketLife = 10 * time.Minute
	// MaxTickets is how many unused tickets a key has per server; a new one
	// takes the place of the oldest.
	MaxTickets = 20

	ticketBytes = 32
)

// Ticket is what a stored ticket stands for. Its secret is not in it.
type Ticket struct {
	KeyID     string
	UserID    string
	ServerID  string
	ExpiresAt time.Time
}

// Hash is the SHA-256 of a ticket, the only form in which it is stored.
type Hash [sha256.Size]byte

// Tickets stores the tickets.
type Tickets interface {
	// Issue stores a ticket. It deletes the expired ones and the oldest of the
	// key for the server beyond MaxTickets.
	Issue(ctx context.Context, hash Hash, t Ticket, now time.Time) error
	// Use returns a ticket that is not expired and deletes it in the same
	// statement, so that it opens one connection. ok is false without one.
	Use(ctx context.Context, hash Hash, now time.Time) (t Ticket, ok bool, err error)
}

// Issue returns the credentials of C19 for a key that may read the console of
// a server. The caller has checked that.
func (b *Bridge) Issue(ctx context.Context, key auth.APIKey, serverID string) (compat.WebsocketCredentials, error) {
	open, err := b.Settings.Open(ctx)
	if err != nil {
		return compat.WebsocketCredentials{}, err
	}
	if !open {
		return compat.WebsocketCredentials{}, problem.New(apierrors.Forbidden, "")
	}
	if b.Maintenance() {
		return compat.WebsocketCredentials{}, core.Updating()
	}
	socket, err := b.address(ctx, serverID)
	if err != nil {
		return compat.WebsocketCredentials{}, err
	}
	var raw [ticketBytes]byte
	_, _ = rand.Read(raw[:]) // crypto/rand.Read never returns an error
	ticket := secret.New(base64.RawURLEncoding.EncodeToString(raw[:]))
	now := b.Clock.Now()
	if err := b.Tickets.Issue(ctx, hashOf(ticket), Ticket{KeyID: key.ID, UserID: key.User.ID, ServerID: serverID, ExpiresAt: now.Add(TicketLife)}, now); err != nil {
		return compat.WebsocketCredentials{}, err
	}
	return compat.WebsocketCredentials{Token: compat.NewSecret(ticket.Reveal()), Socket: socket}, nil
}

// address is the URL of the bridge of a server.
func (b *Bridge) address(ctx context.Context, serverID string) (string, error) {
	origin, err := b.origin(ctx)
	if err != nil {
		return "", err
	}
	uuid, err := identity.UUID(serverID)
	if err != nil {
		return "", err
	}
	return "ws" + strings.TrimPrefix(origin, "http") + Path + uuid, nil
}

func hashOf(ticket secret.Secret) Hash { return sha256.Sum256([]byte(ticket.Reveal())) }

// errTicket refuses a ticket that opens nothing.
var errTicket = errors.New("compat: the ticket opens no console")

// redeem uses up a ticket and returns the key behind it, with the time at which
// the ticket ends. It is errTicket for one that is unknown, used, expired or of
// another server, and for a key that would refuse a request from this client
// now: one that is gone or expired, that does not allow the address or whose
// owner is suspended (D7, D10).
func (b *Bridge) redeem(ctx context.Context, ticket secret.Secret, serverID string, client auth.Client) (auth.APIKey, time.Time, error) {
	if ticket.Len() != base64.RawURLEncoding.EncodedLen(ticketBytes) {
		return auth.APIKey{}, time.Time{}, errTicket
	}
	stored, ok, err := b.Tickets.Use(ctx, hashOf(ticket), b.Clock.Now())
	if err != nil {
		return auth.APIKey{}, time.Time{}, err
	}
	if !ok || stored.ServerID != serverID {
		return auth.APIKey{}, time.Time{}, errTicket
	}
	key, err := b.Keys.AdmitCompatKey(ctx, stored.KeyID, stored.UserID, auth.KeyRequest{Client: client, Class: permissions.ClassClient})
	if err != nil && problem.CodeOf(err) != apierrors.Internal {
		err = errTicket
	}
	return key, stored.ExpiresAt, err
}
