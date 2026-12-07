package backups

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// RuntimeOptions supplies installation paths and the explicit network seams.
// No proxy setting is read from the process environment.
type RuntimeOptions struct {
	// CACert supplies the same trusted installation roots to restic as RootCAs.
	CACert                                              []byte
	ResticPath, GatewayDirectory, GatewayStateDirectory string
	// DiskRootBases sets Service.DiskRootBases when not nil (D57).
	DiskRootBases []string
	// GatewaySocketDirectory holds <target_id>/upstream.sock. Default: the
	// upstream unit's RuntimeDirectory=halvo-backup-gateway/%i
	// (/run/halvo-backup-gateway, root-owned, so the panel user cannot
	// replace a target's socket directory; review R1) for the packaged
	// GatewayDirectory, else GatewayDirectory itself (dev and E2E layouts).
	GatewaySocketDirectory string
	Resolver               safehttp.Resolver
	Dialer                 safehttp.Dialer
	RootCAs                *x509.CertPool
}

// The packaged gateway layout (SPEC-0012 D55, D57).
const (
	DefaultGatewayDirectory       = "/var/lib/halvo/backup-gateways"
	DefaultGatewaySocketDirectory = "/run/halvo-backup-gateway"
)

func (o RuntimeOptions) defaults() RuntimeOptions {
	if o.ResticPath == "" {
		o.ResticPath = "/usr/lib/halvo/bin/restic"
	}
	if o.GatewayDirectory == "" {
		o.GatewayDirectory = DefaultGatewayDirectory
	}
	if o.GatewaySocketDirectory == "" {
		o.GatewaySocketDirectory = o.GatewayDirectory
		if o.GatewayDirectory == DefaultGatewayDirectory {
			o.GatewaySocketDirectory = DefaultGatewaySocketDirectory
		}
	}
	if o.GatewayStateDirectory == "" {
		o.GatewayStateDirectory = "/var/lib/halvo/backup-gateway-state"
	}
	return o
}

// ConfigureRuntime installs the real adapters, preserving injected test seams.
func (s *Service) ConfigureRuntime(o RuntimeOptions) {
	s.runtime = o.defaults()
	if o.DiskRootBases != nil {
		s.DiskRootBases = o.DiskRootBases
	}
	if s.Runner == nil {
		s.Runner = SharedRunner{BinaryPath: s.runtime.ResticPath}
	}
	if s.Backend == nil {
		s.Backend = TargetBackend{S3: &S3Backend{Open: s.openS3HTTP, Secret: s.targetSecret, Clock: s.Clock}}
	}
	if s.ValidateEndpoint == nil {
		s.ValidateEndpoint = s.validateEndpoint
	}
	if s.Gateway == nil {
		files := &GatewayFiles{Directory: s.runtime.GatewayDirectory, StateDirectory: s.runtime.GatewayStateDirectory, SocketDirectory: s.runtime.GatewaySocketDirectory, ProbeCredential: CredentialProbe(false), TargetSecret: s.targetSecret}
		files.ProbeTarget = func(ctx context.Context, t Target) error { return s.probeTarget(ctx, files, t) }
		s.Gateway = files
	}
}

