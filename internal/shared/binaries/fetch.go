package binaries

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/atomicfile"
	"github.com/halvo/halvo/internal/shared/backoff"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Fetch verifies the distribution and executable before atomically publishing.
// Archive names are compared to the manifest, never used as filesystem paths.
func Fetch(ctx context.Context, name, platform, dir string) error {
	pins, e := Pins()
	if e != nil {
		return e
	}
	pin, ok := pins[name]
	if !ok {
		return ErrRequirement
	}
	asset, ok := pin.Assets[platform]
	if !ok {
		return ErrRequirement
	}
	if e = ValidatePin(name, pin, time.Now()); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	client, e := safehttp.NewPublic(safehttp.PublicConfig{MaxRedirects: 5})
	if e != nil {
		return e
	}
	defer client.CloseIdleConnections()
	data, e := download(ctx, client.Stream().Do, asset.URL)
	if e != nil {
		return e
	}
	return installArchive(name, asset, data, dir)
}

const (
	maxArchive       = 128 << 20
	downloadAttempts = 4
	// stallTimeout ends an attempt that received nothing for this long. It
	// leaves room for safehttp's dial, TLS and response header timeouts, which
	// add up to 50 s.
	stallTimeout = time.Minute
)

var (
	errStalled = errors.New("no data received in time")
	// errPermanent marks a failure that another attempt cannot fix.
	errPermanent = errors.New("not retried")
)

type sender func(*http.Request) (*http.Response, error)

// download returns the body of url. A failed, interrupted or stalled transfer
// starts over with a growing delay, until downloadAttempts are used up or ctx
// ends. The caller verifies the content.
func download(ctx context.Context, do sender, url string) ([]byte, error) {
	delay := backoff.New(time.Second, 10*time.Second)
	for attempt := 1; ; attempt++ {
		data, err := downloadOnce(ctx, do, url)
		if err == nil {
			return data, nil
		}
		if attempt == downloadAttempts || errors.Is(err, errPermanent) || !backoff.Wait(ctx, delay.Next()) {
			return nil, fmt.Errorf("binary download failed after %d attempt(s): %w", attempt, err)
		}
	}
}

func downloadOnce(ctx context.Context, do sender, url string) ([]byte, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := time.AfterFunc(stallTimeout, func() { cancel(errStalled) })
	defer stall.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPermanent, err)
	}
	resp, err := do(req)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		for _, policy := range []error{safehttp.ErrBlockedAddress, safehttp.ErrWrongAuthority, safehttp.ErrRedirect} {
			if errors.Is(err, policy) {
				return nil, fmt.Errorf("%w: %w", errPermanent, err)
			}
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	stall.Reset(stallTimeout)
	switch code := resp.StatusCode; {
	case code == http.StatusOK:
	case code >= 500, code == http.StatusRequestTimeout, code == http.StatusTooManyRequests:
		return nil, fmt.Errorf("HTTP status %d", code)
	default:
		return nil, fmt.Errorf("%w: HTTP status %d", errPermanent, code)
	}
	body := readerFunc(func(p []byte) (int, error) {
		n, err := resp.Body.Read(p)
		if n > 0 {
			stall.Reset(stallTimeout)
		}
		return n, err
	})
	data, err := io.ReadAll(io.LimitReader(body, maxArchive+1))
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		return nil, err
	}
	if len(data) > maxArchive {
		return nil, fmt.Errorf("%w: archive too large", errPermanent)
	}
	return data, nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func installArchive(name string, asset Asset, data []byte, dir string) error {
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != asset.ArchiveSHA256 {
		return ErrRequirement
	}
	binary, notices, e := extract(asset, data)
	if e != nil {
		return e
	}
	digest = sha256.Sum256(binary)
	if hex.EncodeToString(digest[:]) != asset.SHA256 {
		return ErrRequirement
	}
	if e = os.MkdirAll(dir, 0o700); e != nil {
		return e
	}
	// Keep generated binary caches out of Git without changing repository config.
	if e = publish(dir, ".gitignore", []byte("*\n"), 0o600); e != nil {
		return e
	}
	if name == "rclone" {
		notices = append(notices, rcloneNotices)
	}
	for i, notice := range notices {
		if e = publish(dir, name+".NOTICE."+strconv.Itoa(i), notice, 0o600); e != nil {
			return e
		}
	}
	return publish(dir, name, binary, 0o700)
}

// rcloneNotices is generated from the exact binary's module build information;
// source module archives were checked against those recorded h1 sums.
//
//go:embed notices/rclone-1.76.0.txt
var rcloneNotices []byte

func extract(a Asset, data []byte) ([]byte, [][]byte, error) {
	var binary []byte
	notices := make([][]byte, 0)
	read := func(r io.Reader, max int64) ([]byte, error) {
		b, e := io.ReadAll(io.LimitReader(r, max+1))
		if e != nil || int64(len(b)) > max {
			return nil, ErrRequirement
		}
		return b, nil
	}
	wanted := func(name string) bool {
		for _, n := range a.Notices {
			if n == name {
				return true
			}
		}
		return false
	}
	switch {
	case strings.HasSuffix(a.URL, ".bz2"):
		b, e := read(bzip2.NewReader(bytes.NewReader(data)), 256<<20)
		return b, notices, e
	case strings.HasSuffix(a.URL, ".tar.gz"):
		gz, e := gzip.NewReader(bytes.NewReader(data))
		if e != nil {
			return nil, nil, ErrRequirement
		}
		defer func() { _ = gz.Close() }()
		tr := tar.NewReader(gz)
		for n := 0; n < 1000; n++ {
			h, e := tr.Next()
			if errors.Is(e, io.EOF) {
				break
			}
			if e != nil {
				return nil, nil, ErrRequirement
			}
			if h.Name != a.Member && !wanted(h.Name) {
				continue
			}
			if h.Typeflag != tar.TypeReg {
				return nil, nil, ErrRequirement
			}
			max := int64(8 << 20)
			if h.Name == a.Member {
				max = 256 << 20
			}
			b, e := read(tr, max)
			if e != nil {
				return nil, nil, e
			}
			if h.Name == a.Member {
				if binary != nil {
					return nil, nil, ErrRequirement
				}
				binary = b
			} else {
				notices = append(notices, b)
			}
		}
	case strings.HasSuffix(a.URL, ".zip"):
		zr, e := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if e != nil || len(zr.File) > 1000 {
			return nil, nil, ErrRequirement
		}
		for _, f := range zr.File {
			if f.Name != a.Member && !wanted(f.Name) {
				continue
			}
			if !f.Mode().IsRegular() {
				return nil, nil, ErrRequirement
			}
			rc, e := f.Open()
			if e != nil {
				return nil, nil, ErrRequirement
			}
			max := int64(8 << 20)
			if f.Name == a.Member {
				max = 256 << 20
			}
			b, e := read(rc, max)
			_ = rc.Close()
			if e != nil {
				return nil, nil, e
			}
			if f.Name == a.Member {
				if binary != nil {
					return nil, nil, ErrRequirement
				}
				binary = b
			} else {
				notices = append(notices, b)
			}
		}
	default:
		return nil, nil, ErrRequirement
	}
	if len(binary) == 0 || len(notices) != len(a.Notices) {
		return nil, nil, ErrRequirement
	}
	return binary, notices, nil
}

func publish(dir, name string, data []byte, mode os.FileMode) error {
	return atomicfile.WriteFile(filepath.Join(dir, name), data, atomicfile.Options{Perm: mode})
}
