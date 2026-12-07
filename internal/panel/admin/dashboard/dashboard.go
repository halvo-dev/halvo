// Package dashboard computes the admin and client dashboards (SPEC-0010
// D14, D24, D31, D50; P-BASE-08).
//
// Every admin widget declares its permission (permissions.OperationWidgets
// of getAdminDashboard): a widget with node_filter is counted in SQL with
// that permission's node scope (authz.NodeFilterSQL, D27); every other
// widget needs its permission unrestricted. A widget the caller may not see
// is absent, never zeroed. A caller without any admin grant is refused. The
// client dashboard counts only the servers the caller can see, through the
// same visibility as listServers; admin rights add nothing there.
package dashboard

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin/health"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/servers"
)

// ErrNoAdmin refuses a caller without any admin grant (403 forbidden).
var ErrNoAdmin = errors.New("dashboard: no admin grant")

// ServerCounts is ServerStateCounts: every server is in exactly one state
// bucket (suspended first, then installing, then its runtime state).
type ServerCounts struct {
	Total, Running, Starting, Stopping, Offline, Unknown, Installing, Suspended int64
}

// NodeCounts is DashboardNodeCounts.
type NodeCounts struct{ Online, Total int64 }

// UserCounts is DashboardUserCounts.
type UserCounts struct{ Total, Suspended int64 }

// HealthBadge is DashboardHealth.
type HealthBadge struct {
	Status      health.Status
	FailedCount int
	Stale       bool
}

// HelpLink is DashboardHelpLink.
type HelpLink struct{ LabelKey, URL string }

// HelpLinks are the static help links (D14); their labels are keys of the
// SPA's catalog.
var HelpLinks = []HelpLink{
	{LabelKey: "dashboard.help.documentation", URL: "https://github.com/halvo/halvo#readme"},
	{LabelKey: "dashboard.help.issues", URL: "https://github.com/halvo/halvo/issues"},
	{LabelKey: "dashboard.help.security", URL: "https://github.com/halvo/halvo/security/policy"},
}

// Admin is the admin dashboard; nil pointers are absent widgets.
type Admin struct {
	PanelVersion           string
	HelpLinks              []HelpLink
	Nodes                  *NodeCounts
	Servers                *ServerCounts
	Users                  *UserCounts
	AdminsWithoutMfa       *int64
	Health                 *HealthBadge
	OnboardingNodes        *bool
	OnboardingEggs         *bool
	OnboardingBackupTarget *bool
	OnboardingMail         *bool
}

// Service reads the dashboards.
type Service struct {
	Pool         *pgxpool.Pool
	Clock        clock.Clock
	Authz        *authz.Authorizer
	Servers      *servers.Service
	Health       *health.Service
	PanelVersion string
	// MailConfigured and AdminsWithoutFactor are the SPEC-0008 mail check
	// and auth.Admin.AdminsWithoutFactor (D50).
	MailConfigured      func(ctx context.Context) (bool, error)
	AdminsWithoutFactor func(ctx context.Context) (int, error)
}

func (s *Service) now() time.Time {
	if s.Clock == nil {
		return time.Now()
	}
	return s.Clock.Now()
}

// ServerCountsSQL counts servers by state; %s is the node filter.
const ServerCountsSQL = `SELECT count(*),
	count(*) FILTER (WHERE suspended_at IS NULL AND NOT installing AND runtime_state = 'running'),
	count(*) FILTER (WHERE suspended_at IS NULL AND NOT installing AND runtime_state = 'starting'),
	count(*) FILTER (WHERE suspended_at IS NULL AND NOT installing AND runtime_state = 'stopping'),
	count(*) FILTER (WHERE suspended_at IS NULL AND NOT installing AND runtime_state = 'offline'),
	count(*) FILTER (WHERE suspended_at IS NULL AND NOT installing AND runtime_state = 'unknown'),
	count(*) FILTER (WHERE suspended_at IS NULL AND installing),
	count(*) FILTER (WHERE suspended_at IS NOT NULL)
	FROM (SELECT runtime_state, suspended_at,
		(provisioning = 'pending' OR install_state IN ('pending', 'running')) AS installing
		FROM servers.servers WHERE %s) s`

// NodeCountsSQL counts enrolled nodes and the online ones (infra.Node
// Online: seen within OnlineWindow on the panel's or the previous contract
// version, SPEC-0012 D41); %s is the node filter on id.
const NodeCountsSQL = `SELECT count(*),
	count(*) FILTER (WHERE enrollment_epoch > 0 AND last_seen_at > $%d AND contract_version = ANY($%d::text[]))
	FROM infra.nodes WHERE %s`

// UserCountsSQL counts accounts and suspended accounts.
const UserCountsSQL = `SELECT count(*), count(*) FILTER (WHERE suspended_at IS NOT NULL) FROM auth.users`

