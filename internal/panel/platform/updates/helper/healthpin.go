package helper

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// The health probe trusts exactly the panel's own certificates (S-16 group
// C review, TASK-0337 AC-02): the leaf the loopback endpoint presents must
// equal, byte for byte, a certificate the helper reads as root from the
// panel's certificate locations. Another program that binds the port while
// the panel is down (a local user, a leftover process) cannot pass the
// health check or receive the health token.

// DefaultHealthCerts are the panel's certificate locations: the
// self-signed directory and the ACME cache (internal/panel/tlsacme's
// DefaultSelfSignedDir and DefaultCacheDir; HALVO_TLS_DIR and
// HALVO_ACME_DIR change them in halvo.env, which the helper never reads,
// so update.env's HALVO_UPDATE_HEALTH_CERTS must then name them too).
var DefaultHealthCerts = []string{"/var/lib/halvo/tls", "/var/lib/halvo/acme"}

// healthCertsHint is the fix every pin refusal names (it reaches the
// failed run's error, the journal and halvo update status).
const healthCertsHint = "or the panel serves TLS files from other locations (HALVO_TLS_CERT_FILE, HALVO_TLS_DIR or HALVO_ACME_DIR in /etc/halvo/halvo.env): name them in " +
	KeyHealthCerts + " in /etc/halvo/update.env (docs/operator/updates.md)"

// Bounds of the certificate reads (S-07).
const (
	maxPinFiles     = 64
	maxPinFileBytes = 64 << 10
)

// errNoPanelCertificate means no certificate was found to pin; the probe
// then fails closed.
var errNoPanelCertificate = errors.New("no panel certificate found to pin")

// panelCertPins reads the SHA-256 of the leaf (first CERTIFICATE block) of
// every certificate at paths: a directory contributes its regular *.crt
// files (symlinks in it are skipped), a file itself. A path named in
// update.env itself is resolved once (root chose it; certbot's live/
// files are symlinks into archive/). Unreadable entries are skipped;
// finding none is errNoPanelCertificate.
func panelCertPins(paths []string) (map[[32]byte]bool, error) {
	pins := map[[32]byte]bool{}
	files := 0
	add := func(p string) {
		if files >= maxPinFiles {
			return
		}
		files++
		if sum, ok := leafSHA256(p); ok {
			pins[sum] = true
		}
	}
	for _, named := range paths {
		p, err := filepath.EvalSymlinks(named)
		if err != nil {
			continue
		}
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		switch {
		case fi.IsDir():
			ents, err := os.ReadDir(p)
			if err != nil {
				continue
			}
			for _, e := range ents {
				if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".crt") {
					add(filepath.Join(p, e.Name()))
				}
			}
		case fi.Mode().IsRegular():
			add(p)
		}
	}
	if len(pins) == 0 {
		return nil, fmt.Errorf("%w in %s", errNoPanelCertificate, strings.Join(paths, ", "))
	}
	return pins, nil
}

// leafSHA256 reads the first CERTIFICATE PEM block of a regular file
// (never through a symlink).
func leafSHA256(p string) ([32]byte, bool) {
	// O_NONBLOCK: opening a FIFO planted under this name must not block
	// the helper; the regular-file check below then refuses it.
	f, err := os.OpenFile(p, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0) //nolint:gosec // root-read certificate of the panel's own directories
	if err != nil {
		return [32]byte{}, false
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return [32]byte{}, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPinFileBytes+1))
	if err != nil || len(data) > maxPinFileBytes {
		return [32]byte{}, false
	}
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			return [32]byte{}, false
		}
		if b.Type == "CERTIFICATE" {
			return sha256.Sum256(b.Bytes), true
		}
	}
}

// pinnedTLSConfig accepts exactly a leaf certificate found at paths, read
// again on every handshake (ACME renews the certificate while the helper
// runs). The chain and host name are not verified: the exact leaf pin
// replaces them (the panel's self-signed certificate names no loopback
// address, and its ACME certificate names only the domain).
func pinnedTLSConfig(paths []string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, //nolint:gosec // replaced by the exact certificate pin of VerifyConnection
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("health: the endpoint presented no certificate")
			}
			pins, err := panelCertPins(paths)
			if err != nil {
				return fmt.Errorf("health: %w: %s", err, healthCertsHint)
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if !pins[sum] {
				return fmt.Errorf("health: the endpoint's certificate (SHA-256 %s) is none of the panel's certificates in %s: another program may listen on the port, %s",
					hex.EncodeToString(sum[:]), strings.Join(paths, ", "), healthCertsHint)
			}
			return nil
		},
	}
}
