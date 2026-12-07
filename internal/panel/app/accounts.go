package app

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/clock"
)

// cliPanelURL satisfies infra's required panel URL for the account
// commands; they never build a URL from it (only the node list of the
// revocation log is read).
var cliPanelURL = &url.URL{Scheme: "http", Host: "localhost"}

// NewAccounts returns the auth service with the revocation log wired, for
// the CLI's account commands (`halvo user set-password`, SPEC-0005 D17,
// P-BASE-10): a password set this way revokes like a password change
// (SPEC-0003 § Behavior 6.1). The revocation deliveries are River jobs
// inserted in the same transaction; the running panel's workers send them
// (no worker runs here).
func NewAccounts(pool *pgxpool.Pool, clk clock.Clock, hasher auth.Hasher, logger *slog.Logger) (*auth.Service, error) {
	if pool == nil {
		return nil, errors.New("app: pool is required")
	}
	if clk == nil {
		clk = clock.System{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	svc, err := auth.NewService(pool, clk, hasher, logger)
	if err != nil {
		return nil, err
	}
	nodes, err := infra.NewService(pool, clk, logger, infra.Config{PanelURL: cliPanelURL})
	if err != nil {
		return nil, err
	}
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Logger: logger})
	if err != nil {
		return nil, fmt.Errorf("app: river: %w", err)
	}
	revoker, err := authz.NewRevoker(authz.RevokerDeps{Pool: pool, Clock: clk, Logger: logger,
		Inserter: &riverInserter{client: client}, Nodes: nodes})
	if err != nil {
		return nil, err
	}
	svc.SetRevoker(revoker)
	return svc, nil
}
