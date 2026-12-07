package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"
)

// dataCert is the data-path TLS certificate (SPEC-0011 D40): the listener
// serves the current one, Hello reports its SPKI SHA-256, and a change of
// the certificate files (an ACME renewal, SPEC-0012) is picked up by a poll
// and triggers a new Hello. A failed reload keeps the current certificate.
type dataCert struct {
	certFile, keyFile string
	onChange          func()
	logger            *slog.Logger

	mu    sync.RWMutex
	cert  *tls.Certificate
	spki  []byte
	stamp [2]fileStamp
}

// fileStamp is the SHA-256 of a file's content (N3: a same-size renewal
// within the mtime granularity is still seen); the files are small and read
// once per poll.
type fileStamp [sha256.Size]byte

const maxCertFile = 1 << 20

func stampOf(name string) (fileStamp, error) {
	f, err := os.Open(name) //nolint:gosec // operator-configured certificate path
	if err != nil {
		return fileStamp{}, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxCertFile+1))
	if err != nil {
		return fileStamp{}, err
	}
	if n > maxCertFile {
		return fileStamp{}, errors.New("halvod: TLS certificate file too large")
	}
	var s fileStamp
	h.Sum(s[:0])
	return s, nil
}

func loadDataCert(certFile, keyFile string, logger *slog.Logger) (*dataCert, error) {
	d := &dataCert{certFile: certFile, keyFile: keyFile, logger: logger}
	if _, err := d.reload(); err != nil {
		return nil, err
	}
	return d, nil
}

// spkiSHA256 is the SHA-256 of the leaf certificate's SubjectPublicKeyInfo.
func spkiSHA256(cert *tls.Certificate) ([]byte, error) {
	if cert == nil || len(cert.Certificate) == 0 {
		return nil, errors.New("halvod: empty TLS certificate")
	}
	leaf := cert.Leaf
	if leaf == nil {
		var err error
		if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return nil, err
		}
	}
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	return sum[:], nil
}

// reload reads the files when they changed; changed reports a new key.
func (d *dataCert) reload() (changed bool, err error) {
	a, err := stampOf(d.certFile)
	if err != nil {
		return false, err
	}
	b, err := stampOf(d.keyFile)
	if err != nil {
		return false, err
	}
	d.mu.RLock()
	same := d.cert != nil && d.stamp == [2]fileStamp{a, b}
	d.mu.RUnlock()
	if same {
		return false, nil
	}
	cert, err := tls.LoadX509KeyPair(d.certFile, d.keyFile)
	if err != nil {
		return false, errors.New("halvod: cannot load TLS certificate and key")
	}
	spki, err := spkiSHA256(&cert)
	if err != nil {
		return false, err
	}
	d.mu.Lock()
	changed = d.cert != nil && !bytes.Equal(d.spki, spki)
	d.cert, d.spki, d.stamp = &cert, spki, [2]fileStamp{a, b}
	d.mu.Unlock()
	return changed, nil
}

// GetCertificate serves the current certificate (tls.Config).
func (d *dataCert) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.cert, nil
}

// SPKI returns the current certificate's SPKI SHA-256 (32 bytes).
func (d *dataCert) SPKI() []byte {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return bytes.Clone(d.spki)
}

// check reloads once and reports a key change.
func (d *dataCert) check() {
	changed, err := d.reload()
	if err != nil {
		d.logger.Warn("data-path TLS certificate not reloaded; the current one stays", "error", err.Error())
		return
	}
	if changed {
		d.logger.Info("data-path TLS certificate changed; reconnecting to report it")
		if d.onChange != nil {
			d.onChange()
		}
	}
}

// Run polls the certificate files until ctx ends.
func (d *dataCert) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.check()
		}
	}
}
