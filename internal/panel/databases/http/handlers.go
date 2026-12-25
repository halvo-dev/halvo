// Package http implements the SPEC-0007 databases REST contract: client and
// admin game databases, database hosts and orphans (TASK-0063). Every route
// authorizes before it reads a body; no response but getDatabasePassword
// carries a database password (S-13, D20, D40).
package http

import (
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Handlers adapts validated HTTP requests to the databases service.
type Handlers struct {
	logger *slog.Logger
	svc    *databases.Service
}

// New returns the handler group; WithService binds its domain service.
// Without one every route answers 501 (a composition without databases).
func New(logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{logger: logger}
}

// WithService binds the service at startup.
func (h *Handlers) WithService(s *databases.Service) *Handlers { h.svc = s; return h }

func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	problem.Write(w, r, h.logger, err)
	return true
}

func (h *Handlers) ready(w http.ResponseWriter, r *http.Request) bool {
	if h.svc == nil {
		h.fail(w, r, problem.New(apierrors.NotImplemented, "Databases are not available."))
		return false
	}
	return true
}

// server authorizes a server-bound route (client or admin) before the body.
func (h *Handlers) server(w http.ResponseWriter, r *http.Request, server string, p permissions.Permission, admin bool) bool {
	return h.ready(w, r) && !h.fail(w, r, h.svc.Check(r.Context(), authz.SubjectFrom(r.Context()), server, p, admin))
}

// hosts authorizes the host and orphan administration routes.
func (h *Handlers) hosts(w http.ResponseWriter, r *http.Request) bool {
	return h.ready(w, r) && !h.fail(w, r, h.svc.CheckHosts(r.Context(), authz.SubjectFrom(r.Context())))
}

// hostsRead authorizes the host and orphan reads (admin.database_hosts.read).
func (h *Handlers) hostsRead(w http.ResponseWriter, r *http.Request) bool {
	return h.ready(w, r) && !h.fail(w, r, h.svc.CheckHostsRead(r.Context(), authz.SubjectFrom(r.Context())))
}

func (h *Handlers) validID(w http.ResponseWriter, r *http.Request, p ids.Prefix, id string) bool {
	if ids.Valid(p, id) {
		return true
	}
	h.fail(w, r, problem.New(apierrors.NotFound, ""))
	return false
}

func (h *Handlers) body(w http.ResponseWriter, r *http.Request) (jsonbody.Object, bool) {
	v, err := jsonbody.Read(r)
	return v, !h.fail(w, r, err)
}

// --- Client routes ---------------------------------------------------------

// ListDatabases lists the server's databases (no passwords).
func (h *Handlers) ListDatabases(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	h.list(w, r, server, false)
}

// GetDatabase reads one database in the server's list-entry shape.
func (h *Handlers) GetDatabase(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.DatabaseID) {
	if !h.ready(w, r) || !h.validID(w, r, ids.Database, id) {
		return
	}
	d, err := h.svc.GetDatabase(r.Context(), authz.SubjectFrom(r.Context()), server, id, false)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, databaseJSON(d))
	}
}

// CreateDatabase reserves a database and queues its creation (202).
func (h *Handlers) CreateDatabase(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	h.create(w, r, server, false)
}

// RotateDatabasePassword queues a rotation; the answer never has a password.
func (h *Handlers) RotateDatabasePassword(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.DatabaseID) {
	h.change(w, r, server, id, "rotate", false)
}

// GetDatabasePassword is the only response with a database password (D40).
func (h *Handlers) GetDatabasePassword(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.DatabaseID) {
	if !h.server(w, r, server, permissions.ServerDatabasesViewPassword, false) || !h.validID(w, r, ids.Database, id) {
		return
	}
	pw, err := h.svc.DatabasePassword(r.Context(), authz.SubjectFrom(r.Context()), server, id)
	if !h.fail(w, r, err) {
		writePassword(w, pw)
	}
}

// GetDatabaseOperation polls one operation of one database of the server.
func (h *Handlers) GetDatabaseOperation(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.DatabaseID, op openapi.DatabaseOperationID) {
	h.operation(w, r, server, id, op, false)
}

