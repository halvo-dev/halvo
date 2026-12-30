// Package app is the panel's composition root: it wires the modules
// together for `halvo serve` and for integration tests.
package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	activityhttp "github.com/halvo/halvo/internal/panel/activity/http"
	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	authzjobs "github.com/halvo/halvo/internal/panel/authz/jobs"
	"github.com/halvo/halvo/internal/panel/backups"
	backupshttp "github.com/halvo/halvo/internal/panel/backups/http"
	"github.com/halvo/halvo/internal/panel/compat"
	"github.com/halvo/halvo/internal/panel/compat/bridge"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	databaseshttp "github.com/halvo/halvo/internal/panel/databases/http"
	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/panel/eggs"
	eggshttp "github.com/halvo/halvo/internal/panel/eggs/http"
	eggsjobs "github.com/halvo/halvo/internal/panel/eggs/jobs"
	"github.com/halvo/halvo/internal/panel/httpapi"
	"github.com/halvo/halvo/internal/panel/infra"
	infrahttp "github.com/halvo/halvo/internal/panel/infra/http"
	"github.com/halvo/halvo/internal/panel/linktokens"
	"github.com/halvo/halvo/internal/panel/mail"
	mailhttp "github.com/halvo/halvo/internal/panel/mail/http"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/notifications"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/logupload"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	platformstore "github.com/halvo/halvo/internal/panel/platform/store"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/platform/upload"
	"github.com/halvo/halvo/internal/panel/profile/avatars"
	profilehttp "github.com/halvo/halvo/internal/panel/profile/http"
	"github.com/halvo/halvo/internal/panel/schedules"
	scheduleshttp "github.com/halvo/halvo/internal/panel/schedules/http"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/panel/servers/jobs"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/panel/setup"
	"github.com/halvo/halvo/internal/panel/telemetry"
	"github.com/halvo/halvo/internal/panel/webhooks"
	webhookshttp "github.com/halvo/halvo/internal/panel/webhooks/http"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
	"github.com/halvo/halvo/internal/shared/version"
)

// Options configure the panel.
type Options struct {
	PanelListeners []string // Actual bound listeners; required for database-host egress.
	Master         secret.Secret
	BackupRuntime  backups.RuntimeOptions
	BackupRunner   backups.Runner
	BackupGateway  backups.Gateway
	BackupRecovery backups.RecoveryCrypto
	BackupBackend  backups.Backend
	Pool           *pgxpool.Pool
	Clock          clock.Clock
	Logger         *slog.Logger
	PublicURL      *url.URL
	Dev            bool
	Signing        *keys.SigningKey
	// Hasher and Grants default to Argon2id and the M3 grant model
	// (authz.NewGrants, SPEC-0005 D15); tests inject counting hashers and
	// fake grant sets.
	Hasher auth.Hasher
	Grants authz.GrantSource
	// Registry defaults to the in-process connection registry.
	Registry nodelink.Registry
	// UI defaults to the embedded SPA.
	UI fs.FS
	// Workers sets the River worker count; 0 makes an insert-only client
	// (tests run jobs directly).
	Workers int
	// Heartbeat overrides the NodeLink heartbeat interval (tests).
	Heartbeat time.Duration
	// EggFetch configures the URL import client and the icon fetch client
	// (tests inject a resolver, a dialer and root CAs). Both are always
	// safehttp.NewPublic clients with at most 3 redirects (SPEC-0002 D27,
	// TASK-0571).
	EggFetch safehttp.PublicConfig
	// Integrations configures the client of the paste target and of telemetry
	// (tests inject a resolver, a dialer and root CAs). Its bounds and rules
	// stay the same (SPEC-0010 D56, TASK-0543).
	Integrations safehttp.PublicConfig
	// StateDir is a directory of the panel that survives an update and is not
	// part of a database dump (config.StateDir). Telemetry keeps its consent
	// there and cannot be turned on without it.
	StateDir string
	// Resolver resolves allocation hostnames (SPEC-0005 D2; tests inject a
	// fake); nil uses the system resolver.
	Resolver infra.Resolver
	// Wait is the response-floor wait of subuser creates (SPEC-0005 D52)
	// and of the password reset and setup resend requests (SPEC-0008 D16,
	// D47); nil uses a timer, tests record it instead of sleeping.
	Wait func(ctx context.Context, d time.Duration) error
	// Env is the process environment of the settings locks (SPEC-0008
	// D11, D20: HALVO_* values lock their key); nil locks nothing.
	Env settings.Env
	// SessionRate is the per-user session request limit per minute
	// (SPEC-0009 D19); nil reads api.rate_limit.session. A result of 0
	// counts nothing (test panels: thousands of requests per user on a
	// manual clock that never ends a minute; the setting's minimum is 1).
	SessionRate func(ctx context.Context) (int, error)
	// Admin are the SPEC-0010 health, log and dashboard options
	// (TASK-0093, admin.go).
	Admin AdminOptions
	// TASK-0116 (SPEC-0012 D24, D35): EggIndexChecker verifies egg index
	// signatures (nil uses the built-in release keys: without them every
	// source is unsigned); SetupTLS decides whether a request arrived over
	// TLS (nil: platformhttp.RequestTLS; tests of a plain HTTP panel).
	EggIndexChecker eggindex.Checker
	SetupTLS        func(*http.Request) bool
	// Updates configures the SPEC-0012 self-update (TASK-0114).
	Updates UpdateOptions
}

// EggFetchRedirects is the redirect limit of URL imports (D27).
const EggFetchRedirects = 3

