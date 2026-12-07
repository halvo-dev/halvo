package safehttp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// ProxyConfig binds one process's CONNECT proxy to one HTTPS endpoint. Private
// addresses must occur in both the saved DNS answer and the answer at startup;
// each connection resolves again and must stay inside that intersection.
type ProxyConfig struct {
	Endpoint            string
	AllowPrivateNetwork bool
	SavedAddresses      []netip.Addr
	Resolver            Resolver
	Dialer              Dialer
	MaxDuration         time.Duration
	// S3Bucket derives one exact additional authority for auto/dns lookup.
	// Empty preserves the single-endpoint API used by non-S3 callers.
	S3Bucket, S3BucketLookup string
	// IdleTimeout defaults to 90 seconds and may only be lowered.
	IdleTimeout time.Duration
}

// Proxy owns its listener and all hijacked tunnels. Close waits for teardown.
type Proxy struct {
	target       *authority
	targets      map[string]*authority
	resolver     Resolver
	dialer       Dialer
	private      map[netip.Addr]bool
	privateHosts map[string]map[netip.Addr]bool
	token        string
	url          string
	server       *http.Server
	listener     net.Listener
	ctx          context.Context
	cancel       context.CancelFunc
	mu           sync.Mutex
	connections  map[net.Conn]bool
	closing      bool
	wg           sync.WaitGroup
	slots        chan struct{}
	done         chan struct{}
	idle         time.Duration
}

func proxyTargets(cfg ProxyConfig) (map[string]*authority, error) {
	a, e := proxyAuthority(cfg.Endpoint)
	if e != nil {
		return nil, e
	}
	out := map[string]*authority{a.host: a}
	lookup := cfg.S3BucketLookup
	if lookup == "" {
		lookup = "auto"
	}
	if lookup != "auto" && lookup != "dns" && lookup != "path" {
		return nil, ErrWrongAuthority
	}
	if cfg.S3Bucket == "" {
		return out, nil
	}
	if lookup == "path" {
		return out, nil
	}
	if len(cfg.S3Bucket) > 63 {
		return nil, ErrWrongAuthority
	}
	for _, label := range strings.Split(cfg.S3Bucket, ".") {
		if len(label) == 0 || label[0] == '-' || label[len(label)-1] == '-' {
			return nil, ErrWrongAuthority
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return nil, ErrWrongAuthority
			}
		}
	}
	if lookup != "path" {
		if strings.Contains(a.host, ":") {
			return nil, ErrWrongAuthority
		}
		host := cfg.S3Bucket + "." + a.host
		if len(host) > 253 {
			return nil, ErrWrongAuthority
		}
		out[host] = &authority{scheme: a.scheme, host: host, port: a.port}
	}
	return out, nil
}

// ProxyEndpoints returns the exact endpoint URLs to resolve at target save
// time. SavedAddresses contains the union of those saved answers for private
// targets; startup and every CONNECT recheck each authority independently.
func ProxyEndpoints(cfg ProxyConfig) ([]string, error) {
	targets, e := proxyTargets(cfg)
	if e != nil {
		return nil, e
	}
	out := make([]string, 0, len(targets))
	for _, a := range targets {
		out = append(out, a.String())
	}
	slices.Sort(out)
	return out, nil
}

// ResolveEndpoint supplies the address set an administrator saves with a target.
// It never dials and does not widen the normal safehttp policy.
func ResolveEndpoint(ctx context.Context, endpoint string, resolver Resolver) ([]netip.Addr, error) {
	a, e := proxyAuthority(endpoint)
	if e != nil {
		return nil, e
	}
	return resolveProxy(ctx, a.host, resolverOr(resolver))
}
func proxyAuthority(endpoint string) (*authority, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, ErrWrongAuthority
	}
	return parseAuthority(u.Scheme + "://" + u.Host)
}
func resolveProxy(ctx context.Context, host string, resolver Resolver) ([]netip.Addr, error) {
	if ip, e := netip.ParseAddr(host); e == nil {
		return []netip.Addr{ip.Unmap()}, nil
	}
	addrs, e := resolver.LookupNetIP(ctx, "ip", host)
	if e != nil || len(addrs) == 0 || len(addrs) > 64 {
		return nil, ErrBlockedAddress
	}
	normalized := make([]netip.Addr, len(addrs))
	for i := range addrs {
		normalized[i] = addrs[i].Unmap()
	}
	return normalized, nil
}

