package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/version"
)

// The SPEC-0010 admin commands (D15, D38, D41, D50; P-BASE-10; TASK-0092):
// `halvo user list|delete|set-root`, `halvo node list|create|token`,
// `halvo server power` and `halvo info` (its health summary is
// TASK-0093's; `halvo user disable-mfa` is SPEC-0009 TASK-0086's).
//
// They run locally with database access, which is full trust: no session,
// no grant check; every change goes through the same services the API
// uses, so the auth owner's root guard (`set-root --off`, `delete`; 409
// last_root_admin), the server state gates and the activity events apply.
// Their events carry the actor system (D41); the OS user name is logged
// with every change.

// adminCommandUsage are the usage lines of the admin commands.
const adminCommandUsage = `  halvo user list [--query PREFIX] [--suspended] [--root-admin] [--dev]
  halvo user delete [--dev] EMAIL|USERNAME
  halvo user set-root [--off] [--dev] EMAIL|USERNAME
  halvo node list [--json] [--dev]
  halvo node create --name NAME --public-url URL [--dev]   (prints the enrollment token once)
  halvo node token [--dev] NODE_ID   (a new enrollment token; earlier unused ones end)
  halvo server power --node NODE_ID [--node NODE_ID...] --action start|stop|restart|kill (--all | SERVER_ID...) [--dev]
  halvo info [--dev]
`

