package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// runTLSCert writes ca.pem (the VM trusts it through cloud-init) and
// server.pem/server.key for the release host's IP address. Both are
// throwaway: they exist for one run and certify only the test address.
// With -ca-dir (TASK-0276) the CA persists there instead (ca.pem, ca.key
// 0600, two years): a host trusts it once, and every build gets a new
// server certificate from it.
func runTLSCert(args []string) error {
	fs := newFlags("tlscert")
	dir := fs.String("dir", "", "output directory")
	ip := fs.String("ip", "10.0.2.2", "the release host address as the VM sees it")
	caDir := fs.String("ca-dir", "", "keep the CA here and reuse it (created 0700 on first use)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	addr := net.ParseIP(*ip)
	if addr == nil {
		return fmt.Errorf("tlscert: %q is not an IP address", *ip)
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return err
	}
	now := time.Now()
	var (
		ca    *x509.Certificate
		caDER []byte
		caKey *ecdsa.PrivateKey
		err   error
	)
	if *caDir != "" {
		ca, caDER, caKey, err = persistentCA(*caDir, now)
	} else {
		ca, caDER, caKey, err = newCA(now, 7*24*time.Hour)
	}
	if err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return err
	}
	leaf := &x509.Certificate{
		SerialNumber: serial.Add(serial, big.NewInt(2)), Subject: pkix.Name{CommonName: *ip},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(7 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{addr, net.IPv4(127, 0, 0, 1)},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	write := func(name, typ string, der []byte, mode os.FileMode) error {
		return os.WriteFile(filepath.Join(*dir, name), pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), mode)
	}
	if err := write("ca.pem", "CERTIFICATE", caDER, 0o644); err != nil {
		return err
	}
	if err := write("server.pem", "CERTIFICATE", leafDER, 0o644); err != nil {
		return err
	}
	return write("server.key", "EC PRIVATE KEY", keyDER, 0o600)
}

// newCA creates a self-signed test CA valid for life.
func newCA(now time.Time, life time.Duration) (*x509.Certificate, []byte, *ecdsa.PrivateKey, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Halvo fresh-VM test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(life),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, nil, err
	}
	ca, err := x509.ParseCertificate(der)
	return ca, der, caKey, err
}

// persistentCA loads dir/ca.pem and dir/ca.key, or creates them (two
// years) when dir holds neither. A CA that expires within 30 days is an
// error: the hosts that trust it need the new one installed first.
func persistentCA(dir string, now time.Time) (*x509.Certificate, []byte, *ecdsa.PrivateKey, error) {
	certPath, keyPath := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca.key")
	certPEM, cerr := os.ReadFile(certPath) //nolint:gosec // the operator-given test CA directory
	keyPEM, kerr := os.ReadFile(keyPath)   //nolint:gosec // the operator-given test CA directory
	if errors.Is(cerr, os.ErrNotExist) && errors.Is(kerr, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, nil, nil, err
		}
		ca, der, key, err := newCA(now, 2*365*24*time.Hour)
		if err != nil {
			return nil, nil, nil, err
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, nil, nil, err
		}
		if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
			return nil, nil, nil, err
		}
		if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil { //nolint:gosec // a certificate
			return nil, nil, nil, err
		}
		return ca, der, key, nil
	}
	if cerr != nil || kerr != nil {
		return nil, nil, nil, fmt.Errorf("tlscert: %s needs both ca.pem and ca.key: %w", dir, errors.Join(cerr, kerr))
	}
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return nil, nil, nil, fmt.Errorf("tlscert: %s: ca.pem or ca.key is not PEM", dir)
	}
	ca, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, nil, err
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("tlscert: %s/ca.key: %w", dir, err)
	}
	if !key.PublicKey.Equal(ca.PublicKey) {
		return nil, nil, nil, fmt.Errorf("tlscert: %s: ca.key does not belong to ca.pem", dir)
	}
	if now.Add(30 * 24 * time.Hour).After(ca.NotAfter) {
		return nil, nil, nil, fmt.Errorf("tlscert: the CA in %s expires %s; replace it and trust the new one on the hosts", dir, ca.NotAfter.Format(time.DateOnly))
	}
	return ca, cb.Bytes, key, nil
}

// runServe serves -root over HTTPS until it is stopped: the release layouts,
// the install scripts and the egg index of the run. Every request is logged
// (path and status only).
func runServe(ctx context.Context, args []string) error {
	fs := newFlags("serve")
	root := fs.String("root", "", "directory to serve")
	addr := fs.String("addr", "127.0.0.1:10444", "listen address")
	certFile := fs.String("cert", "", "server certificate")
	keyFile := fs.String("key", "", "server key")
	logFile := fs.String("log", "", "request log (default stderr)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	out := os.Stderr
	if *logFile != "" {
		f, err := os.OpenFile(*logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644) //nolint:gosec // the run's log
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		out = f
	}
	logger := log.New(out, "", log.LstdFlags|log.LUTC)
	cert, err := tls.LoadX509KeyPair(*certFile, *keyFile)
	if err != nil {
		return err
	}
	files := http.FileServer(http.Dir(*root))
	srv := &http.Server{
		Addr:              *addr,
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			files.ServeHTTP(rec, r)
			logger.Printf("%s %s %d", r.Method, r.URL.Path, rec.status)
		}),
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *addr)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	if err := srv.ServeTLS(ln, "", ""); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}