// VerifyRuntime checks configured installations at startup. With no gateway
// repository/target, the panel remains usable before the first backup setup.
func (s *Service) VerifyRuntime(ctx context.Context) error {
	var configured bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.targets WHERE kind<>'node_local')`).Scan(&configured); err != nil {
		return err
	}
	if configured {
		return binaries.Verify("restic", s.runtime.ResticPath)
	}
	return nil
}
func (s *Service) targetSecret(t Target) (secret.Secret, error) {
	return s.open("target/"+t.View.Id, t.Credential)
}
func (s *Service) validateEndpoint(ctx context.Context, endpoint string, allow bool) ([]string, error) {
	addrs, err := safehttp.ResolveEndpoint(ctx, endpoint, s.runtime.Resolver)
	if err != nil {
		return nil, err
	}
	p, err := safehttp.StartProxy(ctx, safehttp.ProxyConfig{Endpoint: endpoint, AllowPrivateNetwork: allow, SavedAddresses: addrs, Resolver: s.runtime.Resolver, Dialer: s.runtime.Dialer, MaxDuration: time.Minute, IdleTimeout: 90 * time.Second})
	if err != nil {
		return nil, err
	}
	if err := p.Close(); err != nil {
		return nil, err
	}
	out := make([]string, len(addrs))
	for i, ip := range addrs {
		out[i] = ip.String()
	}
	return out, nil
}
func (s *Service) startS3Proxy(ctx context.Context, t Target) (*safehttp.Proxy, error) {
	if t.View.S3 == nil {
		return nil, unavailable()
	}
	cfg, err := s3ProxyConfig(t.View.S3.Endpoint, t.View.S3.Bucket, s3Lookup(t.View.S3.PathStyle))
	if err != nil {
		return nil, err
	}
	var saved []netip.Addr
	for _, value := range t.SavedAddresses {
		ip, e := netip.ParseAddr(value)
		if e != nil {
			return nil, unavailable()
		}
		saved = append(saved, ip)
	}
	cfg.AllowPrivateNetwork = t.View.AllowPrivateNetwork
	cfg.SavedAddresses = saved
	cfg.Resolver = s.runtime.Resolver
	cfg.Dialer = s.runtime.Dialer
	cfg.MaxDuration = 48 * time.Hour
	cfg.IdleTimeout = 90 * time.Second
	return safehttp.StartProxy(ctx, cfg)
}
func (s *Service) openS3HTTP(ctx context.Context, t Target) (HTTPDoer, func(), error) {
	proxy, err := s.startS3Proxy(ctx, t)
	if err != nil {
		return nil, nil, unavailable()
	}
	proxyURL, err := url.Parse(proxy.URL())
	if err != nil {
		_ = proxy.Close()
		return nil, nil, unavailable()
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: s.runtime.RootCAs}, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, IdleConnTimeout: 90 * time.Second, MaxResponseHeaderBytes: 64 << 10, MaxIdleConns: 8, MaxConnsPerHost: 8}
	client := &http.Client{Transport: transport, Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return client, func() { transport.CloseIdleConnections(); _ = proxy.Close() }, nil
}
func (s *Service) fullTargetAccess(ctx context.Context, t Target, id string, key secret.Secret) (Repo, error) {
	if t.View.Kind == "gateway_disk" && t.View.Root != nil {
		return Repo{Location: filepath.Join(*t.View.Root, id), Password: key}, nil
	}
	if t.View.Kind != "gateway_s3" || t.View.S3 == nil {
		return Repo{}, unavailable()
	}
	proxy, err := s.startS3Proxy(ctx, t)
	if err != nil {
		return Repo{}, unavailable()
	}
	cred, err := s.targetSecret(t)
	if err != nil {
		_ = proxy.Close()
		return Repo{}, err
	}
	v := t.View.S3
	u, err := url.Parse(v.Endpoint)
	if err != nil {
		_ = proxy.Close()
		return Repo{}, unavailable()
	}
	u.Path = "/" + v.Bucket + "/"
	if v.Prefix != "" {
		u.Path += v.Prefix + "/"
	}
	u.Path += id
	lookup := s3Lookup(v.PathStyle)
	return Repo{Location: "s3:" + u.String(), Password: key, CACert: s.runtime.CACert, Proxy: secret.New(proxy.URL()), S3AccessKey: secret.New(v.AccessKeyId), S3SecretKey: cred, S3Region: v.Region, S3BucketLookup: lookup, close: func() { _ = proxy.Close() }}, nil
}

func s3Lookup(pathStyle bool) string {
	if pathStyle {
		return "path"
	}
	return "auto"
}

// s3ProxyConfig mirrors minio-go auto selection (coordinator N1). Self-hosted
// endpoints do not require wildcard DNS; explicit dns and AWS auto may use the
// exact bucket host in addition to the configured base host, never a wildcard.
func s3ProxyConfig(endpoint, bucket, lookup string) (safehttp.ProxyConfig, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return safehttp.ProxyConfig{}, validation("/s3/endpoint")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return safehttp.ProxyConfig{}, validation("/s3/endpoint")
	}
	if ip, e := netip.ParseAddr(host); e == nil && (!ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.Zone() != "") {
		return safehttp.ProxyConfig{}, validation("/s3/endpoint")
	}
	if lookup == "" {
		lookup = "auto"
	}
	effective := lookup
	if lookup == "auto" && !strings.HasSuffix(strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")), ".amazonaws.com") {
		effective = "path"
	}
	cfg := safehttp.ProxyConfig{Endpoint: u.Scheme + "://" + u.Host, S3BucketLookup: effective, IdleTimeout: 90 * time.Second}
	if effective == "dns" || effective == "auto" {
		cfg.S3Bucket = bucket
	}
	if _, err := safehttp.ProxyEndpoints(cfg); err != nil {
		return safehttp.ProxyConfig{}, err
	}
	return cfg, nil
}

func effectiveS3Path(endpoint string, path bool) bool {
	cfg, err := s3ProxyConfig(endpoint, "", s3Lookup(path))
	return err == nil && cfg.S3BucketLookup == "path"
}