// withPanel opens the database and wires the panel services as serve does,
// without workers (the queued jobs and mails run in serve), and calls fn.
func withPanel(ctx context.Context, cfg config.Admin, std IO, logger *slog.Logger, fn func(a *app.App) error) error {
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	master, err := keys.LoadMasterKey(cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	signing, err := keys.LoadSigning(ctx, pool, cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	a, err := app.New(app.Options{Pool: pool, Clock: std.Clock, Logger: logger, PublicURL: cfg.PublicURL, Dev: cfg.Dev,
		Signing: signing, Master: master, Hasher: std.Hasher, Env: settings.Env(std.Env)})
	if err != nil {
		return err
	}
	return fn(a)
}

// parseAdmin parses an admin command's flags (extra registers its own)
// and returns the settings and the positional arguments.
func parseAdmin(name string, args []string, std IO, extra func(fs *flag.FlagSet)) (config.Admin, []string, error) {
	fs := flagSet(name, std)
	shared := config.NewAdminFlags(fs)
	if extra != nil {
		extra(fs)
	}
	if err := fs.Parse(args); err != nil {
		return config.Admin{}, nil, err
	}
	cfg, err := shared.Finish(std.Env)
	return cfg, fs.Args(), err
}

// oneArg requires exactly one positional argument.
func oneArg(rest []string, what string) (string, error) {
	if len(rest) != 1 {
		return "", fmt.Errorf("exactly one %s is required", what)
	}
	return rest[0], nil
}

// cliError turns a service problem into a short message for the terminal.
func cliError(err error) error {
	var pe *problem.Error
	if errors.As(err, &pe) {
		if pe.Detail != "" {
			return fmt.Errorf("%s: %s", pe.Code, pe.Detail)
		}
		return errors.New(string(pe.Code))
	}
	return err
}

func runUserList(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	var query string
	var suspended, root bool
	cfg, rest, err := parseAdmin("user list", args, std, func(fs *flag.FlagSet) {
		fs.StringVar(&query, "query", "", "username or email prefix (at least 2 characters)")
		fs.BoolVar(&suspended, "suspended", false, "only suspended users")
		fs.BoolVar(&root, "root-admin", false, "only root admins")
	})
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments %q", rest)
	}
	return withPanel(ctx, cfg, std, logger, func(a *app.App) error {
		f := admin.ListFilter{Query: query}
		if suspended {
			f.Suspended = &suspended
		}
		if root {
			f.RootAdmin = &root
		}
		tw := tabwriter.NewWriter(std.Stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ID\tUSERNAME\tEMAIL\tROOT\tSUSPENDED\tSETUP PENDING\tROLES")
		limit := 100
		for {
			f.Limit = &limit
			list, next, err := a.AdminUsers.SystemList(ctx, f)
			if err != nil {
				return cliError(err)
			}
			for _, u := range list {
				roles := make([]string, 0, len(u.Roles))
				for _, r := range u.Roles {
					roles = append(roles, r.Name)
				}
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%t\t%t\t%t\t%s\n", u.ID, u.Username, u.Email, u.RootAdmin, u.Suspended, u.SetupPending, strings.Join(roles, ", "))
			}
			if next == nil {
				return tw.Flush()
			}
			f.Cursor = next
		}
	})
}

func runUserDelete(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, rest, err := parseAdmin("user delete", args, std, nil)
	if err != nil {
		return err
	}
	who, err := oneArg(rest, "email or username")
	if err != nil {
		return err
	}
	return withPanel(ctx, cfg, std, logger, func(a *app.App) error {
		id, err := a.AdminUsers.SystemFind(ctx, who)
		if err != nil {
			return cliError(err)
		}
		if err := a.Auth.Admin().Delete(ctx, auth.SystemAdmin(), id); err != nil {
			return cliError(err)
		}
		logger.Info("user deleted by halvo user delete", "user_id", id, "os_user", osUser(std))
		_, _ = fmt.Fprintln(std.Stdout, "user deleted")
		return nil
	})
}

func runUserSetRoot(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	var off bool
	cfg, rest, err := parseAdmin("user set-root", args, std, func(fs *flag.FlagSet) {
		fs.BoolVar(&off, "off", false, "revoke the root flag instead of granting it")
	})
	if err != nil {
		return err
	}
	who, err := oneArg(rest, "email or username")
	if err != nil {
		return err
	}
	return withPanel(ctx, cfg, std, logger, func(a *app.App) error {
		id, err := a.AdminUsers.SystemFind(ctx, who)
		if err != nil {
			return cliError(err)
		}
		changed, err := a.Auth.Admin().SetRoot(ctx, auth.SystemAdmin(), id, !off)
		if err != nil {
			return cliError(err)
		}
		state := map[bool]string{true: "root admin", false: "not a root admin"}[!off]
		if !changed {
			_, _ = fmt.Fprintf(std.Stdout, "unchanged: the user is %s\n", state)
			return nil
		}
		logger.Info("root flag changed by halvo user set-root", "user_id", id, "root_admin", !off, "os_user", osUser(std))
		_, _ = fmt.Fprintf(std.Stdout, "the user is now %s\n", state)
		return nil
	})
}

// nodeListJSON is the output of `halvo node list --json`. Scripts read it:
// fields are only added, never renamed or removed.
type nodeListJSON struct {
	Nodes []nodeJSON `json:"nodes"`
}

type nodeJSON struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	PublicURL string `json:"public_url"`
	Public    bool   `json:"public"`
	Status    string `json:"status"`
	// DaemonVersion is null until the node connected once.
	DaemonVersion *string `json:"daemon_version"`
}

func runNodeList(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	var asJSON bool
	cfg, rest, err := parseAdmin("node list", args, std, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print JSON for scripts")
	})
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments %q", rest)
	}
	return withPanel(ctx, cfg, std, logger, func(a *app.App) error {
		now := a.Auth.Now()
		out := nodeListJSON{Nodes: []nodeJSON{}}
		after := ""
		for {
			nodes, err := a.Infra.ListNodesIn(ctx, authz.AllNodes(), after, 100)
			if err != nil {
				return err
			}
			for _, n := range nodes {
				out.Nodes = append(out.Nodes, nodeJSON{ID: n.ID, Name: n.Name, PublicURL: n.PublicURL, Public: n.Profile.Public,
					Status: n.Status(now), DaemonVersion: n.DaemonVersion})
			}
			if len(nodes) < 100 {
				break
			}
			after = nodes[len(nodes)-1].ID
		}
		if asJSON {
			enc := json.NewEncoder(std.Stdout)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", "  ")
			return enc.Encode(out)
		}
		tw := tabwriter.NewWriter(std.Stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ID\tNAME\tPUBLIC URL\tSTATUS\tDAEMON")
		for _, n := range out.Nodes {
			daemon := "-"
			if n.DaemonVersion != nil {
				daemon = *n.DaemonVersion
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", n.ID, n.Name, n.PublicURL, n.Status, daemon)
		}
		return tw.Flush()
	})
}

func runNodeCreate(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	var name, publicURL string
	cfg, rest, err := parseAdmin("node create", args, std, func(fs *flag.FlagSet) {
		fs.StringVar(&name, "name", "", "node name")
		fs.StringVar(&publicURL, "public-url", "", "the node's public URL (https://…)")
	})
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments %q", rest)
	}
	if name == "" || publicURL == "" {
		return errors.New("--name and --public-url are required")
	}
	return withPanel(ctx, cfg, std, logger, func(a *app.App) error {
		node, enr, err := a.Infra.CreateNode(ctx, name, publicURL)
		if err != nil {
			return cliError(err)
		}
		logger.Info("node created by halvo node create", "node_id", node.ID, "os_user", osUser(std))
		_, _ = fmt.Fprintf(std.Stdout, "node_id: %s\n", node.ID)
		printEnrollment(std, enr)
		return nil
	})
}

func runNodeToken(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, rest, err := parseAdmin("node token", args, std, nil)
	if err != nil {
		return err
	}
	nodeID, err := oneArg(rest, "node ID")
	if err != nil {
		return err
	}
	return withPanel(ctx, cfg, std, logger, func(a *app.App) error {
		enr, err := a.Infra.IssueEnrollmentToken(ctx, nodeID)
		if err != nil {
			return cliError(err)
		}
		logger.Info("enrollment token issued by halvo node token", "node_id", nodeID, "os_user", osUser(std))
		printEnrollment(std, enr)
		return nil
	})
}

