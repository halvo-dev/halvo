package databases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// HostInput is the resulting host configuration, after applying a PATCH.
// An empty Password preserves the existing credential on updates only.
type HostInput struct {
	Name            string                            `json:"name"`
	Host            string                            `json:"host"`
	Port            uint16                            `json:"port"`
	DisplayAddress  string                            `json:"display_address"`
	AdminUser       string                            `json:"admin_user"`
	Password        secret.Secret                     `json:"-"`
	MaxDatabases    *int32                            `json:"max_databases"`
	TLSMode         string                            `json:"tls_mode"`
	CAPEM           *string                           `json:"-"`
	AllowPrivate    bool                              `json:"allow_private_network"`
	NodeIDs         []string                          `json:"node_ids"`
	ContainerAccess []openapi.DatabaseContainerAccess `json:"container_access"`
}

// Host is the secret-free read model; Revision fences a concurrent host save.
type Host struct {
	HostInput
	Fingerprint
	ID                string    `json:"id"`
	HasPassword       bool      `json:"has_password"`
	DatabaseCount     int64     `json:"database_count"`
	CreatedAt         time.Time `json:"created_at"`
	CredentialVersion int64     `json:"-"`
	Revision          int64     `json:"-"`
}

// Service owns host persistence. TestConnection is an optional test seam; the
// production default always uses Client.Test with the shared dial policy.
type Service struct {
	Inserter servers.Inserter
	// AfterEffect is a fault-injection seam after SQL and before read-back.
	// Production leaves it nil. Returned errors are never logged or persisted.
	AfterEffect     func(context.Context, string) error
	SettingsChanged func(context.Context, []string)
	BoolSetting     func(context.Context, db.DBTX, gensettings.Key) (bool, error)
	Pool            *pgxpool.Pool
	Authz           *authz.Authorizer
	TxGrants        func(db.DBTX) authz.GrantSource
	Clock           clock.Clock
	Master          secret.Secret
	Client          *Client
	TestConnection  func(context.Context, HostInput, Credential) (Fingerprint, error)
	// Recorder records the module's activity events in the change's
	// transaction (SPEC-0008 D6, D57); nil records nothing.
	Recorder genactivity.Recorder
}

func invalid(path string) error {
	return problem.Validation(problem.Field(path, apierrors.ValidationFailed))
}
func missing() error { return problem.New(apierrors.NotFound, "") }
func inUse() error {
	return problem.New(apierrors.DatabaseHostInUse, "The database host still has databases.")
}

// hostAttempts bounds how often a change of a host starts again because
// another save committed between its read and its locks.
const hostAttempts = 3

// hostChanging is the answer after hostAttempts: neither updateDatabaseHost
// nor deleteDatabaseHost declares a conflict, and a host that other saves keep
// changing is in use.
func hostChanging() error {
	return problem.New(apierrors.DatabaseHostInUse, "The database host is being changed by another request; retry.")
}

type uncached struct{ context.Context }

func (uncached) Value(any) any { return nil }

// check decides admin.database_hosts.manage (node-independent, SPEC-0010
// D4: unrestricted grants only).
func (s *Service) check(ctx context.Context, q db.DBTX, sub authz.Subject) error {
	return s.checkHostKey(ctx, q, sub, permissions.AdminDatabaseHostsManage)
}

// checkRead decides admin.database_hosts.read (the host and orphan reads,
// SPEC-0010 D2).
func (s *Service) checkRead(ctx context.Context, q db.DBTX, sub authz.Subject) error {
	return s.checkHostKey(ctx, q, sub, permissions.AdminDatabaseHostsRead)
}

func (s *Service) checkHostKey(ctx context.Context, q db.DBTX, sub authz.Subject, p permissions.Permission) error {
	a := s.authorizer(q)
	if a == nil {
		return problem.New(apierrors.Forbidden, "")
	}
	if err := nodescope.Independent(uncached{ctx}, a, sub, p); err != nil {
		if errors.Is(err, nodescope.ErrDenied) {
			return problem.New(apierrors.Forbidden, "")
		}
		return err
	}
	return nil
}

