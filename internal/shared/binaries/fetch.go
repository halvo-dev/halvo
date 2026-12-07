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
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/atomicfile"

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
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if e != nil {
		return ErrRequirement
	}
	resp, e := client.Stream().Do(req)
	if e != nil {
		return errors.New("binary download failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return errors.New("binary download rejected")
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, 128<<20+1))
	if e != nil || len(data) > 128<<20 {
		return ErrRequirement
	}
	return installArchive(name, asset, data, dir)
}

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