// printEnrollment shows the enrollment token and command once, on stdout
// only (never logged, S-13), as the API response does.
func printEnrollment(std IO, enr infra.Enrollment) {
	_, _ = io.WriteString(std.Stdout, "enrollment_token: "+enr.Token.Reveal()+"\n")
	_, _ = io.WriteString(std.Stdout, "expires_at: "+enr.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z")+"\n")
	_, _ = io.WriteString(std.Stdout, "command: "+enr.Command.Reveal()+"\n")
}

// ErrPowerFailed reports a bulk power run in which a server's command was
// refused (each one is printed).
var ErrPowerFailed = errors.New("the power action was refused for at least one server")

// nodeIDs is the repeatable --node flag of `halvo server power`.
type nodeIDs []string

func (n *nodeIDs) String() string { return strings.Join(*n, ",") }

func (n *nodeIDs) Set(v string) error {
	if !ids.Valid(ids.Node, v) {
		return errors.New("not a node ID")
	}
	if !slices.Contains(*n, v) {
		*n = append(*n, v)
	}
	return nil
}

func runServerPower(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	var nodes nodeIDs
	var action string
	var all bool
	cfg, rest, err := parseAdmin("server power", args, std, func(fs *flag.FlagSet) {
		fs.Var(&nodes, "node", "the node whose servers get the action; repeat it for several nodes")
		fs.StringVar(&action, "action", "", "start, stop, restart or kill")
		fs.BoolVar(&all, "all", false, "every server of the nodes")
	})
	if err != nil {
		return err
	}
	if len(nodes) == 0 {
		return errors.New("--node needs a node ID")
	}
	if _, ok := servers.PowerPermission(action); !ok {
		return errors.New("--action must be start, stop, restart or kill")
	}
	if all == (len(rest) > 0) {
		return errors.New("name the servers or pass --all, not both")
	}
	return withPanel(ctx, cfg, std, logger, func(a *app.App) error {
		// Every node and server is resolved before the first command.
		var targets []string
		for _, nodeID := range nodes {
			list, err := a.Servers.SystemNodeServers(ctx, nodeID)
			if err != nil {
				return fmt.Errorf("node %s: %w", nodeID, cliError(err))
			}
			for _, s := range list {
				targets = append(targets, s.ID)
			}
		}
		if !all {
			for _, id := range rest {
				if !slices.Contains(targets, id) {
					return fmt.Errorf("%s is no server of node %s", id, strings.Join(nodes, " or "))
				}
			}
			targets = rest
		}
		failed := 0
		for _, id := range targets {
			cmd, err := a.Servers.SystemPower(ctx, id, action)
			if err != nil {
				failed++
				_, _ = fmt.Fprintf(std.Stdout, "%s\trefused\t%s\n", id, cliError(err))
				continue
			}
			_, _ = fmt.Fprintf(std.Stdout, "%s\tqueued\t%s\n", id, cmd)
		}
		logger.Info("power action queued by halvo server power", "node_ids", []string(nodes), "action", action,
			"servers", len(targets), "refused", failed, "os_user", osUser(std))
		if failed > 0 {
			return ErrPowerFailed
		}
		return nil
	})
}

func runInfo(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, rest, err := parseAdmin("info", args, std, nil)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments %q", rest)
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	var dbVersion string
	var migration int64
	if err := pool.QueryRow(ctx, `SELECT current_setting('server_version')`).Scan(&dbVersion); err != nil {
		return err
	}
	if err := pool.QueryRow(ctx, `SELECT coalesce(max(version_id), 0) FROM platform_goose_version WHERE is_applied`).Scan(&migration); err != nil {
		return err
	}
	var nodes, servers, users int64
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM infra.nodes), (SELECT count(*) FROM servers.servers WHERE deletion_state IS DISTINCT FROM 'forced'), (SELECT count(*) FROM auth.users)`).Scan(&nodes, &servers, &users); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(std.Stdout, "panel: %s\ndatabase: PostgreSQL %s, migration %d\nnodes: %d\nservers: %d\nusers: %d\n",
		version.String("halvo"), dbVersion, migration, nodes, servers, users)
	rows, err := pool.Query(ctx, `SELECT state::text, count(*) FROM river_job GROUP BY state ORDER BY state`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var state string
		var n int64
		if err := rows.Scan(&state, &n); err != nil {
			return err
		}
		parts = append(parts, fmt.Sprintf("%s %d", state, n))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(parts) == 0 {
		parts = []string{"empty"}
	}
	_, _ = fmt.Fprintf(std.Stdout, "job queue: %s\n", strings.Join(parts, ", "))
	// SPEC-0010 D50 (TASK-0093): the health part, the summary line of
	// `halvo health` (info itself exits 0 whatever the status).
	_, err = writeHealthSummary(ctx, pool, std.Clock, std.Stdout, false)
	return err
}