func (s *Service) authorizer(q db.DBTX) *authz.Authorizer {
	if s.TxGrants != nil {
		return authz.New(s.TxGrants(q))
	}
	return s.Authz
}

func text(v string, max int) bool {
	return utf8.ValidString(v) && utf8.RuneCountInString(v) >= 1 && utf8.RuneCountInString(v) <= max && !strings.ContainsFunc(v, func(r rune) bool { return unicode.IsControl(r) })
}

func normalize(in *HostInput) error {
	if in.TLSMode == "" {
		in.TLSMode = "verify_identity"
	}
	if in.DisplayAddress == "" {
		in.DisplayAddress = in.Host
	}
	if in.NodeIDs == nil {
		in.NodeIDs = []string{}
	}
	if in.ContainerAccess == nil {
		in.ContainerAccess = []openapi.DatabaseContainerAccess{}
	}
	for _, f := range []struct {
		v, path string
		max     int
	}{{in.Name, "/name", 191}, {in.Host, "/host", 253}, {in.DisplayAddress, "/display_address", 253}, {in.AdminUser, "/admin_user", 32}} {
		if !text(f.v, f.max) {
			return invalid(f.path)
		}
	}
	if strings.ContainsAny(in.Host, "/\\ \t\n\r@?#[]") {
		return invalid("/host")
	}
	if in.Port == 0 {
		return invalid("/port")
	}
	if in.MaxDatabases != nil && *in.MaxDatabases < 0 {
		return invalid("/max_databases")
	}
	if in.Password.Len() > 4096 {
		return invalid("/admin_password")
	}
	if in.CAPEM != nil && (len(*in.CAPEM) == 0 || len(*in.CAPEM) > 65536) {
		return invalid("/ca_pem")
	}
	if len(in.NodeIDs) > 1000 || len(in.ContainerAccess) > 16 {
		return invalid("/container_access")
	}
	seen := map[string]bool{}
	for _, id := range in.NodeIDs {
		if !ids.Valid(ids.Node, id) || seen[id] {
			return invalid("/node_ids")
		}
		seen[id] = true
	}
	_, err := tlsConfig(*in)
	return err
}

func validateAccess(in HostInput, p Protection) error {
	if len(in.ContainerAccess) == 0 {
		return nil
	}
	if len(p.Deny) == 0 {
		return problem.New(apierrors.ContainerAccessProtected, "Protected ports could not be established.")
	}
	seen := map[string]bool{}
	for _, e := range in.ContainerAccess {
		a, err := accessAddr(e.Address)
		if err != nil || a.String() != e.Address || e.Port < 1 || e.Port > 65535 || !ids.Valid(ids.Node, e.NodeId) {
			return invalid("/container_access")
		}
		if len(in.NodeIDs) > 0 && !slices.Contains(in.NodeIDs, e.NodeId) {
			return invalid("/container_access")
		}
		key := fmt.Sprintf("%s/%s/%d", e.NodeId, e.Address, e.Port)
		if seen[key] {
			return invalid("/container_access")
		}
		seen[key] = true
		// Reuse safehttp's constructor for reserved/metadata address rules.
		if a.Is4In6() || a.Zone() != "" {
			return invalid("/container_access")
		}
		validator, err := safehttp.New(safehttp.Config{Authority: "https://" + net.JoinHostPort(a.String(), strconv.FormatInt(e.Port, 10)), Dev: true})
		if err != nil {
			return invalid("/container_access")
		}
		validator.CloseIdleConnections()
		for _, deny := range p.Deny {
			if uint16(e.Port) == deny.Port() && (deny.Addr().IsUnspecified() || deny.Addr().Unmap() == a) {
				return problem.New(apierrors.ContainerAccessProtected, "The container access entry targets a protected service.")
			}
		}
		if e.Port == 2375 || e.Port == 2376 {
			return problem.New(apierrors.ContainerAccessProtected, "The Docker API is protected.")
		}
	}
	return nil
}