// DeleteDatabase queues the drop (202 DatabaseOperation).
func (h *Handlers) DeleteDatabase(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.DatabaseID) {
	h.change(w, r, server, id, "delete", false)
}

// --- Admin server databases --------------------------------------------------

// ListAdminDatabases lists any server's databases.
func (h *Handlers) ListAdminDatabases(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	h.list(w, r, server, true)
}

// CreateAdminDatabase creates on a named eligible host, without the client rate.
func (h *Handlers) CreateAdminDatabase(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	h.create(w, r, server, true)
}

// DeleteAdminDatabase queues the drop of any server's database.
func (h *Handlers) DeleteAdminDatabase(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.DatabaseID) {
	h.change(w, r, server, id, "delete", true)
}

// RotateAdminDatabasePassword queues a rotation of any server's database.
func (h *Handlers) RotateAdminDatabasePassword(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.DatabaseID) {
	h.change(w, r, server, id, "rotate", true)
}

// GetAdminDatabaseOperation polls an operation through the admin route.
func (h *Handlers) GetAdminDatabaseOperation(w http.ResponseWriter, r *http.Request, server openapi.ServerID, id openapi.DatabaseID, op openapi.DatabaseOperationID) {
	h.operation(w, r, server, id, op, true)
}

func (h *Handlers) list(w http.ResponseWriter, r *http.Request, server string, admin bool) {
	if !h.ready(w, r) {
		return
	}
	list, err := h.svc.ListDatabases(r.Context(), authz.SubjectFrom(r.Context()), server, admin)
	if h.fail(w, r, err) {
		return
	}
	out := openapi.DatabaseList{Data: make([]openapi.Database, 0, len(list))}
	for _, d := range list {
		out.Data = append(out.Data, databaseJSON(d))
	}
	jsonbody.Write(w, http.StatusOK, out)
}

var remotePattern = regexp.MustCompile(`^(%|[0-9a-fA-F:.]+(/[0-9.]+)?)$`)

func (h *Handlers) create(w http.ResponseWriter, r *http.Request, server string, admin bool) {
	if !h.server(w, r, server, permissions.ServerDatabasesCreate, admin) {
		return
	}
	obj, ok := h.body(w, r)
	if !ok {
		return
	}
	in, err := parseCreate(obj, admin)
	if h.fail(w, r, err) {
		return
	}
	d, err := h.svc.CreateDatabase(r.Context(), authz.SubjectFrom(r.Context()), server, in, admin)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusAccepted, databaseJSON(d))
	}
}

// parseCreate reads DatabaseCreate (client) or AdminDatabaseCreate strictly.
func parseCreate(obj jsonbody.Object, admin bool) (databases.CreateInput, error) {
	var in databases.CreateInput
	var f jsonbody.Fields
	f.Only("", obj, "host_id", "name", "remote", "max_connections")
	if v, present := obj["host_id"]; present && (admin || v != nil) {
		if id, ok := f.String("", obj, "host_id", true); ok {
			if !ids.Valid(ids.DatabaseHost, id) {
				f.Add("/host_id", apierrors.ValidationFailed)
			}
			in.HostID = id
		}
	} else if admin {
		f.Add("/host_id", apierrors.ValidationFailed)
	}
	if name, ok := f.String("", obj, "name", true); ok {
		in.Name = name
	}
	if _, present := obj["remote"]; present {
		if remote, ok := f.String("", obj, "remote", true); ok {
			if len(remote) < 1 || len(remote) > 255 || !remotePattern.MatchString(remote) {
				f.Add("/remote", apierrors.ValidationFailed)
			}
			in.Remote = remote
		}
	}
	if _, present := obj["max_connections"]; present {
		n, _ := f.Int("", obj, "max_connections", 0, 1000)
		in.MaxConnections = int(n)
	}
	return in, f.Err()
}

func (h *Handlers) change(w http.ResponseWriter, r *http.Request, server, id, kind string, admin bool) {
	p := permissions.ServerDatabasesUpdate
	if kind == "delete" {
		p = permissions.ServerDatabasesDelete
	}
	if !h.server(w, r, server, p, admin) || !h.validID(w, r, ids.Database, id) {
		return
	}
	o, err := h.svc.ChangeDatabase(r.Context(), authz.SubjectFrom(r.Context()), server, id, kind, admin)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusAccepted, operationJSON(o))
	}
}

