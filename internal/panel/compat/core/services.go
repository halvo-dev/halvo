package core

import (
	"context"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/linktokens"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/slots"
	"github.com/halvo/halvo/internal/panel/schedules"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/panel/webhooks"
)

// Services are the native services that the handlers call with the subject of
// the key (D8). There is no database here: a compatible route never reads or
// writes another module's tables itself.
type Services struct {
	Logger *slog.Logger
	Clock  clock.Clock
	// PublicURL is the configured address of the panel, the base of every
	// link in an answer (D18).
	PublicURL func(ctx context.Context) (*url.URL, error)
	// Identity translates between the native IDs and those of the answers.
	Identity *identity.Service
	// Files calls the File API of the node of a server (D26).
	Files *datapath.Client

	Auth       *auth.Service
	Authz      *authz.Authorizer
	Settings   *settings.Service
	AdminUsers *admin.Users
	Roles      *authz.Roles
	Subusers   *authz.Subusers
	Infra      *infra.Service
	Servers    *servers.Service
	Eggs       *eggs.Service
	Databases  *databases.Service
	Backups    *backups.Service
	Schedules  *schedules.Service
	Webhooks   *webhooks.Service
	Activity   *activity.Reader
	LinkTokens *linktokens.Service

	waitsOnce sync.Once
	waits     *slots.Slots
}

const (
	// waitsPerUser is how many requests of one user wait for a job at the same
	// time, as many as talk to one node for the user (D26).
	waitsPerUser = 16
	// placeWait is how long a request waits for such a place.
	placeWait = 5 * time.Second
)

// Wait takes the place of a request that is going to wait for a job (D30):
// each of them asks the database again and again until the job has ended, and
// what a user can start does not bound how many there are. A handler calls it
// before it changes anything, and done when it has its answer.
func (s *Services) Wait(ctx context.Context, call *Call) (done func(), err error) {
	s.waitsOnce.Do(func() { s.waits = slots.New(waitsPerUser, placeWait) })
	return s.waits.Take(ctx, call.Subject.UserID)
}
