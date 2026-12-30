package core

import (
	"context"
	"io"
	"net/http"
	"net/url"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Call is one request that passed every check of this package.
type Call struct {
	Route   *compat.Route
	Dialect compat.Dialect
	// Key is the key of the request and Subject its grants: the scopes of the
	// key within what its user holds now.
	Key     auth.APIKey
	Subject authz.Subject
	// Params are the parameters of the path, decoded and not yet looked up.
	Params map[string]string
	// Server is the server of a client route that names one; the subject may
	// see it.
	Server *servers.Server
	// Query are the parameters behind the path.
	Query Query
	// RawBody is the body of a route that takes a file. Reading beyond its
	// limit, or without a place for a large one, is an error that the API
	// answers. A handler checks the permissions before it reads.
	RawBody io.Reader
	// RawLength is the size of RawBody, or -1 if the client did not say.
	RawLength int64

	body      input  // see Decode
	sent      int    // the status of an answer whose first part is out
	path      string // of the request, escaped
	publicURL func(ctx context.Context) (*url.URL, error)
	authz     *authz.Authorizer
	// loaded is what Count added up, and maxAnswer the limit of the answer.
	loaded, maxAnswer int
	// optional says that a relationship is loading which the answer to a write
	// can do without, and bare that there was no room for one: see Relate.
	optional, bare bool
	// place is the one of a large answer.
	place place
}

// Reply is the answer of a handler. Body has the type that the contract names
// for the route, or is nil without one.
type Reply struct {
	Body any
	// Raw is the body of a route that answers no JSON.
	Raw *Raw
	// List is a list without pages that is written as it is read, instead of a
	// Body.
	List *List
}

// Raw is a body that is passed through.
type Raw struct {
	MediaType string
	// Length is the exact size of Body, which the client needs to tell a whole
	// answer from one that broke off.
	Length int64
	// Body is passed on as it is read. The API closes it if it can be closed.
	Body io.Reader
}

// List is the content of a list whose size the panel does not want to hold.
type List struct {
	// Each gives write the items one by one, of the type that the list of the
	// route has, and returns the first error, also the one of write. An error
	// ends the answer: it is a normal one while little is written, and later
	// the connection breaks off.
	Each func(write func(item any) error) error
	// From is closed when the answer ends, if there is one.
	From io.Closer
}

// HandlerFunc answers one route.
type HandlerFunc func(ctx context.Context, call *Call) (Reply, error)

// writes reports whether the request changes something.
func (c *Call) writes() bool { return c.Route.Method != http.MethodGet }

// template is the route of the call as the log names it.
func (c *Call) template() string {
	if c.Route == nil {
		return ""
	}
	return c.Route.Method + " " + c.Route.Path
}