// StartProxy listens only on IPv4 loopback with a random per-process credential.
func StartProxy(ctx context.Context, cfg ProxyConfig) (*Proxy, error) {
	a, e := proxyAuthority(cfg.Endpoint)
	if e != nil {
		return nil, e
	}
	targets, e := proxyTargets(cfg)
	if e != nil {
		return nil, e
	}
	if cfg.IdleTimeout < 0 || cfg.IdleTimeout > IdleConnTimeout {
		return nil, ErrWrongAuthority
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = IdleConnTimeout
	}
	if cfg.MaxDuration <= 0 || cfg.MaxDuration > 48*time.Hour {
		cfg.MaxDuration = 48 * time.Hour
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.MaxDuration)
	p := &Proxy{target: a, targets: targets, idle: cfg.IdleTimeout, resolver: resolverOr(cfg.Resolver), dialer: dialerOr(cfg.Dialer), private: make(map[netip.Addr]bool), privateHosts: make(map[string]map[netip.Addr]bool), ctx: ctx, cancel: cancel, connections: make(map[net.Conn]bool), slots: make(chan struct{}, 32), done: make(chan struct{})}
	saved := make(map[netip.Addr]bool)
	for _, ip := range cfg.SavedAddresses {
		saved[ip.Unmap()] = true
	}
	for _, target := range targets {
		p.privateHosts[target.host] = make(map[netip.Addr]bool)
		addrs, e := resolveProxy(ctx, target.host, p.resolver)
		if e != nil {
			cancel()
			return nil, e
		}
		for _, ip := range addrs {
			if cfg.AllowPrivateNetwork && saved[ip] && ip.IsPrivate() && (policy{}).check(ip) == nil {
				p.private[ip] = true
				p.privateHosts[target.host][ip] = true
			}
			if !p.allowedFor(target.host, ip) {
				cancel()
				return nil, ErrBlockedAddress
			}
		}
	}
	var nonce [32]byte
	if _, e = rand.Read(nonce[:]); e != nil {
		cancel()
		return nil, e
	}
	p.token = hex.EncodeToString(nonce[:])
	lc := net.ListenConfig{}
	p.listener, e = lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	if e != nil {
		cancel()
		return nil, e
	}
	u := url.URL{Scheme: "http", Host: p.listener.Addr().String(), User: url.UserPassword("halvo", p.token)}
	p.url = u.String()
	p.server = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { _ = p.server.Serve(p.listener); close(p.done) }()
	go func() { <-ctx.Done(); _ = p.Close() }()
	return p, nil
}

