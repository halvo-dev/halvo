package record

import "slices"

// Dialect names the upstream panels a route or case belongs to.
type Dialect uint8

// The two dialects; Both is their union.
const (
	Pterodactyl Dialect = 1 << iota
	Pelican
	Both = Pterodactyl | Pelican
)

// Dialects lists the single dialects.
var Dialects = []Dialect{Pterodactyl, Pelican}

// String is the short name, as in host names of the recording stack.
func (d Dialect) String() string {
	if d == Pelican {
		return "pelican"
	}
	return "pterodactyl"
}

// Dir is the fixture directory of the dialect: name and upstream version.
func (d Dialect) Dir() string {
	if d == Pelican {
		return "pelican-1.0.0"
	}
	return "pterodactyl-1.15.3"
}

// Has reports whether d contains the single dialect o.
func (d Dialect) Has(o Dialect) bool { return d&o != 0 }

// Status is how Halvo treats a route (SPEC-0016 § Route tables).
type Status uint8

// The route statuses. Routes that are not applicable need no fixture:
// Halvo answers them with a fixed error of its own.
const (
	Mapped Status = iota
	Difference
	NotApplicable
)

// Route is one row of the inventory. Path is relative to /api/client for
// C routes and to /api/application for A routes.
type Route struct {
	ID, Method, Path string
	Dialects         Dialect
	Status           Status
}

// ErrorRow is one row of SPEC-0016 § Error cases. Dialects names the
// panels that can produce it; a row no panel produces has None instead,
// with the reason.
type ErrorRow struct {
	ID, Title string
	Dialects  Dialect
	None      string
}

// ErrorRows is the closed list of error rows.
var ErrorRows = []ErrorRow{
	{ID: "E-unauthenticated", Title: "401 missing, unknown or malformed key", Dialects: Both},
	{ID: "E-forbidden", Title: "403 key or user without the permission", Dialects: Both},
	{ID: "E-wrong-key-kind", Title: "403 client key on the application API and the reverse", Dialects: Both},
	{ID: "E-ip-denied", Title: "403 key used from an address that is not allowed", Dialects: Both},
	{ID: "E-two-factor-required", Title: "400 the panel requires a second factor", Dialects: Pterodactyl,
		None: "Pelican 1.0.0 answers a key of a user without a second factor as usual (case two-factor-required)"},
	{ID: "E-not-found-object", Title: "404 unknown object", Dialects: Both},
	{ID: "E-not-found-route", Title: "404 unknown route", Dialects: Both},
	{ID: "E-method-not-allowed", Title: "405 wrong method", Dialects: Both},
	{ID: "E-validation", Title: "422 one entry per field and failed rule", Dialects: Both},
	{ID: "E-no-deployable-node", Title: "400 no node fits the deployment", Dialects: Both},
	{ID: "E-user-has-servers", Title: "400 delete a user who owns servers", Dialects: Both},
	{ID: "E-node-in-use", Title: "400 delete a node with servers", Dialects: Both},
	{ID: "E-location-in-use", Title: "400 delete a location with nodes", Dialects: Pterodactyl,
		None: "Pelican has no locations"},
	{ID: "E-egg-in-use", Title: "400 delete an egg with servers", Dialects: Pelican,
		None: "the application API of Pterodactyl cannot delete an egg"},
	{ID: "E-allocation-in-use", Title: "400 delete an assigned allocation", Dialects: Both},
	{ID: "E-allocation-limit", Title: "400 allocation limit reached", Dialects: Both},
	{ID: "E-backup-limit", Title: "400 backup limit reached", Dialects: Both},
	{ID: "E-database-limit", Title: "400 database limit reached", Dialects: Both},
	{ID: "E-subuser-exists", Title: "400 subuser cannot be added", Dialects: Both},
	{ID: "E-task-limit", Title: "400 task limit of a schedule reached", Dialects: Both},
	{ID: "E-malformed-json", Title: "request body that is not JSON", Dialects: Both},
	{ID: "E-unknown-filter", Title: "400 unknown filter", Dialects: Both},
	{ID: "E-unknown-sort", Title: "400 unknown sort", Dialects: Both},
	{ID: "E-state-suspended", Title: "409 server is suspended", Dialects: Both},
	{ID: "E-state-installing", Title: "409 server is installing", Dialects: Both},
	{ID: "E-state-transferring", Title: "409 server is being transferred", Dialects: Both},
	{ID: "E-state-restoring", Title: "409 server is restoring a backup", Dialects: Both},
	{ID: "E-state-maintenance", Title: "409 node under maintenance", Dialects: Both},
	{ID: "E-daemon-error", Title: "daemon answers with an error", Dialects: Both},
	{ID: "E-daemon-offline", Title: "daemon cannot be reached", Dialects: Both},
	{ID: "E-too-large", Title: "413 request body over the limit", Dialects: Both},
	{ID: "E-rate-limited", Title: "429 with Retry-After", Dialects: Both},
	{ID: "E-unavailable", Title: "503 panel in maintenance mode", Dialects: Both},
	{ID: "E-internal", Title: "500 unexpected error", Dialects: Both},
	{ID: "E-not-implemented", Title: "501 route is not available",
		None: "both panels implement every route they register; Halvo answers its not applicable routes itself"},
	{ID: "E-wait-exceeded", Title: "504 the wait for a database job ran out",
		None: "both panels create databases inside the request; only Halvo waits for a job"},
}

// RouteByID finds a route of the inventory.
func RouteByID(id string) (Route, bool) {
	i := slices.IndexFunc(Routes, func(r Route) bool { return r.ID == id })
	if i < 0 {
		return Route{}, false
	}
	return Routes[i], true
}
