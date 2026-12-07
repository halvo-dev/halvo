package backups

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"golang.org/x/sys/unix"
)

// GatewayPlan is written with mode 0600 by gateway_sync. The installer runs
// `halvo backup-gateway-upstream --config <target>/upstream.json` in its unit.
// TLS and budget admission belong to the separate public gateway proxy.
type GatewayPlan struct {
	S3Bucket            string   `json:"s3_bucket,omitempty"`
	S3BucketLookup      string   `json:"s3_bucket_lookup,omitempty"`
	TargetID            string   `json:"target_id"`
	Kind                string   `json:"kind"`
	BinaryPath          string   `json:"binary_path"`
	Socket              string   `json:"socket"`
	Root                string   `json:"root,omitempty"`
	Htpasswd            string   `json:"htpasswd"`
	RcloneConfig        string   `json:"rclone_config,omitempty"`
	Remote              string   `json:"remote,omitempty"`
	Endpoint            string   `json:"endpoint,omitempty"`
	SavedAddresses      []string `json:"saved_addresses,omitempty"`
	AllowPrivateNetwork bool     `json:"allow_private_network,omitempty"`
	MaxRepoBytes        int64    `json:"max_repo_bytes,omitempty"`
	// CAFile is a trusted installation CA for an S3-compatible endpoint.
	CAFile string `json:"ca_file,omitempty"`
}

func (p GatewayPlan) validate() error {
	if !ids.Valid(ids.BackupTarget, p.TargetID) || !filepath.IsAbs(p.BinaryPath) || !filepath.IsAbs(p.Socket) || !filepath.IsAbs(p.Htpasswd) || p.MaxRepoBytes < 0 {
		return unavailable()
	}
	for _, v := range []string{p.BinaryPath, p.Socket, p.Root, p.Htpasswd, p.RcloneConfig, p.Remote, p.Endpoint, p.CAFile} {
		if len(v) > 8192 || strings.ContainsAny(v, "\x00\r\n") {
			return unavailable()
		}
	}
	if p.CAFile != "" && !filepath.IsAbs(p.CAFile) {
		return unavailable()
	}
	switch p.Kind {
	case "rest-server":
		if !filepath.IsAbs(p.Root) {
			return unavailable()
		}
	case "rclone":
		if !filepath.IsAbs(p.RcloneConfig) || !strings.HasPrefix(p.Remote, "halvo:") || p.Endpoint == "" {
			return unavailable()
		}
	default:
		return unavailable()
	}
	return nil
}

// RunGatewayUpstream verifies and executes only the pinned local backend. For
// S3 it owns the process's authenticated CONNECT proxy for its whole lifetime;
// neither the child nor any S3 operation inherits ambient proxy credentials.
// A bounded service lifetime lets systemd restart it with fresh DNS pins.
func RunGatewayUpstream(ctx context.Context, p GatewayPlan, hup <-chan os.Signal, network RuntimeOptions) error {
	if p.validate() != nil || runtime.GOOS != "linux" {
		return unavailable()
	}
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(p.Socket), ".upstream.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return unavailable()
	}
	defer func() { _ = lock.Close() }()
	if unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return unavailable()
	}
	defer func() { _ = unix.Flock(int(lock.Fd()), unix.LOCK_UN) }()
	if info, err := os.Lstat(p.Socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return unavailable()
		}
		if os.Remove(p.Socket) != nil {
			return unavailable()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return unavailable()
	}
	binary, err := binaries.Open(p.Kind, p.BinaryPath)
	if err != nil {
		return err
	}
	defer func() { _ = binary.Close() }()
	lifetime, cancel := context.WithTimeout(ctx, 48*time.Hour)
	defer cancel()
	env := []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent"}
	var args []string
	if p.Kind == "rest-server" {
		args = []string{"--append-only", "--private-repos", "--listen=unix:" + p.Socket, "--path=" + p.Root, "--htpasswd-file=" + p.Htpasswd}
		if p.MaxRepoBytes > 0 {
			args = append(args, "--max-size="+strconv.FormatInt(p.MaxRepoBytes, 10))
		}
	} else {
		var saved []netip.Addr
		for _, v := range p.SavedAddresses {
			ip, e := netip.ParseAddr(v)
			if e != nil {
				return unavailable()
			}
			saved = append(saved, ip)
		}
		cfg, err := s3ProxyConfig(p.Endpoint, p.S3Bucket, p.S3BucketLookup)
		if err != nil {
			return unavailable()
		}
		cfg.SavedAddresses = saved
		cfg.AllowPrivateNetwork = p.AllowPrivateNetwork
		cfg.Resolver = network.Resolver
		cfg.Dialer = network.Dialer
		cfg.MaxDuration = 48 * time.Hour
		cfg.IdleTimeout = 90 * time.Second
		proxy, err := safehttp.StartProxy(lifetime, cfg)
		if err != nil {
			return unavailable()
		}
		defer func() { _ = proxy.Close() }()
		env = append(env, "HTTPS_PROXY="+proxy.URL(), "HTTP_PROXY="+proxy.URL(), "NO_PROXY=")
		args = []string{"serve", "restic", "--append-only", "--private-repos", "--addr=unix://" + p.Socket, "--config=" + p.RcloneConfig, "--htpasswd=" + p.Htpasswd}
		if p.CAFile != "" {
			args = append(args, "--ca-cert="+p.CAFile)
		}
		args = append(args, "--", p.Remote)
	}
	unpin := pinRunnerThread()
	defer unpin()
	command := parentBoundCommand(lifetime, "/proc/self/fd/3", args...)
	command.ExtraFiles = []*os.File{binary}
	command.Env = env
	// Child output can contain backend details and credentials. It is never logged.
	if err := command.Start(); err != nil {
		return unavailable()
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	for {
		select {
		case <-hup:
			if p.Kind == "rest-server" {
				_ = command.Process.Signal(syscall.SIGHUP)
			}
		case err := <-done:
			if err != nil {
				return unavailable()
			}
			return nil
		case <-lifetime.Done():
			cancel()
			childErr := <-done
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil
			}
			if childErr != nil {
				return unavailable()
			}
			return unavailable()
		}
	}
}
