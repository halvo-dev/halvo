package databases

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Database contains no password; internal ownership flags never enter the API.
type Database struct {
	ID                     string    `json:"id"`
	ServerID               *string   `json:"-"`
	HostID                 string    `json:"host_id"`
	HostName               string    `json:"host_name"`
	HostAddress            string    `json:"host_address"`
	Port                   int64     `json:"port"`
	Schema                 string    `json:"schema"`
	Username               string    `json:"username"`
	Remote                 string    `json:"remote"`
	MaxConnections         int       `json:"max_connections"`
	State                  string    `json:"state"`
	ErrorType              *string   `json:"error_type"`
	CurrentOperationID     *string   `json:"current_operation_id"`
	CreatedAt              time.Time `json:"created_at"`
	credentialVersion      int64
	password               []byte
	connection             []byte
	userOwned, schemaOwned bool
}

// Operation is the frozen D53 public operation view plus private journal data.
type Operation struct {
	ID                       string     `json:"id"`
	DatabaseID               string     `json:"database_id"`
	Kind                     string     `json:"kind"`
	State                    string     `json:"state"`
	Phase                    string     `json:"phase"`
	Attempt                  int        `json:"attempt"`
	ErrorType                *string    `json:"error_type"`
	NextAttemptAt            *time.Time `json:"next_attempt_at"`
	CreatedAt                time.Time  `json:"created_at"`
	FinishedAt               *time.Time `json:"finished_at"`
	pending                  []byte
	credentialVersion        int64
	fingerprint              Fingerprint
	preflight, cleanup       bool
	userIntent, schemaIntent bool
	lease                    string
	connection               []byte
	passwordConfirmed        bool
}

// CreateInput is the validated effective input; empty HostID chooses a host.
type CreateInput struct {
	HostID, Name, Remote string
	MaxConnections       int
}

func (s *Service) now() time.Time {
	if s.Clock != nil {
		return s.Clock.Now().UTC()
	}
	return time.Now().UTC()
}
func busy() error { return problem.New(apierrors.DatabaseBusy, "") }
func domain(err error) error {
	if db.IsNoRows(err) {
		return missing()
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return problem.New(apierrors.Conflict, "")
	}
	return err
}

func (s *Service) checkDatabase(ctx context.Context, q db.DBTX, sub authz.Subject, server string, permission permissions.Permission, admin, lock bool) error {
	var owner string
	var suspended, deleting bool
	suffix := ""
	if lock {
		suffix = " FOR UPDATE"
	}
	a := s.authorizer(q)
	if a == nil {
		return problem.New(apierrors.Forbidden, "")
	}
	if admin {
		// Admin routes: the admin permission first (403 before 404), on
		// the server's node (SPEC-0010 D4, D27: another node is 404), no
		// suspension gate (admins manage suspended servers' databases).
		scope, err := nodescope.Scope(uncached{ctx}, a, sub, permissions.AdminServersDatabases)
		if err != nil {
			if errors.Is(err, nodescope.ErrDenied) {
				return problem.New(apierrors.Forbidden, "")
			}
			return err
		}
		var node string
		if err := q.QueryRow(ctx, `SELECT node_id, deletion_state IS NOT NULL FROM servers.servers WHERE id=$1`+suffix, server).Scan(&node, &deleting); err != nil {
			return domain(err)
		}
		if deleting || !scope.Covers(node) {
			return missing()
		}
		return nil
	}
	if err := q.QueryRow(ctx, `SELECT owner_id,suspended_at IS NOT NULL,deletion_state IS NOT NULL FROM servers.servers WHERE id=$1`+suffix, server).Scan(&owner, &suspended, &deleting); err != nil {
		return domain(err)
	}
	resource := authz.ServerState(server, owner, suspended, deleting)
	if err := a.Check(uncached{ctx}, sub, permissions.ServerDetailsRead, resource); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return missing()
		}
		return err
	}
	if deleting {
		return missing()
	}
	if suspended {
		return problem.New(apierrors.ServerSuspended, "")
	}
	if err := a.Check(uncached{ctx}, sub, permission, resource); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return problem.New(apierrors.Forbidden, "")
		}
		return err
	}
	return nil
}