const hostColumns = `h.id,h.name,h.host,h.port,h.display_address,h.admin_user,h.credential_version,h.max_databases,h.tls_mode,h.ca_pem,h.allow_private_network,h.container_access,h.engine,h.version,h.grant_escape,h.revision,h.created_at,(SELECT count(*) FROM databases.databases d WHERE d.host_id=h.id),ARRAY(SELECT node_id FROM databases.host_nodes n WHERE n.host_id=h.id ORDER BY node_id)`

func readHost(ctx context.Context, q db.DBTX, id string, lock bool) (Host, error) {
	suffix := ""
	if lock {
		suffix = " FOR UPDATE OF h"
	}
	var h Host
	var access []byte
	err := q.QueryRow(ctx, `SELECT `+hostColumns+` FROM databases.hosts h WHERE h.id=$1`+suffix, id).Scan(&h.ID, &h.Name, &h.Host, &h.Port, &h.DisplayAddress, &h.AdminUser, &h.CredentialVersion, &h.MaxDatabases, &h.TLSMode, &h.CAPEM, &h.AllowPrivate, &access, &h.Engine, &h.Version, &h.GrantEscape, &h.Revision, &h.CreatedAt, &h.DatabaseCount, &h.NodeIDs)
	if db.IsNoRows(err) {
		return h, missing()
	}
	if err != nil {
		return h, err
	}
	if err := json.Unmarshal(access, &h.ContainerAccess); err != nil {
		return h, err
	}
	if lock {
		// A creator may have held this row when SELECT began. Count in a
		// fresh READ COMMITTED statement after acquiring its lock.
		if err := q.QueryRow(ctx, `SELECT count(*) FROM databases.databases WHERE host_id=$1`, id).Scan(&h.DatabaseCount); err != nil {
			return h, err
		}
	}
	h.HasPassword = true
	return h, nil
}

// GetHost authorizes even metadata reads, which expose infrastructure topology.
func (s *Service) GetHost(ctx context.Context, sub authz.Subject, id string) (Host, error) {
	if err := s.checkRead(ctx, s.Pool, sub); err != nil {
		return Host{}, err
	}
	return readHost(ctx, s.Pool, id, false)
}