// App is the wired panel.
type App struct {
	Schedules *schedules.Service
	Backups   *backups.Service
	// LinkTokens makes single-use links (SPEC-0016 D27, TASK-0615).
	LinkTokens *linktokens.Service
	Handler    http.Handler
	River      *river.Client[pgx.Tx]
	Jobs       *Jobs
	Auth       *auth.Service
	Authz      *authz.Authorizer
	Revoker    *authz.Revoker
	Subusers   *authz.Subusers
	// Roles is the admin role writer (SPEC-0010 D1–D6, TASK-0091).
	Roles *authz.Roles
	// AdminUsers and Branding are the SPEC-0010 admin module (TASK-0092).
	AdminUsers *admin.Users
	Avatars    *avatars.Service
	Branding   *admin.Branding
	// uploads reads the pictures of servers, eggs, users and the branding, and
	// fonts.
	uploads *upload.Reader
	Infra   *infra.Service
	Servers *servers.Service
	Eggs    *eggs.Service
	// Setup and EggIndex are the SPEC-0012 setup wizard and egg index
	// (TASK-0116).
	Setup     *setup.Service
	EggIndex  *eggindex.Service
	Databases *databases.Service
	NodeLink  *nodelink.Handler
	Registry  nodelink.Registry

	NodeSettings *nodesettings.Service

	// SPEC-0008 (TASK-0068): the only activity writer (D57), the settings
	// store (D20), partition maintenance and retention (D8, D55) and the mail
	// outbox write API (D57).
	Recorder            *activity.Recorder
	Settings            *settings.Service
	ActivityMaintenance *activity.Maintenance
	Mail                *mail.Outbox
	// MailDelivery sends the outbox through SMTP (TASK-0070, D11–D19, D41).
	MailDelivery *mail.Delivery
	// Notifications are the per-user server notification settings and the
	// mail OutboxWriter's per-user check (SPEC-0008 D14, TASK-0072).
	Notifications *mail.Notifications

	// SPEC-0008 (TASK-0071): webhook CRUD, the webhook OutboxWriter and
	// delivery (D21-D27, D57).
	Webhooks         *webhooks.Service
	WebhookDeliverer *webhooks.Deliverer

	// SPEC-0010 (TASK-0093): health checks, dashboards and panel logs.
	Admin AdminServices

	// Updates is the SPEC-0012 self-update (TASK-0114).
	Updates *updates.Service

	// Uploads and Telemetry are the SPEC-0010 integrations that send data of
	// the instance (TASK-0543, integrations.go).
	Uploads   *logupload.Service
	Telemetry *telemetry.Service

	// InApp are the SPEC-0013 in-app notifications and banners (TASK-0123).
	InApp *notifications.Service
}

// riverInserter adapts the River client (bound after construction, since
// the workers need the services first).
type riverInserter struct{ client *river.Client[pgx.Tx] }

func (r *riverInserter) InsertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error {
	if r.client == nil {
		return errors.New("app: River client not ready")
	}
	_, err := r.client.InsertTx(ctx, tx, args, opts)
	return err
}

// MaintenanceArgs is the periodic pruning job.
type MaintenanceArgs struct{}

// Kind implements river.JobArgs.
func (MaintenanceArgs) Kind() string { return "platform.maintenance" }

type maintenanceWorker struct {
	river.WorkerDefaults[MaintenanceArgs]
	app *App
	clk clock.Clock
	db  *pgxpool.Pool
}

func (w *maintenanceWorker) Work(ctx context.Context, _ *river.Job[MaintenanceArgs]) error {
	return w.app.Prune(ctx, w.db, w.clk)
}

// Prune deletes expired sessions, stale lockout and rate counters, expired
// assertion jti records, expired link tokens and expired tickets of the console
// bridge.
func (a *App) Prune(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock) error {
	if err := a.Auth.Prune(ctx); err != nil {
		return err
	}
	if err := a.NodeLink.Prune(ctx); err != nil {
		return err
	}
	if _, err := platformstore.New(pool).PruneRateCounters(ctx, clk.Now().Add(-time.Hour)); err != nil {
		return err
	}
	if err := ratelimit.PruneBuckets(ctx, pool, clk.Now().Add(-time.Hour)); err != nil {
		return err
	}
	if err := a.LinkTokens.Prune(ctx); err != nil {
		return err
	}
	if err := bridge.PruneTickets(ctx, pool, clk.Now()); err != nil {
		return err
	}
	return a.Servers.PruneResourceHistory(ctx)
}