const databaseColumns = `d.id,d.server_id,d.host_id,h.name,h.display_address,h.port,d.schema,d.username,d.remote,d.max_connections,d.state,d.error_type,d.current_operation_id,d.created_at`
const databaseFrom = ` FROM databases.databases d JOIN databases.hosts h ON h.id=d.host_id `

func (d *Database) publicDestinations() []any {
	return []any{&d.ID, &d.ServerID, &d.HostID, &d.HostName, &d.HostAddress, &d.Port, &d.Schema, &d.Username, &d.Remote, &d.MaxConnections,
		&d.State, &d.ErrorType, &d.CurrentOperationID, &d.CreatedAt}
}

func readDatabase(ctx context.Context, q db.DBTX, id string, lock bool) (Database, error) {
	var d Database
	suffix := ""
	if lock {
		suffix = " FOR UPDATE OF d"
	}
	const privateColumns = `,d.host_credential_version,d.password,d.user_owned,d.schema_owned,d.connection`
	dest := append(d.publicDestinations(), &d.credentialVersion, &d.password, &d.userOwned, &d.schemaOwned, &d.connection)
	err := q.QueryRow(ctx, `SELECT `+databaseColumns+privateColumns+databaseFrom+`WHERE d.id=$1`+suffix, id).Scan(dest...)
	return d, domain(err)
}

func readOperation(ctx context.Context, q db.DBTX, id string) (Operation, error) {
	var o Operation
	err := q.QueryRow(ctx, `SELECT id,database_id,kind,state,phase,attempt,error_type,next_attempt_at,created_at,finished_at,pending_password,host_credential_version,engine,version,grant_escape,preflight,cleanup,user_intent,schema_intent,coalesce(lease_id,''),connection,password_confirmed FROM databases.operations WHERE id=$1`, id).Scan(&o.ID, &o.DatabaseID, &o.Kind, &o.State, &o.Phase, &o.Attempt, &o.ErrorType, &o.NextAttemptAt, &o.CreatedAt, &o.FinishedAt, &o.pending, &o.credentialVersion, &o.fingerprint.Engine, &o.fingerprint.Version, &o.fingerprint.GrantEscape, &o.preflight, &o.cleanup, &o.userIntent, &o.schemaIntent, &o.lease, &o.connection, &o.passwordConfirmed)
	return o, domain(err)
}