func (h *Handlers) operation(w http.ResponseWriter, r *http.Request, server, id, op string, admin bool) {
	if !h.server(w, r, server, permissions.ServerDatabasesRead, admin) || !h.validID(w, r, ids.Database, id) || !h.validID(w, r, ids.DatabaseOperation, op) {
		return
	}
	o, err := h.svc.GetOperation(r.Context(), authz.SubjectFrom(r.Context()), server, id, op, admin)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, operationJSON(o))
	}
}

// --- Orphans -----------------------------------------------------------------

// ListOrphanedDatabases pages through databases whose server is gone.
func (h *Handlers) ListOrphanedDatabases(w http.ResponseWriter, r *http.Request, params openapi.ListOrphanedDatabasesParams) {
	if !h.hostsRead(w, r) {
		return
	}
	host := ""
	if params.HostId != nil {
		if !ids.Valid(ids.DatabaseHost, *params.HostId) {
			h.fail(w, r, problem.Validation(problem.Field("/host_id", apierrors.ValidationFailed)))
			return
		}
		host = *params.HostId
	}
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Database)
	if h.fail(w, r, err) {
		return
	}
	list, more, err := h.svc.ListOrphans(r.Context(), authz.SubjectFrom(r.Context()), host, after, limit)
	if h.fail(w, r, err) {
		return
	}
	out := openapi.OrphanedDatabaseList{Data: make([]openapi.OrphanedDatabase, 0, len(list))}
	for _, o := range list {
		out.Data = append(out.Data, openapi.OrphanedDatabase{Id: o.ID, HostId: o.HostID, HostName: o.HostName, Schema: o.Schema, Username: o.Username,
			FormerServerId: o.FormerServerID, FormerServerName: o.FormerServerName, OrphanedAt: o.OrphanedAt.UTC(), CleanupAttempts: o.CleanupAttempts,
			LastCleanupAt: utc(o.LastCleanupAt), LastErrorType: o.LastErrorType, CurrentOperationId: o.CurrentOperationID})
	}
	if more && len(list) > 0 {
		out.NextCursor = page.Cursor(list[len(list)-1].ID)
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// CleanupOrphanedDatabase retries the pinned cleanup now (202).
func (h *Handlers) CleanupOrphanedDatabase(w http.ResponseWriter, r *http.Request, id openapi.DatabaseID) {
	if !h.hosts(w, r) || !h.validID(w, r, ids.Database, id) {
		return
	}
	o, err := h.svc.RetryOrphan(r.Context(), authz.SubjectFrom(r.Context()), id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusAccepted, operationJSON(o))
	}
}