// ListHosts returns a bounded stable-ID page; the API owns cursor encoding.
func (s *Service) ListHosts(ctx context.Context, sub authz.Subject, after string, limit int) ([]Host, error) {
	if err := s.checkRead(ctx, s.Pool, sub); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 100 {
		return nil, invalid("/limit")
	}
	rows, err := s.Pool.Query(ctx, `SELECT id FROM databases.hosts WHERE id>$1 ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]Host, 0, len(ids))
	for _, id := range ids {
		h, err := readHost(ctx, s.Pool, id, false)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}

func credentialIdentity(id string, version int64) string {
	return fmt.Sprintf("database-host/%s/%d", id, version)
}

// PinnedCredential opens exactly the pair an operation reserved; older versions
// are retained until their host is deleted, never rewritten during rotation.
func (s *Service) PinnedCredential(ctx context.Context, id string, version int64) (Credential, error) {
	return s.pinnedCredential(ctx, s.Pool, id, version)
}

func (s *Service) pinnedCredential(ctx context.Context, q db.DBTX, id string, version int64) (Credential, error) {
	var c Credential
	var envelope []byte
	err := q.QueryRow(ctx, `SELECT admin_user,password FROM databases.host_credentials WHERE host_id=$1 AND version=$2`, id, version).Scan(&c.User, &envelope)
	if db.IsNoRows(err) {
		return c, missing()
	}
	if err != nil {
		return c, err
	}
	c.Version = version
	c.Password, err = keys.Open(s.Master, credentialIdentity(id, version), envelope)
	return c, err
}

func (s *Service) probe(ctx context.Context, in HostInput, c Credential) (Fingerprint, error) {
	if s.TestConnection != nil {
		return s.TestConnection(ctx, in, c)
	}
	return s.Client.Test(ctx, in, c)
}

// SaveHost tests outside the transaction, then compares the saved revision
// under the host lock. Concurrent saves never combine a new user and old secret.
func (s *Service) SaveHost(ctx context.Context, sub authz.Subject, id string, in HostInput) (Host, error) {
	return s.saveHost(ctx, sub, id, in, nil)
}

// PatchHost applies change to the stored configuration and saves the result
// (PATCH semantics: the caller keeps every absent field). A concurrent save
// between the read and the commit makes it re-read and re-apply, at most
// three times, so a field written by another save is never lost; after that
// the declared 409 database_host_in_use is returned and nothing is saved.
func (s *Service) PatchHost(ctx context.Context, sub authz.Subject, id string, change func(HostInput) (HostInput, error)) (Host, error) {
	if err := s.check(ctx, s.Pool, sub); err != nil {
		return Host{}, err
	}
	for range hostAttempts {
		current, err := readHost(ctx, s.Pool, id, false)
		if err != nil {
			return Host{}, err
		}
		in, err := change(current.HostInput)
		if err != nil {
			return Host{}, err
		}
		h, err := s.saveHost(ctx, sub, id, in, &current.Revision)
		if problem.CodeOf(err) != apierrors.Conflict {
			return h, err
		}
	}
	return Host{}, hostChanging() // nothing was saved
}

func (s *Service) saveHost(ctx context.Context, sub authz.Subject, id string, in HostInput, expected *int64) (Host, error) {
	if err := s.check(ctx, s.Pool, sub); err != nil {
		return Host{}, err
	}
	if err := normalize(&in); err != nil {
		return Host{}, err
	}
	create := id == ""
	var previous Host
	var c Credential
	if create {
		id = ids.New(ids.DatabaseHost)
		if in.Password.IsZero() {
			return Host{}, invalid("/admin_password")
		}
	} else {
		var err error
		previous, err = readHost(ctx, s.Pool, id, false)
		if err != nil {
			return Host{}, err
		}
		if expected != nil && previous.Revision != *expected {
			return Host{}, problem.New(apierrors.Conflict, "")
		}
		if in.Password.IsZero() && (in.Host != previous.Host || in.Port != previous.Port || in.TLSMode != previous.TLSMode || !sameCA(in.CAPEM, previous.CAPEM)) {
			return Host{}, invalid("/admin_password")
		}
		if previous.DatabaseCount > 0 && (in.Host != previous.Host || in.Port != previous.Port) {
			return Host{}, inUse()
		}
		c, err = s.PinnedCredential(ctx, id, previous.CredentialVersion)
		if err != nil {
			return Host{}, err
		}
	}
	if !in.Password.IsZero() {
		c.Password = in.Password
	}
	c.User = in.AdminUser
	if s.Client == nil || s.Client.Protection == nil {
		return Host{}, unreachable()
	}
	protection, err := s.Client.Protection(ctx)
	if err != nil {
		return Host{}, unreachable()
	}
	if err := validateAccess(in, protection); err != nil {
		return Host{}, err
	}
	if len(in.ContainerAccess) > 0 {
		as, err := resolve(ctx, s.Client.Resolver, in.Host)
		if err != nil {
			return Host{}, err
		}
		for _, entry := range in.ContainerAccess {
			matches := false
			for _, a := range as {
				if a.Unmap().String() == entry.Address && entry.Port == int64(in.Port) {
					matches = true
				}
			}
			if !matches {
				return Host{}, invalid("/container_access")
			}
		}
	}
	f, err := s.probe(ctx, in, c)
	if err != nil {
		return Host{}, err
	}
	var saved Host
	// The nodes come before the host row (doc.go), so they are those of the
	// host as it was read above; its revision is checked again under the lock.
	affected := affectedNodes(previous.HostInput, in)
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.check(ctx, tx, sub); err != nil {
			return err
		}
		// Serializes aggregate per-node allowance counts across host saves.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(709831984)`); err != nil {
			return err
		}
		if err := nodesettings.LockNodesTx(ctx, tx, affected); err != nil {
			return err
		}
		var current Host
		if !create {
			var err error
			current, err = readHost(ctx, tx, id, true)
			if err != nil {
				return err
			}
			if current.Revision != previous.Revision {
				return problem.New(apierrors.Conflict, "")
			}
			// D70/D76: existing grants were written in the recorded escape
			// mode, so a host with databases must keep it. D74 only fences
			// operations; it never lets a re-save acknowledge a new mode.
			if current.DatabaseCount > 0 && (current.Host != in.Host || current.Port != in.Port || current.Engine != f.Engine || current.GrantEscape != f.GrantEscape) {
				return inUse()
			}
		}
		if err := s.checkNodes(ctx, tx, id, in); err != nil {
			return err
		}
		version := current.CredentialVersion
		if create || current.AdminUser != c.User || !in.Password.IsZero() {
			version++
		}
		now := time.Now()
		if s.Clock != nil {
			now = s.Clock.Now()
		}
		access, err := json.Marshal(in.ContainerAccess)
		if err != nil {
			return err
		}
		if create {
			_, err = tx.Exec(ctx, `INSERT INTO databases.hosts(id,name,host,port,display_address,admin_user,credential_version,max_databases,tls_mode,ca_pem,allow_private_network,container_access,engine,version,grant_escape,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`, id, in.Name, in.Host, in.Port, in.DisplayAddress, in.AdminUser, version, in.MaxDatabases, in.TLSMode, in.CAPEM, in.AllowPrivate, access, f.Engine, f.Version, f.GrantEscape, now)
		} else {
			_, err = tx.Exec(ctx, `UPDATE databases.hosts SET name=$2,host=$3,port=$4,display_address=$5,admin_user=$6,credential_version=$7,max_databases=$8,tls_mode=$9,ca_pem=$10,allow_private_network=$11,container_access=$12,engine=$13,version=$14,grant_escape=$15,revision=revision+1 WHERE id=$1`, id, in.Name, in.Host, in.Port, in.DisplayAddress, in.AdminUser, version, in.MaxDatabases, in.TLSMode, in.CAPEM, in.AllowPrivate, access, f.Engine, f.Version, f.GrantEscape)
		}
		if err != nil {
			return err
		}
		if version != current.CredentialVersion {
			sealed, err := keys.Seal(s.Master, credentialIdentity(id, version), c.Password)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO databases.host_credentials(host_id,version,admin_user,password,created_at) VALUES($1,$2,$3,$4,$5)`, id, version, c.User, sealed, now); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM databases.host_nodes WHERE host_id=$1`, id); err != nil {
			return err
		}
		for _, node := range in.NodeIDs {
			if _, err := tx.Exec(ctx, `INSERT INTO databases.host_nodes(host_id,node_id) VALUES($1,$2)`, id, node); err != nil {
				return err
			}
		}
		if err := nodesettings.BumpNodesTx(ctx, tx, affected); err != nil {
			return err
		}
		if create {
			err = s.recordAdmin(ctx, tx, sub, genactivity.AdminDatabaseHostCreate, map[string]any{"name": in.Name, "engine": f.Engine}, hostSubject(id))
		} else if changed := hostChanged(current.HostInput, in); len(changed) > 0 {
			err = s.recordAdmin(ctx, tx, sub, genactivity.AdminDatabaseHostUpdate, map[string]any{"changed": changed}, hostSubject(id))
		}
		if err != nil {
			return err
		}
		saved, err = readHost(ctx, tx, id, false)
		return err
	})
	if err == nil && s.SettingsChanged != nil {
		s.SettingsChanged(ctx, affected)
	}
	return saved, err
}