// CreateDatabase reserves quotas, names, encrypted password and River outbox in
// one transaction. It performs no external SQL or other network operation.
func (s *Service) CreateDatabase(ctx context.Context, sub authz.Subject, server string, in CreateInput, admin bool) (Database, error) {
	if !identifier(in.Name, 48) {
		return Database{}, invalid("/name")
	}
	if in.MaxConnections < 0 || in.MaxConnections > 1000 {
		return Database{}, invalid("/max_connections")
	}
	if in.Remote == "" {
		in.Remote = "%"
	}
	var out Database
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.checkDatabase(ctx, tx, sub, server, permissions.ServerDatabasesCreate, admin, true); err != nil {
			return err
		}
		if !admin && s.BoolSetting != nil {
			enabled, err := s.BoolSetting(ctx, tx, gensettings.DatabasesClientCreationEnabled)
			if err != nil {
				return err
			}
			if !enabled {
				return problem.New(apierrors.Forbidden, "Client database creation is disabled.")
			}
		}
		// SPEC-0011 D29: database create is in the transfer conflict state.
		if err := transferstate.Conflict(ctx, tx, server); err != nil {
			return err
		}
		var node, prefix string
		var limit, count int
		if err := tx.QueryRow(ctx, `SELECT node_id,db_prefix,database_limit FROM servers.servers WHERE id=$1`, server).Scan(&node, &prefix, &limit); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM databases.databases WHERE server_id=$1`, server).Scan(&count); err != nil {
			return err
		}
		if count >= limit {
			return problem.New(apierrors.DatabaseLimitReached, "")
		}
		if !admin {
			limiter, err := ratelimit.New(tx, s.Clock, "database.create", 2, time.Minute)
			if err != nil {
				return err
			}
			ok, retry, err := limiter.Allow(ctx, server)
			if err != nil {
				return err
			}
			if !ok {
				return problem.RateLimited(retry)
			}
		}
		if admin && in.HostID == "" {
			return invalid("/host_id")
		}
		var preferLocal bool
		if in.HostID == "" && s.BoolSetting != nil {
			var err error
			preferLocal, err = s.BoolSetting(ctx, tx, gensettings.DatabasesPreferLocalHosts)
			if err != nil {
				return err
			}
		}
		// Serialize the short placement reservation across panel instances so
		// simultaneous automatic creates really choose the least-loaded host.
		// This lock ends before the River worker performs any external SQL.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7099001)`); err != nil {
			return err
		}
		schema := "s" + prefix + "_" + in.Name
		h, err := reserveHost(ctx, tx, in.HostID, node, schema, preferLocal)
		if err != nil {
			return err
		}
		if err := ValidateRemote(in.Remote, h.Fingerprint); err != nil {
			return err
		}
		// Engines compare the account host textually with the client's
		// canonical address. Persist that spelling for exact read-backs.
		in.Remote = canonicalRemote(in.Remote)
		id := ids.New(ids.Database)
		_, err = tx.Exec(ctx, `INSERT INTO databases.databases(id,host_id,server_id,schema,username,remote,max_connections,state,host_credential_version,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,'creating',$8,$9)`, id, h.ID, server, schema, "u"+prefix+"_"+randomSuffix(), in.Remote, in.MaxConnections, h.CredentialVersion, s.now())
		if err != nil {
			return domain(err)
		}
		d, err := readDatabase(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if _, err = s.newOperation(ctx, tx, d, h, "create"); err != nil {
			return err
		}
		if err := s.recordDatabase(ctx, tx, sub, server, genactivity.ServerDatabaseCreate, d); err != nil {
			return err
		}
		out, err = readDatabase(ctx, tx, id, false)
		return err
	})
	return out, domain(err)
}