// ForgetOrphanedDatabase removes the panel row and its cleanup access; the
// schema and user stay on the host. The service records admin:database.forget
// in the forget's transaction (D30, D54; SPEC-0008 D5).
func (h *Handlers) ForgetOrphanedDatabase(w http.ResponseWriter, r *http.Request, id openapi.DatabaseID) {
	if !h.hosts(w, r) || !h.validID(w, r, ids.Database, id) {
		return
	}
	sub := authz.SubjectFrom(r.Context())
	if _, err := h.svc.ForgetOrphan(r.Context(), sub, id); h.fail(w, r, err) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Database hosts ------------------------------------------------------------

// ListDatabaseHostDatabases pages through the host's visible databases.
func (h *Handlers) ListDatabaseHostDatabases(w http.ResponseWriter, r *http.Request, host openapi.DatabaseHostID, params openapi.ListDatabaseHostDatabasesParams) {
	if !h.hostsRead(w, r) || !h.validID(w, r, ids.DatabaseHost, host) {
		return
	}
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Database)
	if h.fail(w, r, err) {
		return
	}
	list, more, err := h.svc.ListHostDatabases(r.Context(), authz.SubjectFrom(r.Context()), host, after, limit)
	if h.fail(w, r, err) {
		return
	}
	out := openapi.HostedDatabaseList{Data: make([]openapi.HostedDatabase, 0, len(list))}
	for _, d := range list {
		out.Data = append(out.Data, openapi.HostedDatabase{Database: databaseJSON(d), ServerId: d.ServerID})
	}
	if more {
		out.NextCursor = page.Cursor(list[len(list)-1].ID)
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// ListDatabaseHosts pages through the hosts (no passwords).
func (h *Handlers) ListDatabaseHosts(w http.ResponseWriter, r *http.Request, params openapi.ListDatabaseHostsParams) {
	if !h.hostsRead(w, r) {
		return
	}
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.DatabaseHost)
	if h.fail(w, r, err) {
		return
	}
	n := min(limit+1, page.MaxLimit)
	list, err := h.svc.ListHosts(r.Context(), authz.SubjectFrom(r.Context()), after, n)
	if h.fail(w, r, err) {
		return
	}
	more := len(list) > limit
	if more {
		list = list[:limit]
	} else if n == limit && len(list) == limit {
		// limit 100: one look-ahead row beyond the service bound.
		next, err := h.svc.ListHosts(r.Context(), authz.SubjectFrom(r.Context()), list[len(list)-1].ID, 1)
		if h.fail(w, r, err) {
			return
		}
		more = len(next) > 0
	}
	out := openapi.DatabaseHostList{Data: make([]openapi.DatabaseHost, 0, len(list))}
	for _, x := range list {
		out.Data = append(out.Data, hostJSON(x))
	}
	if more && len(list) > 0 {
		out.NextCursor = page.Cursor(list[len(list)-1].ID)
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// CreateDatabaseHost tests the connection and saves the host (201).
func (h *Handlers) CreateDatabaseHost(w http.ResponseWriter, r *http.Request) {
	if !h.hosts(w, r) {
		return
	}
	obj, ok := h.body(w, r)
	if !ok {
		return
	}
	in, err := parseHost(obj, databases.HostInput{}, true)
	if h.fail(w, r, err) {
		return
	}
	saved, err := h.svc.SaveHost(r.Context(), authz.SubjectFrom(r.Context()), "", in)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusCreated, hostJSON(saved))
	}
}

// GetDatabaseHost returns one host (no password).
func (h *Handlers) GetDatabaseHost(w http.ResponseWriter, r *http.Request, id openapi.DatabaseHostID) {
	if !h.hostsRead(w, r) || !h.validID(w, r, ids.DatabaseHost, id) {
		return
	}
	x, err := h.svc.GetHost(r.Context(), authz.SubjectFrom(r.Context()), id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, hostJSON(x))
	}
}

// UpdateDatabaseHost applies a partial update, tests and saves (D43, D70).
func (h *Handlers) UpdateDatabaseHost(w http.ResponseWriter, r *http.Request, id openapi.DatabaseHostID) {
	if !h.hosts(w, r) || !h.validID(w, r, ids.DatabaseHost, id) {
		return
	}
	obj, ok := h.body(w, r)
	if !ok {
		return
	}
	// Reject malformed bodies before any host is read or contacted.
	if _, err := parseHost(obj, databases.HostInput{}, false); h.fail(w, r, err) {
		return
	}
	saved, err := h.svc.PatchHost(r.Context(), authz.SubjectFrom(r.Context()), id, func(current databases.HostInput) (databases.HostInput, error) {
		return parseHost(obj, current, false)
	})
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, hostJSON(saved))
	}
}

