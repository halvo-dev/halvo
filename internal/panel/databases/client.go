package databases

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/halvo/halvo/internal/shared/secret"
)

// Credential is the complete immutable pair pinned by a database operation.
type Credential struct {
	User     string
	Password secret.Secret
	Version  int64
}

type boundedConnector struct{ driver.Connector }

func (c boundedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, unreachable()
	}
	return conn, nil
}

// Client creates bounded SQL sessions. All connections, including reconnects,
// pass through safehttp; no DSN string containing a password is constructed.
type Client struct {
	Protection func(context.Context) (Protection, error)
	Resolver   Resolver
	mu         sync.Mutex
	gates      map[string]chan struct{}
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error { err := c.Conn.Close(); c.once.Do(c.release); return err }

func (c *Client) gate(address string) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gates == nil {
		c.gates = map[string]chan struct{}{}
	}
	if c.gates[address] == nil {
		c.gates[address] = make(chan struct{}, 4)
	}
	return c.gates[address]
}

func tlsConfig(h HostInput) (*tls.Config, error) {
	if h.TLSMode == "disabled" {
		return nil, nil
	}
	t := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: h.Host}
	if h.CAPEM != nil {
		t.RootCAs = x509.NewCertPool()
		if !t.RootCAs.AppendCertsFromPEM([]byte(*h.CAPEM)) {
			return nil, invalid("/ca_pem")
		}
	}
	switch h.TLSMode {
	case "verify_identity":
	case "required":
		t.InsecureSkipVerify = true // Explicit admin-selected encrypted, unverified mode.
	case "verify_ca":
		t.InsecureSkipVerify = true // VerifyConnection checks the chain without hostname matching.
		t.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return fmt.Errorf("databases: missing TLS certificate")
			}
			intermediates := x509.NewCertPool()
			for _, cert := range cs.PeerCertificates[1:] {
				intermediates.AddCert(cert)
			}
			_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: t.RootCAs, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
			return err
		}
	default:
		return nil, invalid("/tls_mode")
	}
	return t, nil
}

// Open opens a pool with at most four connections. The caller closes it when
// its operation ends; connect/read/write and statement deadlines are bounded.
func (c *Client) Open(ctx context.Context, h HostInput, credential Credential) (*sql.DB, error) {
	if c.Protection == nil {
		return nil, unreachable()
	}
	p, err := c.Protection(ctx)
	if err != nil {
		return nil, unreachable()
	}
	d, err := hostDialer(ctx, h, p, c.Resolver)
	if err != nil {
		return nil, err
	}
	dialHost := h.Host
	if h.TLSMode == "disabled" {
		as, err := resolve(ctx, c.Resolver, h.Host)
		if err != nil {
			return nil, err
		}
		for _, a := range as {
			allowed := a.IsLoopback()
			for _, entry := range h.ContainerAccess {
				if entry.Address == a.Unmap().String() && entry.Port == int64(h.Port) {
					allowed = true
				}
			}
			if !allowed {
				return nil, invalid("/tls_mode")
			}
		}
		// Plaintext is pinned to an approved literal, so DNS cannot rebind
		// between the TLS-mode eligibility check and safehttp's dial.
		dialHost = as[0].Unmap().String()
	}
	t, err := tlsConfig(h)
	if err != nil {
		return nil, err
	}
	cfg := mysql.NewConfig()
	// Driver diagnostic arguments can contain remote errors or SQL text.
	cfg.Logger = &mysql.NopLogger{}
	cfg.User, cfg.Passwd = credential.User, credential.Password.Reveal()
	cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(dialHost, strconv.Itoa(int(h.Port)))
	cfg.TLS = t
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = 5*time.Second, 30*time.Second, 30*time.Second
	cfg.AllowFallbackToPlaintext = false
	cfg.MultiStatements, cfg.AllowAllFiles, cfg.AllowCleartextPasswords = false, false, false
	gate := c.gate(net.JoinHostPort(h.Host, strconv.Itoa(int(h.Port))))
	cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		select {
		case gate <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		conn, err := d.DialContext(ctx, network, address)
		if err != nil {
			<-gate
			return nil, err
		}
		return &limitedConn{Conn: conn, release: func() { <-gate }}, nil
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, unreachable()
	}
	conn := sql.OpenDB(boundedConnector{connector})
	conn.SetMaxOpenConns(4)
	conn.SetMaxIdleConns(0)
	conn.SetConnMaxLifetime(time.Minute)
	return conn, nil
}

// Test performs the D51 probe through the same client used by saga sessions.
func (c *Client) Test(ctx context.Context, h HostInput, credential Credential) (Fingerprint, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := c.Open(ctx, h, credential)
	if err != nil {
		return Fingerprint{}, err
	}
	defer func() { _ = conn.Close() }()
	return Probe(ctx, conn)
}

func accessAddr(entryAddress string) (netip.Addr, error) { return netip.ParseAddr(entryAddress) }