func reserveHost(ctx context.Context, tx pgx.Tx, requested, node, schema string, preferLocal bool) (Host, error) {
	candidates := []string{requested}
	if requested == "" {
		rows, err := tx.Query(ctx, `SELECT h.id FROM databases.hosts h
			WHERE (NOT EXISTS(SELECT 1 FROM databases.host_nodes n WHERE n.host_id=h.id)
				OR EXISTS(SELECT 1 FROM databases.host_nodes n WHERE n.host_id=h.id AND n.node_id=$1))
				AND (h.max_databases IS NULL OR h.max_databases>(SELECT count(*) FROM databases.databases d WHERE d.host_id=h.id))
			ORDER BY ($2::boolean AND EXISTS(SELECT 1 FROM databases.host_nodes n WHERE n.host_id=h.id AND n.node_id=$1)) DESC,
				(SELECT count(*) FROM databases.databases d WHERE d.host_id=h.id), h.id`, node, preferLocal)
		if err != nil {
			return Host{}, err
		}
		candidates = nil
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return Host{}, err
			}
			candidates = append(candidates, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return Host{}, err
		}
	}
	for _, id := range candidates {
		// A savepoint lets a saturated/stale candidate release its row lock
		// before trying the next. No creator ever holds two host locks.
		candidate, err := tx.Begin(ctx)
		if err != nil {
			return Host{}, err
		}
		h, err := readHost(ctx, candidate, id, true)
		if err != nil {
			_ = candidate.Rollback(ctx)
			if requested == "" && problem.CodeOf(err) == apierrors.NotFound {
				continue
			}
			return Host{}, err
		}
		var eligible bool
		err = candidate.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM databases.host_nodes WHERE host_id=$1) OR EXISTS(SELECT 1 FROM databases.host_nodes WHERE host_id=$1 AND node_id=$2)`, h.ID, node).Scan(&eligible)
		if err != nil {
			_ = candidate.Rollback(ctx)
			return Host{}, err
		}
		if eligible && (h.MaxDatabases == nil || h.DatabaseCount < int64(*h.MaxDatabases)) {
			if _, err := h.GrantSchema(schema); err != nil {
				_ = candidate.Rollback(ctx)
				if requested == "" {
					continue
				}
				return Host{}, err
			}
			if err := candidate.Commit(ctx); err != nil {
				return Host{}, err
			}
			return h, nil
		}
		if err := candidate.Rollback(ctx); err != nil {
			return Host{}, err
		}
	}
	return Host{}, problem.New(apierrors.DatabaseHostUnavailable, "")
}

func (s *Service) newOperation(ctx context.Context, tx pgx.Tx, d Database, h Host, kind string) (Operation, error) {
	o := Operation{ID: ids.New(ids.DatabaseOperation), DatabaseID: d.ID, Kind: kind, State: "pending", Phase: "none", CreatedAt: s.now(), credentialVersion: h.CredentialVersion, fingerprint: h.Fingerprint}
	o.fingerprint.Version = majorMinor(h.Version)
	connection, err := json.Marshal(connectionSnapshot{Host: h.Host, Port: h.Port, TLSMode: h.TLSMode, CAPEM: h.CAPEM})
	if err != nil {
		return o, err
	}
	o.connection = connection
	if kind == "create" || kind == "rotate" {
		var err error
		o.pending, err = keys.Seal(s.Master, "database-operation/"+o.ID, newPassword())
		if err != nil {
			return o, err
		}
	}
	if kind == "delete" {
		o.credentialVersion = d.credentialVersion
		if len(d.connection) > 0 {
			o.connection = d.connection
		} else if h.CredentialVersion != d.credentialVersion {
			// Legacy references without an admitted binding must fail in the
			// operation, without sending an old secret to current settings.
			o.connection = []byte(`{}`)
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO databases.operations(id,database_id,kind,pending_password,host_credential_version,engine,version,grant_escape,created_at,server_id,connection) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, o.ID, d.ID, kind, o.pending, o.credentialVersion, o.fingerprint.Engine, o.fingerprint.Version, o.fingerprint.GrantEscape, o.CreatedAt, d.ServerID, o.connection)
	if err != nil {
		return o, err
	}
	state := map[string]string{"create": "creating", "rotate": "rotating", "delete": "deleting"}[kind]
	if _, err = tx.Exec(ctx, `UPDATE databases.databases SET state=$2,current_operation_id=$3,error_type=NULL,connection=CASE WHEN $4 THEN $5 ELSE connection END WHERE id=$1`, d.ID, state, o.ID, kind == "create", o.connection); err != nil {
		return o, err
	}
	if s.Inserter == nil {
		return o, errors.New("databases: outbox unavailable")
	}
	err = s.Inserter.InsertTx(ctx, tx, OperationArgs{OperationID: o.ID}, nil)
	return o, err
}

// Connection settings follow the credential admitted for them (D70).
// Private-access revocations and protected tuples remain current live policy.
type connectionSnapshot struct {
	Host    string  `json:"host"`
	Port    uint16  `json:"port"`
	TLSMode string  `json:"tls_mode"`
	CAPEM   *string `json:"ca_pem"`
}

func bindConnection(current HostInput, snapshot []byte) (HostInput, error) {
	var bound connectionSnapshot
	if len(snapshot) == 0 || json.Unmarshal(snapshot, &bound) != nil || bound.Host == "" || bound.Port == 0 {
		return HostInput{}, problem.New(apierrors.DatabaseHostChanged, "")
	}
	current.Host, current.Port, current.TLSMode, current.CAPEM = bound.Host, bound.Port, bound.TLSMode, bound.CAPEM
	return current, nil
}

// ChangeDatabase reserves rotate/delete; only an idle or unknown create/rotate
// can be superseded by delete. A running effect must first be reconciled.
func (s *Service) ChangeDatabase(ctx context.Context, sub authz.Subject, server, id, kind string, admin bool) (Operation, error) {
	if kind != "rotate" && kind != "delete" {
		return Operation{}, invalid("/kind")
	}
	var out Operation
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		p := permissions.ServerDatabasesUpdate
		if kind == "delete" {
			p = permissions.ServerDatabasesDelete
		}
		if err := s.checkDatabase(ctx, tx, sub, server, p, admin, true); err != nil {
			return err
		}
		// SPEC-0011 D29: database delete is in the transfer conflict state;
		// a password rotation (database host only) is allowed.
		if kind == "delete" {
			if err := transferstate.Conflict(ctx, tx, server); err != nil {
				return err
			}
		}
		d, err := readDatabase(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if d.ServerID == nil || *d.ServerID != server {
			return missing()
		}
		if err := s.cancelForDelete(ctx, tx, d, kind); err != nil {
			return err
		}
		h, err := readHost(ctx, tx, d.HostID, false)
		if err != nil {
			return err
		}
		if out, err = s.newOperation(ctx, tx, d, h, kind); err != nil {
			return err
		}
		name := genactivity.ServerDatabaseRotatePassword
		if kind == "delete" {
			name = genactivity.ServerDatabaseDelete
		}
		return s.recordDatabase(ctx, tx, sub, server, name, d)
	})
	return out, domain(err)
}

func (s *Service) cancelForDelete(ctx context.Context, tx pgx.Tx, d Database, kind string) error {
	if d.CurrentOperationID != nil {
		o, err := readOperation(ctx, tx, *d.CurrentOperationID)
		if err != nil {
			return err
		}
		if o.State == "running" || o.State == "pending" || o.State == "unknown" {
			if kind != "delete" || o.Kind == "delete" || o.State == "running" {
				return busy()
			}
			_, err = tx.Exec(ctx, `UPDATE databases.operations SET state='canceled',finished_at=$2,next_attempt_at=NULL,pending_password=NULL WHERE id=$1`, o.ID, s.now())
			return err
		}
	}
	if kind == "rotate" && d.State != "ready" {
		return busy()
	}
	return nil
}

// GetDatabase returns a credential-free database of the authorized server.
func (s *Service) GetDatabase(ctx context.Context, sub authz.Subject, server, id string, admin bool) (Database, error) {
	if err := s.checkDatabase(ctx, s.Pool, sub, server, permissions.ServerDatabasesRead, admin, false); err != nil {
		return Database{}, err
	}
	var d Database
	err := s.Pool.QueryRow(ctx, `SELECT `+databaseColumns+databaseFrom+`WHERE d.id=$1 AND d.server_id=$2`, id, server).Scan(d.publicDestinations()...)
	return d, domain(err)
}

// MaxDatabasesPerRead bounds AdminDatabases.
const MaxDatabasesPerRead = 1000

// AdminDatabases reads databases by ID for an admin, without credentials, at
// most MaxDatabasesPerRead at once: those of the servers on whose nodes sub
// holds admin.servers.databases (TASK-0529). The others, and those without a
// server, are left out.
func (s *Service) AdminDatabases(ctx context.Context, sub authz.Subject, databaseIDs []string) (map[string]Database, error) {
	return s.adminDatabases(ctx, s.Pool, sub, databaseIDs, false)
}

// adminDatabases is AdminDatabases, with the sealed password if asked for.
func (s *Service) adminDatabases(ctx context.Context, q db.DBTX, sub authz.Subject, databaseIDs []string, password bool) (map[string]Database, error) {
	a := s.authorizer(q)
	if a == nil {
		return nil, problem.New(apierrors.Forbidden, "")
	}
	scope, err := nodescope.Scope(uncached{ctx}, a, sub, permissions.AdminServersDatabases)
	if errors.Is(err, nodescope.ErrDenied) {
		return nil, problem.New(apierrors.Forbidden, "")
	}
	if err != nil {
		return nil, err
	}
	databaseIDs = slices.Compact(slices.Sorted(slices.Values(databaseIDs)))
	if len(databaseIDs) > MaxDatabasesPerRead {
		return nil, problem.Validation(problem.Field("/database_ids", apierrors.ValidationFailed))
	}
	var d Database
	columns, dest := databaseColumns, d.publicDestinations()
	if password {
		columns, dest = columns+`,d.password`, append(dest, &d.password)
	}
	filter, args := authz.NodeFilterSQL(scope, "srv.node_id", 2)
	rows, err := q.Query(ctx, `SELECT `+columns+databaseFrom+`JOIN servers.servers srv ON srv.id=d.server_id
		WHERE d.id=ANY($1) AND srv.deletion_state IS NULL AND `+filter, append([]any{databaseIDs}, args...)...)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Database, len(databaseIDs))
	if _, err := pgx.ForEachRow(rows, dest, func() error { out[d.ID] = d; return nil }); err != nil {
		return nil, err
	}
	return out, nil
}

// AdminDatabasePasswords returns the committed passwords of the databases that
// AdminDatabases returns and that are ready, by the ID of the database; any
// other one is missing. No native operation offers them; an admin with
// admin.servers.databases can already set a new password (TASK-0529).
//
// Each server whose passwords are returned gets one
// server:database.view-password event in the same transaction, so there is no
// password without its event (TASK-0740). A caller with several databases
// reads them all in one call.
func (s *Service) AdminDatabasePasswords(ctx context.Context, sub authz.Subject, databaseIDs []string) (map[string]secret.Secret, error) {
	out := map[string]secret.Secret{}
	databaseIDs = slices.Compact(slices.Sorted(slices.Values(databaseIDs)))
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		servers := map[string][]Database{}
		for chunk := range slices.Chunk(databaseIDs, MaxDatabasesPerRead) {
			list, err := s.adminDatabases(ctx, tx, sub, chunk, true)
			if err != nil {
				return err
			}
			for id, d := range list {
				if d.State != "ready" {
					continue
				}
				if out[id], err = keys.Open(s.Master, "database/"+id, d.password); err != nil {
					return err
				}
				servers[*d.ServerID] = append(servers[*d.ServerID], d)
			}
		}
		for _, server := range slices.Sorted(maps.Keys(servers)) {
			list := servers[server]
			slices.SortFunc(list, func(a, b Database) int { return strings.Compare(a.Schema, b.Schema) })
			if err := s.recordViewed(ctx, tx, sub, server, list); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// DatabasePassword returns only the committed password of a ready database.
// The read leaves a server:database.view-password event, whoever reads, in the
// same transaction: there is no password without its event (TASK-0743).
func (s *Service) DatabasePassword(ctx context.Context, sub authz.Subject, server, id string) (secret.Secret, error) {
	var result secret.Secret
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.checkDatabase(ctx, tx, sub, server, permissions.ServerDatabasesViewPassword, false, true); err != nil {
			return err
		}
		d, err := readDatabase(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if d.ServerID == nil || *d.ServerID != server {
			return missing()
		}
		if d.State != "ready" {
			return busy()
		}
		if result, err = keys.Open(s.Master, "database/"+d.ID, d.password); err != nil {
			return err
		}
		return s.recordViewed(ctx, tx, sub, server, []Database{d})
	})
	if err != nil {
		return secret.Secret{}, err
	}
	return result, nil
}

// GetOperation never discloses encrypted pending data or credentials. The
// database ID remains available in terminal delete history after row removal.
func (s *Service) GetOperation(ctx context.Context, sub authz.Subject, server, database, id string, admin bool) (Operation, error) {
	if err := s.checkDatabase(ctx, s.Pool, sub, server, permissions.ServerDatabasesRead, admin, false); err != nil {
		return Operation{}, err
	}
	var belongs bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM databases.operations WHERE id=$1 AND server_id=$2)`, id, server).Scan(&belongs)
	if err != nil {
		return Operation{}, err
	}
	if !belongs {
		return Operation{}, missing()
	}
	o, err := readOperation(ctx, s.Pool, id)
	if err == nil && o.DatabaseID != database {
		return Operation{}, missing()
	}
	return o, err
}