// URL is passed to the child only as HTTPS_PROXY, never as an argument.
func (p *Proxy) URL() string { return p.url }
func (p *Proxy) allowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	return (policy{public: true}).check(ip) == nil || p.private[ip] && ip.IsPrivate() && (policy{}).check(ip) == nil
}
func (p *Proxy) allowedFor(host string, ip netip.Addr) bool {
	ip = ip.Unmap()
	return (policy{public: true}).check(ip) == nil || p.privateHosts[host][ip] && p.allowed(ip)
}
func (p *Proxy) track(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing {
		return false
	}
	p.connections[c] = true
	return true
}
func (p *Proxy) untrack(c net.Conn) {
	_ = c.Close()
	p.mu.Lock()
	delete(p.connections, c)
	p.mu.Unlock()
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect || r.URL == nil || r.URL.Opaque != "" || r.URL.Path != "" || r.ContentLength > 0 || len(r.TransferEncoding) > 0 || r.Host != r.URL.Host {
		http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
		return
	}
	// CONNECT uses Proxy-Authorization, not an endpoint Authorization header.
	clone := r.Clone(r.Context())
	clone.Header = r.Header.Clone()
	clone.Header.Set("Authorization", r.Header.Get("Proxy-Authorization"))
	user, password, ok := clone.BasicAuth()
	if !ok || user != "halvo" || subtle.ConstantTimeCompare([]byte(password), []byte(p.token)) != 1 {
		w.Header().Set("Proxy-Authenticate", `Basic realm="halvo"`)
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	host, port, e := net.SplitHostPort(r.URL.Host)
	target := p.targets[strings.ToLower(host)]
	if e != nil || target == nil || port != target.port {
		http.Error(w, "endpoint refused", http.StatusForbidden)
		return
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	default:
		http.Error(w, "connection limit", http.StatusTooManyRequests)
		return
	}
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		http.Error(w, "proxy closed", http.StatusServiceUnavailable)
		return
	}
	p.wg.Add(1)
	p.mu.Unlock()
	defer p.wg.Done()
	ctx, cancel := context.WithTimeout(p.ctx, DialTimeout)
	defer cancel()
	addrs, e := resolveProxy(ctx, target.host, p.resolver)
	if e != nil {
		http.Error(w, "endpoint refused", http.StatusForbidden)
		return
	}
	for _, ip := range addrs {
		if !p.allowedFor(target.host, ip) {
			http.Error(w, "endpoint refused", http.StatusForbidden)
			return
		}
	}
	var remote net.Conn
	for _, ip := range addrs {
		remote, e = p.dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), target.port))
		if e != nil {
			continue
		}
		connected, e := netip.ParseAddrPort(remote.RemoteAddr().String())
		if e != nil || connected.Addr().Unmap() != ip || !p.allowedFor(target.host, connected.Addr()) {
			_ = remote.Close()
			http.Error(w, "endpoint refused", http.StatusForbidden)
			return
		}
		break
	}
	if remote == nil {
		http.Error(w, "connection failed", http.StatusBadGateway)
		return
	}
	if !p.track(remote) {
		_ = remote.Close()
		return
	}
	defer p.untrack(remote)
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "CONNECT unsupported", http.StatusInternalServerError)
		return
	}
	client, buffer, e := hijacker.Hijack()
	if e != nil {
		return
	}
	if !p.track(client) {
		_ = client.Close()
		return
	}
	defer p.untrack(client)
	deadline, _ := p.ctx.Deadline()
	tunnel := &idleTunnel{connections: []net.Conn{remote, client}, expires: deadline, idle: p.idle, now: time.Now}
	if tunnel.touch() != nil {
		return
	}
	if _, e = buffer.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); e != nil {
		return
	}
	if e = buffer.Flush(); e != nil {
		return
	}
	copyDone := make(chan struct{})
	remoteIO := &idleConnection{Conn: remote, tunnel: tunnel}
	clientIO := &idleConnection{Conn: client, tunnel: tunnel}
	// Preserve bytes already read with CONNECT, then route every later read
	// through the idle tracker rather than the hijacker's raw buffered reader.
	input := io.MultiReader(io.LimitReader(buffer.Reader, int64(buffer.Reader.Buffered())), clientIO)
	go func() { _, _ = io.Copy(remoteIO, input); _ = remote.Close(); _ = client.Close(); close(copyDone) }()
	_, _ = io.Copy(clientIO, remoteIO)
	_ = remote.Close()
	_ = client.Close()
	<-copyDone
}

func (p *Proxy) Close() error {
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		return nil
	}
	p.closing = true
	p.cancel()
	for c := range p.connections {
		_ = c.Close()
	}
	p.mu.Unlock()
	err := p.server.Close()
	p.wg.Wait()
	<-p.done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
