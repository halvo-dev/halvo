package cli

import (
	"bufio"
	"context"
	"crypto/hpke"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/secret"
)

const recoveryInputLimit = 4096

type recoveryInserter struct{ client *river.Client[pgx.Tx] }

func (i recoveryInserter) InsertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error {
	_, err := i.client.InsertTx(ctx, tx, args, opts)
	return err
}

func runBackupPrune(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	fs := flagSet("backups prune", std)
	age := fs.Duration("older-than", 0, "minimum attempt age (Go duration, e.g. 6h)")
	_ = fs.Bool("dev", false, "development database configuration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *age <= 0 {
		return errors.New("backups prune: --older-than requires a positive duration")
	}
	cutoff := std.Clock.Now().Add(-*age)
	return runMaintenancePass(ctx, std, logger, func(pool *pgxpool.Pool, inserter recoveryInserter, act app.CLIActivity, master secret.Secret) error {
		svc, err := backups.NewService(backups.Deps{Pool: pool, Clock: std.Clock, Authz: authz.New(nil), Logger: logger, Master: master, Inserter: inserter, Recorder: act.Recorder})
		if err != nil {
			return err
		}
		return svc.PruneStaleAttempts(ctx, cutoff)
	})
}

func runRecovery(ctx context.Context, args []string, std IO, logger *slog.Logger, rotate bool) error {
	fs := flagSet("recovery", std)
	accept := fs.Bool("accept-risk", false, "accept the risk of displaying recovery words without interactive confirmation")
	masterPath := fs.String("master-key-file", "", "panel master key file")
	_ = fs.Bool("dev", false, "development database configuration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("recovery: unexpected arguments")
	}
	tty, ok := std.Stdin.(terminal)
	interactive := ok && isTerminal(tty)
	if !interactive && !*accept {
		return errors.New("recovery: a terminal is required; use --accept-risk for unattended setup")
	}
	cfg, err := config.ParseMigrate(nil, std.Env, nil)
	if err != nil {
		return err
	}
	if *masterPath != "" {
		cfg.MasterKeyFile = *masterPath
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	master, err := keys.LoadMasterKey(cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Logger: logger})
	if err != nil {
		return err
	}
	// SPEC-0008 D5: admin:recovery.init|rotate, with the outbox writers of
	// serve (TASK-0072).
	act, err := app.NewCLIActivity(ctx, pool, std.Clock, master, settings.Env(std.Env), logger)
	if err != nil {
		return err
	}
	svc, err := backups.NewService(backups.Deps{Pool: pool, Clock: std.Clock, Authz: authz.New(nil), Logger: logger, Master: master, Inserter: recoveryInserter{client}, Recovery: backups.RecoveryAdapter{}, Recorder: act.Recorder})
	if err != nil {
		return err
	}
	var configured bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.recovery_config)`).Scan(&configured); err != nil {
		return err
	}
	if configured && !rotate {
		return errors.New("recovery: already configured; use recovery rotate")
	}
	if !configured && rotate {
		return errors.New("recovery: not configured; use recovery init")
	}
	s, err := recovery.NewSecret(nil)
	if err != nil {
		return err
	}
	words := s.Words()
	_, public, err := s.KeyPair()
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(std.Stdout, strings.Join(words, " ")); err != nil {
		return errors.New("recovery: cannot display words")
	}
	if interactive && !*accept {
		restore := noEcho(tty)
		defer restore()
		reader := bufio.NewReader(io.LimitReader(std.Stdin, recoveryInputLimit))
		selected := map[int]bool{}
		for len(selected) < 3 {
			v, err := rand.Int(rand.Reader, big.NewInt(24))
			if err != nil {
				return errors.New("recovery: random selection failed")
			}
			index := int(v.Int64())
			if selected[index] {
				continue
			}
			selected[index] = true
			if _, err := fmt.Fprintf(std.Stderr, "Enter word %d: ", index+1); err != nil {
				return errors.New("recovery: confirmation output failed")
			}
			line, err := reader.ReadString('\n')
			_, _ = io.WriteString(std.Stderr, "\n")
			if err != nil || strings.TrimSpace(line) != words[index] {
				return errors.New("recovery: confirmation failed; no key was saved")
			}
		}
	}
	if err := svc.ConfigureRecovery(ctx, public, rotate); err != nil {
		return err
	}
	if rotate {
		_, err = io.WriteString(std.Stderr, "Keep the old words until the recovery status says done.\n")
	} else {
		_, err = io.WriteString(std.Stderr, "Save these words offline; they will not be displayed again.\n")
	}
	return err
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // explicit operator-supplied file, never a tenant path
	if err != nil {
		return nil, errors.New("recovery: cannot open file")
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("recovery: file too large or unreadable")
	}
	return b, nil
}

// wordsKey reads the 24 recovery words from stdin and derives the private key.
func wordsKey(std IO) (hpke.PrivateKey, error) {
	if std.Stdin == nil {
		return nil, errors.New("recover: words are required on stdin")
	}
	input, err := io.ReadAll(io.LimitReader(std.Stdin, recoveryInputLimit+1))
	if err != nil || len(input) > recoveryInputLimit {
		return nil, errors.New("recover: invalid words on stdin")
	}
	words, err := recovery.ParseWords(strings.Fields(string(input)))
	if err != nil {
		return nil, err
	}
	private, _, err := words.KeyPair()
	return private, err
}

// runRecover deliberately opens no database and starts no network process.
func runRecover(_ context.Context, args []string, std IO) error {
	fs := flagSet("recover", std)
	repository := fs.String("repository", "", "restic repository URL or path")
	file := fs.String("recovery-file", "", "fingerprint-named recovery sidecar")
	fd := fs.Int("password-fd", -1, "output descriptor (default: terminal)")
	profile := fs.String("profile", "", "encrypted panel profile to print (SPEC-0006 D121)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *profile != "" {
		if fs.NArg() != 0 || *repository != "" || *file != "" || *fd != -1 {
			return errors.New("recover: --profile takes no repository, recovery file or descriptor")
		}
		return recoverProfile(*profile, std)
	}
	if fs.NArg() != 0 || *repository == "" || *file == "" || *fd == 0 || *fd < -1 || *fd > 1<<20 {
		return errors.New("recover: repository, recovery file and a writable password descriptor are required")
	}
	data, err := readBoundedFile(*file, 4096)
	if err != nil {
		return err
	}
	var f recovery.File
	if err := json.Unmarshal(data, &f); err != nil {
		return errors.New("recover: invalid recovery file")
	}
	private, err := wordsKey(std)
	if err != nil {
		return err
	}
	password, err := recovery.Unwrap(private, f)
	if err != nil {
		return err
	}
	var out io.Writer
	switch *fd {
	case -1:
		_, _ = io.WriteString(std.Stderr, "Warning: the recovered password will be shown on the terminal.\n")
		tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
		if err != nil {
			return errors.New("recover: no terminal; supply --password-fd")
		}
		defer func() { _ = tty.Close() }()
		out = tty
	case 1:
		out = std.Stdout
	case 2:
		out = std.Stderr
	default:
		out = os.NewFile(uintptr(*fd), "recovered-password")
	}
	if out == nil {
		return errors.New("recover: invalid password descriptor")
	}
	// This explicit operator-selected descriptor is the only password output.
	if _, err := out.Write(append(password.RevealBytes(), '\n')); err != nil {
		return errors.New("recover: cannot write password descriptor")
	}
	return nil
}

// recoverProfile prints the plaintext of a panel profile (D121): the words
// come from stdin, the file is opened offline, and only a plaintext that
// matches the v1 content schema and its envelope is written to stdout.
func recoverProfile(path string, std IO) error {
	data, err := readBoundedFile(path, recovery.MaxProfileFileBytes)
	if err != nil {
		return err
	}
	var f recovery.ProfileFile
	if err := json.Unmarshal(data, &f); err != nil {
		return errors.New("recover: invalid panel profile file")
	}
	private, err := wordsKey(std)
	if err != nil {
		return err
	}
	plaintext, err := recovery.OpenProfileContent(private, f)
	if err != nil {
		var newer recovery.NewerProfileError
		if errors.As(err, &newer) {
			return err
		}
		return errors.New("recover: the panel profile cannot be opened with these words")
	}
	if _, err := std.Stdout.Write(append(plaintext, '\n')); err != nil {
		return errors.New("recover: cannot write the panel profile")
	}
	return nil
}

func runGatewayProxy(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	fs := flagSet("backup-gateway-proxy", std)
	configFile := fs.String("config", "", "gateway proxy JSON configuration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *configFile == "" {
		return errors.New("gatewayproxy: --config is required")
	}
	data, err := readBoundedFile(*configFile, 64<<10)
	if err != nil {
		return err
	}
	var cfg gatewayproxy.Config
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if d.Decode(&cfg) != nil {
		return errors.New("gatewayproxy: invalid configuration")
	}
	var extra any
	if !errors.Is(d.Decode(&extra), io.EOF) {
		return errors.New("gatewayproxy: invalid configuration")
	}
	if cfg.TLSCert == "" || cfg.TLSKey == "" || cfg.Listen == "" {
		return errors.New("gatewayproxy: TLS certificate, key and listen address are required")
	}
	cert, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
	if err != nil {
		return errors.New("gatewayproxy: cannot load TLS certificate")
	}
	if cfg.TargetID != "" {
		if err := backups.RestartGateway(ctx, cfg.TargetID); err != nil {
			return err
		}
		cfg.RecoveredRequestsEnded = true
	}
	p, err := gatewayproxy.New(cfg)
	if err != nil {
		return err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return err
	}
	// Authenticated uploads set rolling body deadlines and enforce D108's
	// minimum throughput in the handler; a fixed ReadTimeout would cap fast
	// uploads too, or leave slow unauthenticated bodies alive for hours.
	srv := &http.Server{Handler: p, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}, ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 6 * time.Hour, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10}
	defer func() { _ = srv.Close() }()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	done := make(chan error, 1)
	go func() { done <- srv.ServeTLS(ln, "", "") }()
	for {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			return srv.Shutdown(shutdown)
		case <-hup:
			if err := p.Reload(); err != nil {
				logger.WarnContext(ctx, "gateway budget reload refused")
			}
		case err := <-done:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		}
	}
}

func runGatewayUpstream(ctx context.Context, args []string, std IO) error {
	fs := flagSet("backup-gateway-upstream", std)
	file := fs.String("config", "", "private gateway upstream plan")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *file == "" {
		return errors.New("gateway: --config is required")
	}
	data, err := readBoundedFile(*file, 64<<10)
	if err != nil {
		return err
	}
	var plan backups.GatewayPlan
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if d.Decode(&plan) != nil {
		return errors.New("gateway: invalid upstream plan")
	}
	var extra any
	if !errors.Is(d.Decode(&extra), io.EOF) {
		return errors.New("gateway: invalid upstream plan")
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	return backups.RunGatewayUpstream(ctx, plan, hup, backups.RuntimeOptions{})
}