// Admin computes the admin dashboard for subj (D14, D31).
func (s *Service) Admin(ctx context.Context, subj authz.Subject) (Admin, error) {
	g, err := s.Authz.AdminGrants(ctx, subj)
	if err != nil {
		return Admin{}, err
	}
	if !g.Root() && len(g.Permissions()) == 0 {
		return Admin{}, ErrNoAdmin
	}
	out := Admin{PanelVersion: s.PanelVersion, HelpLinks: HelpLinks}
	all := func(p permissions.Permission) bool { return g.Nodes(p).All }
	for _, w := range permissions.OperationWidgets("getAdminDashboard") {
		scope := g.Nodes(w.Permission)
		if scope.Empty() || (!w.NodeFilter && !scope.All) {
			continue
		}
		switch w.Property {
		case "nodes":
			n, err := s.nodeCounts(ctx, scope)
			if err != nil {
				return Admin{}, err
			}
			out.Nodes = &n
		case "servers":
			c, err := s.serverCounts(ctx, scope)
			if err != nil {
				return Admin{}, err
			}
			out.Servers = &c
		}
	}
	if all(permissions.AdminUsersRead) {
		var u UserCounts
		if err := s.Pool.QueryRow(ctx, UserCountsSQL).Scan(&u.Total, &u.Suspended); err != nil {
			return Admin{}, fmt.Errorf("dashboard: users: %w", err)
		}
		out.Users = &u
		n, err := s.AdminsWithoutFactor(ctx)
		if err != nil {
			return Admin{}, err
		}
		v := int64(n)
		out.AdminsWithoutMfa = &v
	}
	if all(permissions.AdminHealthRead) {
		rep, err := s.Health.Report(ctx)
		if err != nil {
			return Admin{}, err
		}
		out.Health = &HealthBadge{Status: rep.Status, FailedCount: rep.FailedCount, Stale: rep.Stale}
	}
	if all(permissions.AdminNodesManage) {
		v, err := s.none(ctx, `SELECT NOT EXISTS (SELECT 1 FROM infra.nodes)`)
		if err != nil {
			return Admin{}, err
		}
		out.OnboardingNodes = &v
	}
	if all(permissions.AdminEggsManage) {
		v, err := s.none(ctx, `SELECT NOT EXISTS (SELECT 1 FROM eggs.eggs)`)
		if err != nil {
			return Admin{}, err
		}
		out.OnboardingEggs = &v
	}
	if all(permissions.AdminSettingsRead) {
		v, err := s.none(ctx, `SELECT NOT EXISTS (SELECT 1 FROM backups.targets)`)
		if err != nil {
			return Admin{}, err
		}
		out.OnboardingBackupTarget = &v
		configured, err := s.MailConfigured(ctx)
		if err != nil {
			return Admin{}, err
		}
		noMail := !configured
		out.OnboardingMail = &noMail
	}
	return out, nil
}

func (s *Service) none(ctx context.Context, query string) (bool, error) {
	var v bool
	if err := s.Pool.QueryRow(ctx, query).Scan(&v); err != nil {
		return false, fmt.Errorf("dashboard: onboarding: %w", err)
	}
	return v, nil
}

func (s *Service) serverCounts(ctx context.Context, scope authz.NodeScope) (ServerCounts, error) {
	where, args := authz.NodeFilterSQL(scope, "node_id")
	var c ServerCounts
	if err := s.Pool.QueryRow(ctx, fmt.Sprintf(ServerCountsSQL, where), args...).Scan(
		&c.Total, &c.Running, &c.Starting, &c.Stopping, &c.Offline, &c.Unknown, &c.Installing, &c.Suspended); err != nil {
		return ServerCounts{}, fmt.Errorf("dashboard: servers: %w", err)
	}
	return c, nil
}

func (s *Service) nodeCounts(ctx context.Context, scope authz.NodeScope) (NodeCounts, error) {
	where, args := authz.NodeFilterSQL(scope, "id", 3)
	args = append([]any{s.now().Add(-infra.OnlineWindow), []string{infra.ContractVersion, infra.PreviousContractVersion}}, args...)
	var n NodeCounts
	if err := s.Pool.QueryRow(ctx, fmt.Sprintf(NodeCountsSQL, 1, 2, where), args...).Scan(&n.Total, &n.Online); err != nil {
		return NodeCounts{}, fmt.Errorf("dashboard: nodes: %w", err)
	}
	return n, nil
}

// pageSize is the page of the client count walk (listServers' maximum).
const pageSize = 100

// Client counts the caller's visible servers (listServers' visibility:
// owner or subuser with server.details.read on the server's state; for an
// account key its scopes ∩ the user's grants). It walks the pages of
// servers.ListStates, the same visibility without the per-server view of
// listServers, so a page costs a fixed number of queries (TASK-0228,
// PANEL-05).
func (s *Service) Client(ctx context.Context, subj authz.Subject) (ServerCounts, error) {
	var c ServerCounts
	after := ""
	for {
		list, next, err := s.Servers.ListStates(ctx, subj, after, pageSize)
		if err != nil {
			return ServerCounts{}, err
		}
		for _, srv := range list {
			c.add(srv.SuspendedAt != nil, srv.Provisioning == "pending" || srv.InstallState == "pending" || srv.InstallState == "running", srv.RuntimeState)
		}
		if next == "" {
			return c, nil
		}
		after = next
	}
}

func (c *ServerCounts) add(suspended, installing bool, state string) {
	c.Total++
	switch {
	case suspended:
		c.Suspended++
	case installing:
		c.Installing++
	case state == "running":
		c.Running++
	case state == "starting":
		c.Starting++
	case state == "stopping":
		c.Stopping++
	case state == "offline":
		c.Offline++
	default:
		c.Unknown++
	}
}
