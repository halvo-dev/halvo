package app

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/panel/webhooks"
	"github.com/halvo/halvo/internal/shared/secret"
)

// CLIActivity is the activity wiring of a CLI command (SPEC-0008 D5, D57;
// TASK-0072): a Recorder with the same mail and webhook outbox writers
// and the same auth mailer as New, so an event recorded by `halvo user
// create` or `halvo recovery` queues its mails and webhook deliveries like
// one recorded by serve. It starts no jobs: serve delivers the queued rows.
type CLIActivity struct {
	Recorder *activity.Recorder
	Mailer   auth.AuthMailer
}

// NewCLIActivity wires the Recorder of a CLI command and ensures the
// activity partitions of D40, as New does: a CLI command may run before
// serve ever started (the first admin of a fresh install). master encrypts
// the auth mail payloads (D35); a command that queues no auth mail may
// pass a zero master.
func NewCLIActivity(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, master secret.Secret, env settings.Env, logger *slog.Logger) (CLIActivity, error) {
	if clk == nil {
		clk = clock.System{}
	}
	r := activity.NewRecorder(clk)
	st, err := settings.New(pool, clk, master, env, r)
	if err != nil {
		return CLIActivity{}, err
	}
	outbox := &mail.Outbox{Clock: clk, Master: master, Settings: st}
	notifications := &mail.Notifications{Pool: pool, Clock: clk}
	if err := r.RegisterOutbox(activity.OutboxMail, &mail.Notifier{Outbox: outbox, Settings: st, Allow: notifications.Allow}); err != nil {
		return CLIActivity{}, err
	}
	if err := r.RegisterOutbox(activity.OutboxWebhooks, &webhooks.Outbox{Clock: clk, Settings: st}); err != nil {
		return CLIActivity{}, err
	}
	intSetting := func(ctx context.Context, q db.DBTX, k gensettings.Key) (int64, error) { return st.Int(ctx, q, k) }
	m := &activity.Maintenance{Pool: pool, Clock: clk, Logger: logger, Setting: intSetting}
	if _, err := m.EnsurePartitions(ctx); err != nil {
		return CLIActivity{}, err
	}
	return CLIActivity{Recorder: r, Mailer: authMailer{outbox: outbox, settings: st}}, nil
}