func affectedNodes(old, next HostInput) []string {
	nodes := append(slices.Clone(old.NodeIDs), next.NodeIDs...)
	for _, in := range []HostInput{old, next} {
		for _, entry := range in.ContainerAccess {
			nodes = append(nodes, entry.NodeId)
		}
	}
	slices.Sort(nodes)
	return slices.Compact(nodes)
}

func sameCA(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// checkNodes checks the nodes of a host. No container access leads to a port of
// the node's own listeners, also not one they had until a moment ago or may get
// with a change on its way (S-15).
func (s *Service) checkNodes(ctx context.Context, tx pgx.Tx, id string, in HostInput) error {
	nodes := slices.Clone(in.NodeIDs)
	for _, e := range in.ContainerAccess {
		nodes = append(nodes, e.NodeId)
	}
	slices.Sort(nodes)
	nodes = slices.Compact(nodes)
	for _, node := range nodes {
		var publicURL string
		var sftp *int32
		var api *int32
		err := tx.QueryRow(ctx, `SELECT public_url,sftp_port,api_port FROM infra.nodes WHERE id=$1 FOR SHARE`, node).Scan(&publicURL, &sftp, &api)
		if db.IsNoRows(err) {
			return invalid("/node_ids")
		}
		if err != nil {
			return err
		}
		u, err := url.Parse(publicURL)
		if err != nil {
			return invalid("/container_access")
		}
		port := u.Port()
		if port == "" {
			if u.Scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		apiPort, _ := strconv.Atoi(port)
		// After the row lock, so that it sees the last change.
		own, err := nodesettings.ListenerPorts(ctx, tx, node, s.now())
		if err != nil {
			return err
		}
		count := 0
		for _, e := range in.ContainerAccess {
			if e.NodeId == node {
				count++
				if e.Port == int64(apiPort) || sftp != nil && e.Port == int64(*sftp) || api != nil && e.Port == int64(*api) ||
					slices.ContainsFunc(own, func(p int32) bool { return e.Port == int64(p) }) {
					return problem.New(apierrors.ContainerAccessProtected, "")
				}
			}
		}
		var existing int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM databases.hosts h CROSS JOIN LATERAL jsonb_array_elements(h.container_access) e WHERE h.id<>$1 AND e->>'node_id'=$2`, id, node).Scan(&existing); err != nil {
			return err
		}
		if existing+count > 16 {
			return invalid("/container_access")
		}
	}
	return nil
}

// DeleteHost refuses both live databases and orphans under the host row lock.
// Like PatchHost it starts again when another save commits between its read
// and its locks.
func (s *Service) DeleteHost(ctx context.Context, sub authz.Subject, id string) error {
	if err := s.check(ctx, s.Pool, sub); err != nil {
		return err
	}
	for range hostAttempts {
		if err := s.deleteHost(ctx, sub, id); problem.CodeOf(err) != apierrors.Conflict {
			return err
		}
	}
	return hostChanging()
}

// deleteHost is one attempt of DeleteHost; a changed revision is a conflict.
func (s *Service) deleteHost(ctx context.Context, sub authz.Subject, id string) error {
	previous, err := readHost(ctx, s.Pool, id, false)
	if err != nil {
		return err
	}
	// The nodes come before the host row (doc.go).
	affected := affectedNodes(previous.HostInput, HostInput{})
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.check(ctx, tx, sub); err != nil {
			return err
		}
		if err := nodesettings.LockNodesTx(ctx, tx, affected); err != nil {
			return err
		}
		h, err := readHost(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if h.Revision != previous.Revision {
			return problem.New(apierrors.Conflict, "")
		}
		if h.DatabaseCount > 0 {
			return inUse()
		}
		_, err = tx.Exec(ctx, `DELETE FROM databases.hosts WHERE id=$1`, id)
		if err != nil {
			return err
		}
		if err := s.recordAdmin(ctx, tx, sub, genactivity.AdminDatabaseHostDelete, map[string]any{"name": h.Name}, hostSubject(id)); err != nil {
			return err
		}
		return nodesettings.BumpNodesTx(ctx, tx, affected)
	})
	if err == nil && s.SettingsChanged != nil {
		s.SettingsChanged(ctx, affected)
	}
	return err
}

// TestHost returns only a fingerprint or a safe catalog error.
func (s *Service) TestHost(ctx context.Context, sub authz.Subject, id string) (Fingerprint, error) {
	// A write (admin.database_hosts.manage), not the read of GetHost.
	if err := s.check(ctx, s.Pool, sub); err != nil {
		return Fingerprint{}, err
	}
	h, err := readHost(ctx, s.Pool, id, false)
	if err != nil {
		return Fingerprint{}, err
	}
	c, err := s.PinnedCredential(ctx, id, h.CredentialVersion)
	if err != nil {
		return Fingerprint{}, err
	}
	return s.probe(ctx, h.HostInput, c)
}