// DeleteDatabaseHost removes a host without databases or orphans.
func (h *Handlers) DeleteDatabaseHost(w http.ResponseWriter, r *http.Request, id openapi.DatabaseHostID) {
	if !h.hosts(w, r) || !h.validID(w, r, ids.DatabaseHost, id) {
		return
	}
	if !h.fail(w, r, h.svc.DeleteHost(r.Context(), authz.SubjectFrom(r.Context()), id)) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// TestDatabaseHost probes a saved host. A refused probe is a 200 result with
// the catalog problem type, never a credential, detail or SQL text.
func (h *Handlers) TestDatabaseHost(w http.ResponseWriter, r *http.Request, id openapi.DatabaseHostID) {
	if !h.hosts(w, r) || !h.validID(w, r, ids.DatabaseHost, id) {
		return
	}
	f, err := h.svc.TestHost(r.Context(), authz.SubjectFrom(r.Context()), id)
	switch code := problem.CodeOf(err); {
	case err == nil:
		engine := openapi.DatabaseHostTestResultEngine(f.Engine)
		escape := openapi.DatabaseHostTestResultGrantEscape(f.GrantEscape)
		version := f.Version
		jsonbody.Write(w, http.StatusOK, openapi.DatabaseHostTestResult{Ok: true, Engine: &engine, Version: &version, GrantEscape: &escape})
	case code == apierrors.DatabaseHostUnreachable || code == apierrors.DatabaseHostUnsupported || code == apierrors.DatabaseHostChanged:
		d, _ := apierrors.Describe(code)
		urn := d.Type
		jsonbody.Write(w, http.StatusOK, openapi.DatabaseHostTestResult{Ok: false, ErrorType: &urn})
	default:
		h.fail(w, r, err)
	}
}

// parseHost reads DatabaseHostCreate (create) or applies DatabaseHostUpdate
// to base (update: every absent member keeps its value). Lengths, grammar,
// TLS/CA and container-access rules are the service's (one validator).
func parseHost(obj jsonbody.Object, base databases.HostInput, create bool) (databases.HostInput, error) {
	in := base
	var f jsonbody.Fields
	f.Only("", obj, "name", "host", "port", "display_address", "admin_user", "max_databases", "tls_mode",
		"allow_private_network", "node_ids", "container_access", "admin_password", "ca_pem")
	str := func(name string, required bool, set func(string)) {
		if _, present := obj[name]; present || required {
			if v, ok := f.String("", obj, name, true); ok {
				set(v)
			}
		}
	}
	str("name", create, func(v string) { in.Name = v })
	str("host", create, func(v string) { in.Host = v })
	str("display_address", false, func(v string) { in.DisplayAddress = v })
	str("admin_user", create, func(v string) { in.AdminUser = v })
	str("admin_password", create, func(v string) {
		if v == "" || len(v) > 4096 {
			f.Add("/admin_password", apierrors.ValidationFailed)
		}
		in.Password = secret.New(v)
	})
	str("tls_mode", false, func(v string) {
		switch openapi.DatabaseTLSMode(v) {
		case openapi.VerifyIdentity, openapi.VerifyCa, openapi.Required, openapi.Disabled:
			in.TLSMode = v
		default:
			f.Add("/tls_mode", apierrors.ValidationFailed)
		}
	})
	if _, present := obj["port"]; present || create {
		if n, ok := f.Int("", obj, "port", 1, 65535); ok && n >= 1 && n <= math.MaxUint16 {
			in.Port = uint16(n)
		}
	}
	if v, present := obj["max_databases"]; present {
		if v == nil {
			in.MaxDatabases = nil
		} else if n, ok := f.Int("", obj, "max_databases", 0, math.MaxInt32); ok && n >= 0 && n <= math.MaxInt32 {
			m := int32(n)
			in.MaxDatabases = &m
		}
	}
	if v, present := obj["ca_pem"]; present {
		if v == nil {
			in.CAPEM = nil
		} else if pem, ok := f.String("", obj, "ca_pem", true); ok {
			if pem == "" || len(pem) > 65536 {
				f.Add("/ca_pem", apierrors.ValidationFailed)
			}
			in.CAPEM = &pem
		}
	}
	if v, present := obj["allow_private_network"]; present {
		b, ok := v.(bool)
		if !ok {
			f.Add("/allow_private_network", apierrors.ValidationFailed)
		}
		in.AllowPrivate = b
	}
	if v, present := obj["node_ids"]; present {
		list, ok := v.([]any)
		if !ok || len(list) > 1000 {
			f.Add("/node_ids", apierrors.ValidationFailed)
		}
		nodes := make([]string, 0, len(list))
		seen := map[string]bool{}
		for i, item := range list {
			id, ok := item.(string)
			if !ok || !ids.Valid(ids.Node, id) || seen[id] {
				f.Add("/node_ids/"+strconv.Itoa(i), apierrors.ValidationFailed)
				continue
			}
			seen[id] = true
			nodes = append(nodes, id)
		}
		in.NodeIDs = nodes
	}
	if v, present := obj["container_access"]; present {
		list, ok := v.([]any)
		if !ok || len(list) > 16 {
			f.Add("/container_access", apierrors.ValidationFailed)
		}
		access := make([]openapi.DatabaseContainerAccess, 0, len(list))
		for i, item := range list {
			prefix := "/container_access/" + strconv.Itoa(i)
			entry, ok := item.(jsonbody.Object)
			if !ok {
				f.Add(prefix, apierrors.ValidationFailed)
				continue
			}
			f.Only(prefix, entry, "node_id", "address", "port")
			var e openapi.DatabaseContainerAccess
			if node, ok := f.String(prefix, entry, "node_id", true); ok {
				if !ids.Valid(ids.Node, node) {
					f.Add(prefix+"/node_id", apierrors.ValidationFailed)
				}
				e.NodeId = node
			}
			if address, ok := f.String(prefix, entry, "address", true); ok {
				if address == "" || len(address) > 45 {
					f.Add(prefix+"/address", apierrors.ValidationFailed)
				}
				e.Address = address
			}
			if port, ok := f.Int(prefix, entry, "port", 1, 65535); ok {
				e.Port = port
			}
			access = append(access, e)
		}
		in.ContainerAccess = access
	}
	return in, f.Err()
}

// --- Wire models ---------------------------------------------------------------

func databaseJSON(d databases.Database) openapi.Database {
	return openapi.Database{Id: d.ID, HostId: d.HostID, HostName: d.HostName, HostAddress: d.HostAddress, Port: d.Port, Schema: d.Schema,
		Username: d.Username, Remote: d.Remote, MaxConnections: int64(d.MaxConnections), State: openapi.DatabaseState(d.State),
		ErrorType: d.ErrorType, CurrentOperationId: d.CurrentOperationID, CreatedAt: d.CreatedAt.UTC()}
}

func operationJSON(o databases.Operation) openapi.DatabaseOperation {
	return openapi.DatabaseOperation{Id: o.ID, DatabaseId: o.DatabaseID, Kind: openapi.DatabaseOperationKind(o.Kind),
		State: openapi.DatabaseOperationState(o.State), Phase: openapi.DatabaseOperationPhase(o.Phase), Attempt: int64(o.Attempt),
		ErrorType: o.ErrorType, NextAttemptAt: utc(o.NextAttemptAt), CreatedAt: o.CreatedAt.UTC(), FinishedAt: utc(o.FinishedAt)}
}

func hostJSON(x databases.Host) openapi.DatabaseHost {
	nodes := x.NodeIDs
	if nodes == nil {
		nodes = []string{}
	}
	access := x.ContainerAccess
	if access == nil {
		access = []openapi.DatabaseContainerAccess{}
	}
	var maxDatabases *int64
	if x.MaxDatabases != nil {
		m := int64(*x.MaxDatabases)
		maxDatabases = &m
	}
	escape := openapi.DatabaseHostGrantEscape(x.GrantEscape)
	return openapi.DatabaseHost{Id: x.ID, Name: x.Name, Host: x.Host, Port: int64(x.Port), DisplayAddress: x.DisplayAddress, AdminUser: x.AdminUser,
		HasPassword: x.HasPassword, Engine: openapi.DatabaseHostEngine(x.Engine), Version: x.Version, GrantEscape: &escape, MaxDatabases: maxDatabases,
		DatabaseCount: x.DatabaseCount, TlsMode: openapi.DatabaseTLSMode(x.TLSMode), AllowPrivateNetwork: x.AllowPrivate, NodeIds: nodes,
		ContainerAccess: access, CreatedAt: x.CreatedAt.UTC()}
}

func utc(t *openapi.NullableDateTime) *openapi.NullableDateTime {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

// writePassword encodes the one password response without keeping a copy
// in a loggable value; the body is no-store like every API response.
func writePassword(w http.ResponseWriter, pw secret.Secret) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(openapi.DatabasePassword{Password: pw.Reveal()})
}