// New wires the panel.
func New(o Options) (*App, error) {
	if o.Pool == nil || o.Signing == nil {
		return nil, errors.New("app: pool and signing key are required")
	}
	if o.Clock == nil {
		o.Clock = clock.System{}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Registry == nil {
		o.Registry = nodelink.NewMemRegistry()
	}
	a := &App{Registry: o.Registry}
	var err error
	a.Recorder = activity.NewRecorder(o.Clock)
	if a.Settings, err = settings.New(o.Pool, o.Clock, o.Master, o.Env, a.Recorder); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if o.Env != nil {
		if err := a.Settings.InitializeUpdateChannel(ctx, o.Env(config.EnvInitialUpdateChannel)); err != nil {
			return nil, fmt.Errorf("app: initialize update channel: %w", err)
		}
	}
	initialURL := o.PublicURL
	if o.PublicURL, err = a.Settings.RequestedPublicURL(ctx, nil, initialURL, o.Dev); err != nil {
		return nil, err
	}
	// Resolve at use time, so CLI and other panel processes see committed
	// changes too. Never keep using a stale origin after a read failure.
	publicURL := func() (*url.URL, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return a.Settings.PublicURL(ctx, nil, initialURL, o.Dev)
	}
	a.Mail = &mail.Outbox{Clock: o.Clock, Master: o.Master, Settings: a.Settings}
	// TASK-0070: SMTP delivery through the stored protection view (D33)
	// and the mail OutboxWriter of the Recorder (D57).
	a.MailDelivery = &mail.Delivery{
		Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Settings: a.Settings, Outbox: a.Mail,
		Renderer: mail.Renderer{PublicURL: o.PublicURL, PublicURLSource: publicURL},
		Transport: &mail.Transport{HeloName: o.PublicURL.Hostname(), Protection: mail.StoredProtectionFrom(o.Pool),
			HeloNameSource: func(ctx context.Context) (string, error) {
				u, err := a.Settings.PublicURL(ctx, nil, initialURL, o.Dev)
				if err != nil {
					return "", err
				}
				return u.Hostname(), nil
			}},
	}
	a.Notifications = &mail.Notifications{Pool: o.Pool, Clock: o.Clock}
	if err := a.Recorder.RegisterOutbox(activity.OutboxMail, &mail.Notifier{Outbox: a.Mail, Settings: a.Settings, Allow: a.Notifications.Allow}); err != nil {
		return nil, err
	}
	// D57 (TASK-0071): the webhook OutboxWriter is registered before
	// anything records.
	if err := a.Recorder.RegisterOutbox(activity.OutboxWebhooks, &webhooks.Outbox{Clock: o.Clock, Settings: a.Settings}); err != nil {
		return nil, err
	}
	// SPEC-0013 D30(3) (TASK-0123): the notification OutboxWriter.
	if err := a.newInApp(o); err != nil {
		return nil, err
	}
	intSetting := func(ctx context.Context, q db.DBTX, k gensettings.Key) (int64, error) {
		return a.Settings.Int(ctx, q, k)
	}
	a.ActivityMaintenance = &activity.Maintenance{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Setting: intSetting}
	// D40: partitions from the oldest retained month to now + 2 months
	// exist before the HTTP server accepts requests (New runs before serve
	// listens); the environment's retention reaches the database first.
	startup, cancelStartup := context.WithTimeout(context.Background(), time.Minute)
	defer cancelStartup()
	if err := a.Settings.SyncEnvironment(startup); err != nil {
		return nil, err
	}
	if _, err := a.ActivityMaintenance.EnsurePartitions(startup); err != nil {
		return nil, err
	}
	// D62: there is no `halvo doctor` yet, so the residual of a
	// single-login install is a startup warning.
	if residual, err := migrations.AppendOnlyResidual(startup, o.Pool); err != nil {
		o.Logger.Warn("Activity append-only check failed", "error", err.Error())
	} else if residual != "" {
		o.Logger.Warn(migrations.ResidualWarning(residual))
	}
	// SPEC-0009 D101: an update of the settings refuses reCAPTCHA without its
	// keys, the environment does not.
	if missing, err := a.Settings.MissingRecaptchaKeys(startup, nil); err != nil {
		return nil, err
	} else if len(missing) > 0 {
		o.Logger.Warn("reCAPTCHA is selected without its keys: the panel refuses every password sign-in until they are set or auth.captcha has another value", "missing", missing)
	}
	if a.Auth, err = auth.NewService(o.Pool, o.Clock, o.Hasher, o.Logger); err != nil {
		return nil, err
	}
	// SPEC-0013 D16, SPEC-0009 D96: a mail's language is the recipient's
	// account language as auth reports it.
	a.Mail.Prefs = a.Auth
	// SPEC-0008 D57: auth records through the activity Recorder and queues
	// its link mails through the mail outbox.
	a.Auth.SetRecorder(a.Recorder)
	a.Auth.SetMailer(authMailer{outbox: a.Mail, settings: a.Settings, mails: mail.AuthMails{Outbox: a.Mail, Prefs: a.Auth}})
	// SPEC-0009 D40, D84 (TASK-0086): a change of auth.mfa_required bumps
	// the auth policy version in the settings transaction, so every
	// session re-evaluates its compliance at its next request.
	a.Settings.SetChangeHook(func(ctx context.Context, tx pgx.Tx, changed []string) error {
		// SPEC-0014 D67(1) (TASK-0136): files.pull_enabled is
		// NodeSettings.pull_disabled of every node, and
		// files.editor_max_bytes its editor_max_bytes (TASK-0691); a change
		// bumps every settings revision in this transaction.
		if slices.Contains(changed, string(gensettings.FilesPullEnabled)) || slices.Contains(changed, string(gensettings.FilesEditorMaxBytes)) {
			if err := nodesettings.BumpAllTx(ctx, tx); err != nil {
				return err
			}
		}
		if !slices.Contains(changed, string(gensettings.AuthMfaRequired)) {
			return nil
		}
		_, err := a.Auth.BumpPolicy(ctx, tx)
		return err
	})
	a.Auth.SetWait(o.Wait)
	// SPEC-0009 D8, D12, D40 (TASK-0081): the MFA enforcement and
	// password-login policy from the settings store.
	a.Auth.SetPolicy(func(ctx context.Context, q db.DBTX) (auth.Policy, error) {
		mfa, err := a.Settings.String(ctx, q, gensettings.AuthMfaRequired)
		if err != nil {
			return auth.Policy{}, err
		}
		pw, err := a.Settings.String(ctx, q, gensettings.AuthPasswordLogin)
		if err != nil {
			return auth.Policy{}, err
		}
		return auth.Policy{MfaRequired: mfa, PasswordLogin: pw != "disabled"}, nil
	})
	// SPEC-0009 D19, D84 (TASK-0084): the per-key request limits from the
	// settings store, read on every key request.
	a.Auth.SetKeyRates(func(ctx context.Context) (auth.KeyRates, error) {
		client, err := a.Settings.Int(ctx, nil, gensettings.ApiRateLimitClient)
		if err != nil {
			return auth.KeyRates{}, err
		}
		application, err := a.Settings.Int(ctx, nil, gensettings.ApiRateLimitApplication)
		if err != nil {
			return auth.KeyRates{}, err
		}
		return auth.KeyRates{Client: int(client), Application: int(application)}, nil
	})
	// SPEC-0009 D2, D54 (TASK-0150): TOTP secrets are envelope-encrypted
	// with the master key; the email-code HMAC key is derived from it.
	a.Auth.SetMasterKey(o.Master)
	// SPEC-0009 D6, D76 (TASK-0082): passkeys are bound to the public URL
	// (RP ID = its host, origin = scheme and host; HTTPS or localhost only).
	a.Auth.SetPublicURL(o.PublicURL)
	a.Auth.SetPublicURLSource(publicURL)
	a.Auth.SetPublicURLInTxSource(func(ctx context.Context, q db.DBTX) (*url.URL, error) {
		return a.Settings.PublicURL(ctx, q, initialURL, o.Dev)
	})
	a.Settings.SetBeforeChangeHook(func(ctx context.Context, tx pgx.Tx, base *genactivity.Event, values map[gensettings.Key]any) error {
		return a.guardPublicOrigin(ctx, tx, base, values, initialURL, o.Dev)
	})
	// SPEC-0009 D15, D48, D59, D71, D78 (TASK-0152): the captcha settings,
	// read on every request (the keys of Turnstile and reCAPTCHA only while
	// auth.captcha is that kind, D101), and the sender of their siteverify
	// requests: a safehttp public client without redirects, used only then.
	// The proof-of-work key is derived from the master key (SetMasterKey).
	a.Auth.SetCaptchaSource(func(ctx context.Context) (auth.CaptchaConfig, error) {
		kind, err := a.Settings.String(ctx, nil, gensettings.AuthCaptcha)
		if err != nil {
			return auth.CaptchaConfig{}, err
		}
		difficulty, err := a.Settings.Int(ctx, nil, gensettings.AuthCaptchaPowDifficulty)
		if err != nil {
			return auth.CaptchaConfig{}, err
		}
		c := auth.CaptchaConfig{Kind: auth.CaptchaKind(kind), Difficulty: int(difficulty)}
		var siteKey, secretKey gensettings.Key
		switch c.Kind {
		case auth.CaptchaTurnstile:
			siteKey, secretKey = gensettings.AuthTurnstileSiteKey, gensettings.AuthTurnstileSecretKey
		case auth.CaptchaRecaptcha:
			siteKey, secretKey = gensettings.AuthRecaptchaSiteKey, gensettings.AuthRecaptchaSecretKey
		default:
			return c, nil
		}
		if c.SiteKey, err = a.Settings.String(ctx, nil, siteKey); err != nil {
			return auth.CaptchaConfig{}, err
		}
		if c.SecretKey, err = a.Settings.Secret(ctx, nil, secretKey); err != nil {
			return auth.CaptchaConfig{}, err
		}
		return c, nil
	})
	siteverify, err := safehttp.NewPublic(safehttp.PublicConfig{})
	if err != nil {
		return nil, err
	}
	a.Auth.SetCaptchaClient(siteverify.Unary())
	grants := o.Grants
	if grants == nil {
		grants = authz.NewGrants(o.Pool).WithLogger(o.Logger)
	}
	a.Authz = authz.New(grants)
	a.Notifications.Authz = a.Authz
	a.Databases = &databases.Service{Pool: o.Pool, Authz: a.Authz, Clock: o.Clock, Master: o.Master, Recorder: a.Recorder}
	a.Databases.BoolSetting = a.Settings.Bool
	a.Databases.TxGrants = func(q db.DBTX) authz.GrantSource {
		if o.Grants != nil {
			return o.Grants
		}
		return authz.NewGrants(q).WithLogger(o.Logger)
	}
	protectionConfig := databases.ProtectedConfig{Listeners: o.PanelListeners, PublicURL: o.PublicURL, DSNEndpoints: []databases.Endpoint{{Host: o.Pool.Config().ConnConfig.Host, Port: o.Pool.Config().ConnConfig.Port}}}
	for _, fallback := range o.Pool.Config().ConnConfig.Fallbacks {
		protectionConfig.DSNEndpoints = append(protectionConfig.DSNEndpoints, databases.Endpoint{Host: fallback.Host, Port: fallback.Port})
	}
	a.Databases.Client = &databases.Client{Protection: func(ctx context.Context) (databases.Protection, error) {
		cfg := protectionConfig
		var err error
		if cfg.PublicURL, err = a.Settings.PublicURL(ctx, nil, initialURL, o.Dev); err != nil {
			return databases.Protection{}, err
		}
		return databases.DiscoverProtection(ctx, o.Pool, cfg)
	}}
	// SPEC-0009 D57, D76, D78 (TASK-0083): every IdP request builds its
	// policy client from the protection snapshot of that request (the
	// panel's listeners, public URL and DSN tuples), never a stored view.
	a.Auth.SetIdPProtection(func(ctx context.Context) ([]netip.AddrPort, []netip.Addr, error) {
		p, err := a.Databases.Client.Protection(ctx)
		return p.Deny, p.Addresses, err
	})
	a.NodeSettings = &nodesettings.Service{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Protection: func(ctx context.Context) ([]*daemonv1.ProtectedTuple, error) {
		p, err := a.Databases.Client.Protection(ctx)
		if err != nil {
			return nil, err
		}
		return p.Tuples()
	}}
	a.NodeSettings.PullEnabled = func(ctx context.Context, q db.DBTX) (bool, error) {
		return a.Settings.Bool(ctx, q, gensettings.FilesPullEnabled)
	}
	a.NodeSettings.EditorMaxBytes = func(ctx context.Context, q db.DBTX) (int64, error) {
		return a.Settings.Int(ctx, q, gensettings.FilesEditorMaxBytes)
	}
	a.NodeSettings.Send = func(ctx context.Context, node, command string, expires time.Time, snapshot nodesettings.Snapshot) error {
		return o.Registry.SendEpoch(ctx, node, snapshot.Epoch, &daemonv1.Command{CommandId: command, ExpiresAt: timestamppb.New(expires), Action: &daemonv1.Command_ApplyNodeSettings{ApplyNodeSettings: &daemonv1.ApplyNodeSettings{NodeSettings: snapshot.Settings}}})
	}
	a.Databases.SettingsChanged = func(ctx context.Context, nodes []string) {
		for _, node := range nodes {
			if err := a.NodeSettings.Deliver(ctx, node); err != nil {
				o.Logger.DebugContext(ctx, "Node settings delivery remains pending", "node_id", node)
			}
		}
	}
	if a.Infra, err = infra.NewService(o.Pool, o.Clock, o.Logger, infra.Config{PanelURL: o.PublicURL, PanelURLSource: publicURL, PanelURLInTx: func(ctx context.Context, q db.DBTX) (*url.URL, error) {
		return a.Settings.PublicURL(ctx, q, initialURL, o.Dev)
	}, Dev: o.Dev}); err != nil {
		return nil, err
	}
	a.Infra.SetStreamCloser(o.Registry)
	a.Infra.SetRecorder(a.Recorder) // SPEC-0008 D6 (TASK-0072)
	signer, err := tokens.NewDataPathSigner(o.Signing.KID, o.Signing.Private)
	if err != nil {
		return nil, err
	}
	inserter := &riverInserter{}
	a.Databases.Inserter = inserter
	if o.BackupRecovery == nil {
		o.BackupRecovery = backups.RecoveryAdapter{}
	}
	if a.Backups, err = backups.NewService(backups.Deps{Pool: o.Pool, Clock: o.Clock, Authz: a.Authz, Logger: o.Logger, Master: o.Master, Inserter: inserter, Runner: o.BackupRunner, Gateway: o.BackupGateway, Recovery: o.BackupRecovery, Backend: o.BackupBackend, Sender: o.Registry,
		Recorder: a.Recorder}); err != nil {
		return nil, err
	}
	a.Backups.ConfigureRuntime(o.BackupRuntime)
	// SPEC-0010 D18 (TASK-0092): the backup throttle comes from the
	// settings store; serve's bootstrap flags lock the keys (cli).
	a.Backups.ThrottleSettings = func(ctx context.Context, q db.DBTX) (int, time.Duration, error) {
		limit, err := a.Settings.Int(ctx, q, gensettings.BackupsThrottleLimit)
		if err != nil {
			return 0, 0, err
		}
		period, err := a.Settings.Int(ctx, q, gensettings.BackupsThrottlePeriod)
		if err != nil {
			return 0, 0, err
		}
		return int(limit), time.Duration(period) * time.Second, nil
	}
	a.Backups.Auth = a.Auth
	a.Backups.Signer = signer
	a.Infra.SetEnrollmentObserver(a.Backups)
	fetchCfg := o.EggFetch
	fetchCfg.MaxRedirects = EggFetchRedirects
	fetcher, err := safehttp.NewPublic(fetchCfg)
	if err != nil {
		return nil, err
	}
	a.uploads = upload.NewReader()
	icons, err := icon.New(icon.Config{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Public: o.EggFetch, OwnAddresses: a.ownAddresses(o.EggFetch.Resolver), Uploads: a.uploads})
	if err != nil {
		return nil, err
	}
	if a.Eggs, err = eggs.NewService(eggs.Deps{
		Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Authz: a.Authz, Fetcher: fetcher.Unary(),
		Recorder: a.Recorder, Icons: icons,
	}); err != nil {
		return nil, err
	}
	if a.Servers, err = servers.NewService(servers.Deps{
		Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Infra: a.Infra, Auth: a.Auth, Authz: a.Authz,
		Inserter: inserter, Sender: o.Registry, Signer: signer, Eggs: a.Eggs, Resolver: o.Resolver, Wait: o.Wait,
		Recorder: a.Recorder, Icons: icons,
	}); err != nil {
		return nil, err
	}
	// SPEC-0009 D102 (TASK-0548): the avatars share the icons' processor.
	if a.Avatars, err = avatars.New(avatars.Config{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Auth: a.Auth, Authz: a.Authz, Settings: a.Settings,
		Icons: icons, Public: o.EggFetch}); err != nil {
		return nil, err
	}
	a.Eggs.SetServers(a.Servers)
	a.Servers.NodeSettingsSnapshot = a.NodeSettings.WireSnapshotForEpoch
	a.Servers.PushNodeSettings = func(ctx context.Context, node string) {
		if err := a.NodeSettings.Deliver(ctx, node); err != nil {
			o.Logger.DebugContext(ctx, "Node settings delivery remains pending", "node_id", node)
		}
	}
	a.Servers.Backups = a.Backups
	a.Servers.Databases = a.Databases
	// SPEC-0011 (TASK-0105): the transfer engine's backup side, the
	// transfers.concurrency setting and the key that seals stream tokens.
	a.Servers.TransferBackups = a.Backups
	a.Servers.Master = o.Master
	a.Servers.TransferConcurrency = func(ctx context.Context, q db.DBTX) (int, error) {
		n, err := a.Settings.Int(ctx, q, gensettings.TransfersConcurrency)
		return int(n), err
	}
	a.Servers.EditorMaxBytes = a.NodeSettings.EditorMaxBytes
	a.Backups.QueueStopTx = a.Servers.QueueBackupStopTx
	a.Schedules = &schedules.Service{Pool: o.Pool, Clock: o.Clock, Authz: a.Authz, Servers: a.Servers, Backups: a.Backups, Inserter: inserter, Logger: o.Logger,
		Recorder: a.Recorder, TaskLimit: func(ctx context.Context, q db.DBTX) (int64, error) {
			return a.Settings.Int(ctx, q, gensettings.SchedulesTaskLimit)
		}}
	a.Servers.SetScheduleCount(a.Schedules.CountsTx) // Server.schedule_count (TASK-0072)
	// SPEC-0010 D18 (TASK-0092): servers.description_editable.
	a.Servers.DescriptionEditable = func(ctx context.Context) (bool, error) {
		return a.Settings.Bool(ctx, nil, gensettings.ServersDescriptionEditable)
	}
	// S-01, S-03: locked re-checks read the grants inside their
	// transaction; an injected grant source (tests) is used as it is.
	if o.Grants == nil {
		logger := o.Logger
		a.Servers.SetTxGrants(func(dbtx db.DBTX) authz.GrantSource { return authz.NewGrants(dbtx).WithLogger(logger) })
		a.Backups.TxGrants = func(dbtx db.DBTX) authz.GrantSource { return authz.NewGrants(dbtx).WithLogger(logger) }
		a.Schedules.TxGrants = func(dbtx db.DBTX) authz.GrantSource { return authz.NewGrants(dbtx).WithLogger(logger) }
	}
	// The revocation log (SPEC-0003 § Behavior 6): the password change of
	// the auth module records into it; nodes receive it by push and catch-up.
	if a.Revoker, err = authz.NewRevoker(authz.RevokerDeps{
		Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Inserter: inserter, Nodes: a.Infra,
		Servers: a.Servers, Snapshots: a.Servers, Sender: o.Registry,
	}); err != nil {
		return nil, err
	}
	a.Auth.SetRevoker(a.Revoker)
	a.Servers.SetRevoker(a.Revoker)
	// Subusers (SPEC-0005 § Behavior 4): the only writer of memberships;
	// it revokes through the revoker and invites through the accounts.
	if a.Subusers, err = authz.NewSubusers(authz.SubusersDeps{
		Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Revoker: a.Revoker, Accounts: a.Auth, Recorder: a.Recorder,
	}); err != nil {
		return nil, err
	}
	a.Servers.SetSubusers(a.Subusers)
	// SPEC-0010 D1–D6, D48 (TASK-0091): the admin role writer; it locks and
	// revokes the affected accounts through the auth module.
	if a.Roles, err = authz.NewRoles(authz.RolesDeps{
		Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Accounts: a.Auth, Authz: a.Authz, Recorder: a.Recorder,
	}); err != nil {
		return nil, err
	}
	// SPEC-0009 D25, D26, D96 (TASK-0085): account deletion removes the
	// memberships and revokes per server through the subuser service; the
	// preference defaults (and app.units, SPEC-0014 D40) come from the
	// settings store.
	a.Auth.SetAccountRemoval(a.Subusers)
	// SPEC-0010 D33, D52 (TASK-0155): auth.Admin's dominance rule reads the
	// target's server-scope access (owned servers and memberships) through
	// the subuser service, and the target's and actor's role grants per
	// permission and node scope through authz (TASK-0091 roles).
	a.Auth.SetServerAccess(a.Subusers)
	a.Auth.SetAdminRoles(adminRoles{logger: o.Logger})
	a.Auth.SetAccountDefaults(func(ctx context.Context) (auth.AccountDefaults, error) {
		nav, err := a.Settings.String(ctx, nil, gensettings.AppDefaultNavigation)
		if err != nil {
			return auth.AccountDefaults{}, err
		}
		font, err := a.Settings.String(ctx, nil, gensettings.AppDefaultConsoleFont)
		if err != nil {
			return auth.AccountDefaults{}, err
		}
		// SPEC-0014 D40: app.units reaches every account's SPA here, not only
		// through the admin settings read.
		instanceUnits, err := a.Settings.String(ctx, nil, gensettings.AppUnits)
		if err != nil {
			return auth.AccountDefaults{}, err
		}
		return auth.AccountDefaults{Navigation: nav, ConsoleFont: font, Units: instanceUnits}, nil
	})
	if a.NodeLink, err = nodelink.New(nodelink.Deps{
		Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Infra: a.Infra, Servers: a.Servers, Revocations: a.Revoker, Backups: a.Backups,
		Signing: nodelink.SigningKeyInfo{KID: o.Signing.KID, Public: o.Signing.Public}, Registry: o.Registry,
		Heartbeat: o.Heartbeat,
	}); err != nil {
		return nil, err
	}
	a.NodeLink.BackupDownloadOutcome = a.Backups.ApplyDownloadOutcomeTx
	a.NodeLink.NodeSettings = a.NodeSettings
	a.LinkTokens = linktokens.New(linktokens.Deps{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Auth: a.Auth, Infra: a.Infra, Servers: a.Servers,
		Backups: a.Backups, Inserter: inserter, Sender: o.Registry})
	a.NodeLink.LinkTokens = a.LinkTokens
	a.NodeLink.Activity = &activity.Ingest{Recorder: a.Recorder, Clock: o.Clock, Logger: o.Logger, Setting: intSetting}
	if err := a.wireUpdates(o); err != nil { // SPEC-0012 (TASK-0114)
		return nil, err
	}
	a.wireInApp(o) // SPEC-0013 (TASK-0123)
	// D57: the Recorder writes one delivery per matching webhook in the
	// event's transaction; the deliverer sends them after commit.
	a.WebhookDeliverer = &webhooks.Deliverer{Pool: o.Pool, Clock: o.Clock, Master: o.Master, Settings: a.Settings, Logger: o.Logger}
	a.Webhooks = &webhooks.Service{Pool: o.Pool, Clock: o.Clock, Master: o.Master, Authz: a.Authz, Recorder: a.Recorder,
		Settings: a.Settings, Deliverer: a.WebhookDeliverer, Logger: o.Logger}
	if o.Grants == nil {
		logger := o.Logger
		a.Webhooks.TxGrants = func(dbtx db.DBTX) authz.GrantSource { return authz.NewGrants(dbtx).WithLogger(logger) }
		a.WebhookDeliverer.TxGrants = a.Webhooks.TxGrants
	} else {
		a.WebhookDeliverer.TxGrants = func(db.DBTX) authz.GrantSource { return o.Grants }
	}
	// D46 (4): an owner change deactivates the server's webhooks in the
	// change's transaction.
	a.Servers.OwnerChanged = func(ctx context.Context, tx pgx.Tx, serverID string) error {
		return webhooks.OwnerChanged(ctx, tx, serverID, o.Clock.Now())
	}
	a.ActivityMaintenance.Pruners = []activity.Pruner{
		{Name: "schedule_runs", Prune: func(ctx context.Context, now time.Time) (int64, error) {
			return schedules.PruneRuns(ctx, o.Pool, now.Add(-schedules.RunRetention))
		}},
		{Name: "webhook_deliveries", Prune: func(ctx context.Context, now time.Time) (int64, error) {
			days, err := a.Settings.Int(ctx, nil, gensettings.WebhooksRetentionDays)
			if err != nil {
				return 0, err
			}
			return webhooks.PruneDeliveries(ctx, o.Pool, now.AddDate(0, 0, -int(days)))
		}},
		{Name: "mail_outbox", Prune: a.MailDelivery.Prune},
		// TASK-0148 FT-P2: session IP/user agent and API-key last-use IP
		// follow activity.retention_days like the activity log.
		{Name: "auth_client_data", Prune: func(ctx context.Context, now time.Time) (int64, error) {
			days, err := a.Settings.Int(ctx, nil, gensettings.ActivityRetentionDays)
			if err != nil {
				return 0, err
			}
			return auth.PruneClientData(ctx, o.Pool, activity.Cutoff(now, days))
		}},
		{Name: "notifications", Prune: a.InApp.Prune}, // SPEC-0013 D13 (TASK-0123)
	}

	a.wireAdmin(o)                                // SPEC-0010 (TASK-0093)
	if err := a.wireIntegrations(o); err != nil { // SPEC-0010 D56 (TASK-0543)
		return nil, err
	}
	compatIDs, err := identity.New(o.Pool, o.Clock, core.PanelSettings{Service: a.Settings}.Enabled) // SPEC-0016 D13 (TASK-0527)
	if err != nil {
		return nil, err
	}
	cfg := &river.Config{Logger: o.Logger}
	if o.Workers > 0 {
		workers := river.NewWorkers()
		jobs.Register(workers, a.Servers)
		nodesettings.Register(workers, a.NodeSettings)
		databases.Register(workers, a.Databases)
		backups.Register(workers, a.Backups)
		linktokens.Register(workers, a.LinkTokens)
		schedules.Register(workers, a.Schedules)
		eggsjobs.Register(workers, a.Eggs)
		authzjobs.Register(workers, a.Revoker)
		river.AddWorker(workers, &maintenanceWorker{app: a, clk: o.Clock, db: o.Pool})
		activity.Register(workers, a.ActivityMaintenance)
		mail.Register(workers, a.MailDelivery)
		webhooks.Register(workers, a.WebhookDeliverer)
		identity.Register(workers, compatIDs)
		cfg.Workers = workers
		cfg.Queues = riverQueues(o.Workers)
		cfg.PeriodicJobs = append(append(append(jobs.Periodic(), eggsjobs.Periodic()...), authzjobs.Periodic()...), river.NewPeriodicJob(river.PeriodicInterval(5*time.Minute),
			func() (river.JobArgs, *river.InsertOpts) { return MaintenanceArgs{}, nil }, nil))
	}
	if o.Workers > 0 {
		cfg.PeriodicJobs = append(cfg.PeriodicJobs, backups.Periodic()...)
		cfg.PeriodicJobs = append(cfg.PeriodicJobs, schedules.Periodic()...)
		cfg.PeriodicJobs = append(cfg.PeriodicJobs, nodesettings.Periodic()...)
		cfg.PeriodicJobs = append(cfg.PeriodicJobs, databases.Periodic()...)
		cfg.PeriodicJobs = append(cfg.PeriodicJobs, activity.Periodic()...)
		cfg.PeriodicJobs = append(cfg.PeriodicJobs, mail.Periodic()...)
		cfg.PeriodicJobs = append(cfg.PeriodicJobs, webhooks.Periodic()...)
		cfg.PeriodicJobs = append(cfg.PeriodicJobs, identity.Periodic()...)
		a.registerAdminJobs(cfg.Workers, &cfg.PeriodicJobs) // SPEC-0010 (TASK-0093)
		// SPEC-0012 (TASK-0114)
		a.registerUpdateJobs(o, cfg.Workers, &cfg.PeriodicJobs)
		a.registerInAppJobs(cfg.Workers, &cfg.PeriodicJobs)       // SPEC-0013 (TASK-0123)
		a.registerIntegrationJobs(cfg.Workers, &cfg.PeriodicJobs) // SPEC-0010 D59 (TASK-0543)
	}
	if a.River, err = river.NewClient(riverpgxv5.New(o.Pool), cfg); err != nil {
		return nil, fmt.Errorf("app: river: %w", err)
	}
	inserter.client = a.River
	if o.Workers > 0 {
		a.syncCompatIDsOnEnable(o.Logger)
	}
	a.Jobs = &Jobs{river: a.River, direct: authz.NewDirectDelivery(a.Revoker)}

	// SPEC-0010 (TASK-0092): admin user management over the auth owner's
	// services and the branding images.
	a.AdminUsers = &admin.Users{Pool: o.Pool, Auth: a.Auth, Roles: a.Roles, Authz: a.Authz, Logger: o.Logger,
		Accounts: adminAccounts{admin: a.Auth.Admin()}, Servers: a.Servers, Avatars: a.Avatars}
	a.Branding = &admin.Branding{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Recorder: a.Recorder, Decoder: admin.NewDecoder()}
	activityReader := &activity.Reader{Pool: o.Pool, Authz: a.Authz, Avatars: a.Avatars.Addresses, Setting: func(ctx context.Context, k gensettings.Key) (bool, error) {
		return a.Settings.Bool(ctx, nil, k)
	}}
	adminOps, err := a.adminHandlers(o)
	if err != nil {
		return nil, err
	}
	// SPEC-0012: the update operations (TASK-0114) plus the setup wizard,
	// the egg index and the mail delivery status (TASK-0116).
	platformOps, err := a.platformHandlers(o)
	if err != nil {
		return nil, err
	}
	if a.Setup, err = setup.New(setup.Deps{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Settings: a.Settings, Users: a.Auth,
		Hasher: o.Hasher, Recorder: a.Recorder, Wait: o.Wait}); err != nil {
		return nil, err
	}
	checker := o.EggIndexChecker
	if checker == nil {
		checker = eggindex.BuiltinChecker()
	}
	// The egg index alone reaches the D25 local index in halvo_e2e builds;
	// the URL import stays public-only.
	indexFetch, err := releaseFetch(fetcher.Unary(), safehttp.PolicyClientOptions{RootCAs: fetchCfg.RootCAs,
		MaxRedirects: fetchCfg.MaxRedirects}, o.Env)
	if err != nil {
		return nil, err
	}
	if a.EggIndex, err = eggindex.New(eggindex.Deps{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Authz: a.Authz, Fetcher: indexFetch,
		Checker: checker, Eggs: a.Eggs, Recorder: a.Recorder}); err != nil {
		return nil, err
	}
	platformOps.WithSetup(a.Setup).WithEggIndex(a.EggIndex).WithMailStatus(a.MailDelivery, a.Authz)
	if o.SetupTLS != nil {
		platformOps.WithTLSCheck(o.SetupTLS)
	}
	nodesHTTP := infrahttp.New(a.Infra, a.Authz, o.Logger)
	nodesHTTP.SetResources(a.Servers)
	compatAPI, err := compat.New(compat.Config{ // SPEC-0016 (TASK-0527)
		Services: a.compatServices(o, initialURL, activityReader, compatIDs), Pool: o.Pool, Maintenance: maintenanceGate{a}.Active,
	})
	if err != nil {
		return nil, err
	}
	a.Handler, err = httpapi.New(httpapi.Config{
		Logger: o.Logger, PublicURL: o.PublicURL, Version: version.Version,
		Auth:      authhttp.New(a.Auth, o.Logger).WithUploads(a.uploads).WithAuthorizer(a.Authz).WithExportSources(a.exportSources(o.Pool, activityReader)).WithAvatars(a.Avatars),
		Infra:     nodesHTTP,
		Servers:   a.serversHandlers(o), // SPEC-0013 notifications (TASK-0123)
		Eggs:      eggshttp.New(a.Eggs, o.Logger),
		Backups:   backupshttp.New(o.Logger).WithService(a.Backups),
		Schedules: scheduleshttp.New(o.Logger).WithService(a.Schedules),
		Databases: databaseshttp.New(o.Logger).WithService(a.Databases),
		Avatars:   profilehttp.New(a.Avatars, o.Logger),
		Activity:  activityhttp.New(o.Logger).WithService(activityReader, a.Settings, a.Authz).WithClock(a.Auth.Now),
		Mail:      mailhttp.New(o.Logger).WithService(a.MailDelivery, a.Authz, o.Pool, o.Clock).WithNotifications(a.Notifications),
		Webhooks:  webhookshttp.New(o.Logger).WithService(a.Webhooks),
		Origins:   a.Infra, NodeLink: a.NodeLink, UI: o.UI,
		// SPEC-0013 D16 (TASK-0124): a page load's language.
		Locale: pageLocale(a.Settings, o.Logger),
		// SPEC-0009 D94: the CSP allows Turnstile only while the captcha
		// service (TASK-0152, wired above) answers turnstile. TASK-0228:
		// both CSP inputs come from a snapshot, renewed by node identity
		// and settings commits and by its refresh interval.
		CSP: cspSource(a, o),
		// SPEC-0009 D19: api.rate_limit.session per user and minute.
		SessionLimit: sessionLimit(o, a.Settings),
		// SPEC-0010 D48 (TASK-0091): the role handlers call a.Roles.
		// SPEC-0010 D8, D17, D33 (TASK-0092): the user handlers call
		// admin.Users (auth.Admin, authz.Roles), the branding handlers
		// admin.Branding. TASK-0093: the health, log and dashboard
		// services (admin.go).
		Admin: adminOps,
		// SPEC-0010 D57 to D59 (TASK-0543).
		Uploads:   logupload.NewHandlers(a.Uploads, a.Authz, o.Logger),
		Telemetry: telemetry.NewHandlers(a.Telemetry, a.Authz, o.Logger),
		// SPEC-0012 (TASK-0114): the update operations and maintenance.
		Platform: platformOps, Maintenance: maintenanceGate{a}, Compat: compatAPI,
		// SPEC-0010 D28, D39 (TASK-0092): the settings-backed proxy
		// configuration of the one client-IP resolver.
		ClientIP: admin.NewProxyConfig(a.Settings, o.Clock, o.Logger),
	})
	if err != nil {
		return nil, err
	}
	if err := a.reconcilePublicOrigin(startup, o.Pool, o.PublicURL, o.Dev); err != nil {
		return nil, err
	}
	return a, nil
}

// compatServices are the native services behind the compatible API.
func (a *App) compatServices(o Options, initialURL *url.URL, reader *activity.Reader, identities *identity.Service) *core.Services {
	return &core.Services{
		Logger: o.Logger, Clock: o.Clock,
		PublicURL: func(ctx context.Context) (*url.URL, error) { return a.Settings.PublicURL(ctx, nil, initialURL, o.Dev) },
		Auth:      a.Auth, Authz: a.Authz, Settings: a.Settings, AdminUsers: a.AdminUsers, Roles: a.Roles, Subusers: a.Subusers,
		Infra: a.Infra, Servers: a.Servers, Eggs: a.Eggs, Databases: a.Databases, Backups: a.Backups, Schedules: a.Schedules,
		Webhooks: a.Webhooks, Activity: reader, Identity: identities, Files: datapath.New(o.Logger, o.Clock, a.Servers, a.Infra),
		LinkTokens: a.LinkTokens,
	}
}

// syncCompatIDsOnEnable numbers what exists as soon as the compatible API is
// switched on (SPEC-0016 D14); otherwise the periodic job would do it up to
// five minutes later.
func (a *App) syncCompatIDsOnEnable(logger *slog.Logger) {
	a.Settings.AddCommitListener(func(keys []string) {
		if !slices.Contains(keys, string(gensettings.CompatEnabled)) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := a.River.Insert(ctx, identity.SyncArgs{}, nil); err != nil {
			logger.WarnContext(ctx, "compat: the numbers follow with the periodic job", "error", err)
		}
	})
}

// sessionLimit counts session requests per user in fixed one-minute
// windows (SPEC-0009 D19, S-09: the bucket names the user).
func sessionLimit(o Options, st *settings.Service) func(context.Context, string) (bool, time.Duration, error) {
	rate := o.SessionRate
	if rate == nil {
		rate = func(ctx context.Context) (int, error) {
			n, err := st.Int(ctx, nil, gensettings.ApiRateLimitSession)
			return int(n), err
		}
	}
	return func(ctx context.Context, userID string) (bool, time.Duration, error) {
		limit, err := rate(ctx)
		if err != nil || limit == 0 {
			return err == nil, 0, err
		}
		lim, err := ratelimit.New(o.Pool, o.Clock, "api.session", limit, time.Minute)
		if err != nil {
			return false, 0, err
		}
		return lim.Allow(ctx, userID)
	}
}

// adminAccounts adapts auth.Admin's account creation and username change
// (TASK-0181) to admin.Accounts (SPEC-0010 D8, D33; TASK-0092).
type adminAccounts struct{ admin auth.Admin }

func (a adminAccounts) Create(ctx context.Context, tx pgx.Tx, actor auth.AdminActor, in admin.NewAccount) (auth.User, error) {
	return a.admin.Create(ctx, tx, actor, auth.AdminCreate{Username: in.Username, Email: in.Email, Password: in.Password, AdminIdentityUpdate: in.AdminIdentityUpdate})
}

func (a adminAccounts) SetUsername(ctx context.Context, actor auth.AdminActor, targetID, username string) error {
	return a.admin.SetUsername(ctx, actor, targetID, username)
}

// adminRoles adapts the authz role grants to auth.AdminRoles (SPEC-0010
// D25, D27, D50; TASK-0155): read through the caller's dbtx, uncached.
type adminRoles struct{ logger *slog.Logger }

func (r adminRoles) RoleGrants(ctx context.Context, dbtx db.DBTX, userID string) (map[permissions.Permission]auth.NodeScope, error) {
	g, err := authz.UserRoleAdminGrants(ctx, dbtx, r.logger, userID)
	if err != nil {
		return nil, err
	}
	out := map[permissions.Permission]auth.NodeScope{}
	for _, p := range g.Permissions() {
		sc := g.Nodes(p)
		out[p] = auth.NodeScope{All: sc.All, Nodes: sc.NodeIDs}
	}
	return out, nil
}

func (adminRoles) RoleHolders(ctx context.Context, dbtx db.DBTX) ([]string, error) {
	return authz.RoleHolderIDs(ctx, dbtx)
}

// authMailer is auth's mail queue (auth.AuthMailer) on the mail outbox
// (SPEC-0008 D35, D57): EnqueueAuth stores the link token encrypted in
// mail.auth_payloads and cancels the recipient's older pending mails of the
// template. Mail counts as configured once an SMTP host and a sender
// address are set (D46 (3), D47 mail_not_configured). The SPEC-0009 D68
// mails are the mail module's AuthMails (D85, TASK-0086): codes and link
// tokens only in mail.auth_payloads, the recipient's language and the
// auth-owned security_notices toggle (D81, D82, D96).
type authMailer struct {
	outbox   *mail.Outbox
	settings *settings.Service
	mails    mail.AuthMails
}

func (m authMailer) EnqueueAuth(ctx context.Context, tx pgx.Tx, am auth.AuthMail, token secret.Secret) error {
	_, err := m.outbox.EnqueueAuth(ctx, tx, mail.Message{
		Template: am.Template, RecipientUserID: am.RecipientUserID, RecipientAddress: am.RecipientAddress, Data: am.Data,
	}, token)
	return err
}

func (m authMailer) Configured(ctx context.Context) (bool, error) {
	cfg, err := mail.LoadConfig(ctx, m.settings, nil)
	if err != nil {
		return false, err
	}
	return cfg.Configured(), nil
}

func (m authMailer) SendEmailCode(ctx context.Context, tx pgx.Tx, userID, address, purpose string, code secret.Secret) error {
	return m.mails.EmailCode(ctx, tx, userID, address, purpose, code)
}

func (m authMailer) SendRecoveryCodeUsed(ctx context.Context, tx pgx.Tx, userID string) error {
	return m.mails.RecoveryCodeUsed(ctx, tx, userID)
}

func (m authMailer) SendPasskeySuspect(ctx context.Context, tx pgx.Tx, userID, passkeyID string) error {
	return m.mails.PasskeySuspect(ctx, tx, userID, passkeyID)
}

func (m authMailer) SendFactorChanged(ctx context.Context, tx pgx.Tx, userID string, kind auth.FactorKind, added bool) error {
	return m.mails.FactorChanged(ctx, tx, userID, string(kind), added)
}

func (m authMailer) SendEmailChange(ctx context.Context, tx pgx.Tx, userID, newAddress string, token secret.Secret) error {
	return m.mails.EmailChange(ctx, tx, userID, newAddress, token)
}

func (m authMailer) SendEmailChangeNotice(ctx context.Context, tx pgx.Tx, userID, oldAddress, newAddress string) error {
	return m.mails.EmailChangeNotice(ctx, tx, userID, oldAddress, newAddress)
}

// riverQueues is the River queue layout: workers on the default queue plus
// the one-worker node-settings and webhook queues and the revocation queue.
// Each worker holds a pool connection while it runs, so db.RiverWorkerBudget
// must match this layout.
func riverQueues(workers int) map[string]river.QueueConfig {
	return map[string]river.QueueConfig{
		river.QueueDefault:    {MaxWorkers: workers},
		nodesettings.Queue:    {MaxWorkers: 1},
		webhooks.Queue:        webhooks.QueueConfig(),
		authz.RevocationQueue: authz.RevocationQueueConfig(),
	}
}

// cspSource is the CSP snapshot of the HTTP API (TASK-0228, PANEL-06):
// node origins and the captcha kind, invalidated by an enrollment or a
// public URL change and by every committed settings update.
func cspSource(a *App, o Options) *httpapi.CSPSource {
	csp := httpapi.NewCSPSource(a.Infra, func(ctx context.Context) (string, error) {
		kind, err := a.Auth.CaptchaProvider(ctx)
		return string(kind), err
	}, o.Clock.Now, o.Logger)
	a.Infra.AddOriginsListener(csp.Invalidate)
	a.Settings.AddCommitListener(func([]string) { csp.Invalidate() })
	return csp
}
