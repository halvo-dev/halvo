package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// Limits of the readers below. They read only files this tool or the
// release workflow produced, but stay bounded anyway (S-07).
const (
	maxMemberBytes = 512 << 20 // as release.MaxArtifactBytes
	maxSmallFile   = 1 << 20   // files kept in memory for content checks
	maxTarEntries  = 100000
)

// pkgEntry is one entry of a package's data archive or an image layer.
type pkgEntry struct {
	Type   byte
	Mode   int64
	UID    int
	GID    int
	SHA256 string
	Size   int64
	Link   string
	Data   []byte // only for regular files up to maxSmallFile
}

// debPackage is a parsed .deb.
type debPackage struct {
	Members []string            // ar member names in order
	Control map[string][]byte   // control.tar members (control, postinst, …)
	Data    map[string]pkgEntry // data.tar entries by absolute path
}

// readDeb parses a .deb: the ar container, control.tar.{gz,zst} and
// data.tar.{gz,zst}.
func readDeb(r io.Reader) (*debPackage, error) { return readDebKeep(r, keepSmall) }

// readDebKeep is readDeb keeping the bytes of the data files keep selects.
func readDebKeep(r io.Reader, keep func(string, int64) bool) (*debPackage, error) {
	p := &debPackage{Control: map[string][]byte{}, Data: map[string]pkgEntry{}}
	magic := make([]byte, 8)
	if _, err := io.ReadFull(r, magic); err != nil || string(magic) != "!<arch>\n" {
		return nil, errors.New("deb: not an ar archive")
	}
	hdr := make([]byte, 60)
	for {
		if _, err := io.ReadFull(r, hdr); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("deb: ar header: %w", err)
		}
		name := strings.TrimSuffix(strings.TrimSpace(string(hdr[0:16])), "/")
		size, err := strconv.ParseInt(strings.TrimSpace(string(hdr[48:58])), 10, 64)
		if err != nil || size < 0 || size > maxMemberBytes {
			return nil, fmt.Errorf("deb: member %q has a bad size", name)
		}
		body := io.LimitReader(r, size)
		p.Members = append(p.Members, name)
		switch {
		case strings.HasPrefix(name, "control.tar"):
			ents, err := readTarStream(body, name, keepAll)
			if err != nil {
				return nil, err
			}
			for n, e := range ents {
				if e.Type == tar.TypeReg {
					p.Control[strings.TrimPrefix(n, "/")] = e.Data
				}
			}
		case strings.HasPrefix(name, "data.tar"):
			if p.Data, err = readTarStream(body, name, keep); err != nil {
				return nil, err
			}
		}
		if _, err := io.Copy(io.Discard, body); err != nil {
			return nil, err
		}
		if size%2 == 1 {
			if _, err := io.ReadFull(r, make([]byte, 1)); err != nil {
				return nil, err
			}
		}
	}
	return p, nil
}

// Selectors of the file bytes readTarStream keeps.
func keepAll(string, int64) bool          { return true }
func keepSmall(_ string, size int64) bool { return size <= maxSmallFile }
func keepPath(want ...string) func(string, int64) bool {
	return func(p string, size int64) bool { return slices.Contains(want, p) || size <= maxSmallFile }
}

// readTarStream reads a tar (compressed as its name says) into entries
// keyed by the cleaned absolute path, keeping the bytes of the regular
// files keep selects (control archives are small and kept whole).
func readTarStream(r io.Reader, name string, keep func(string, int64) bool) (map[string]pkgEntry, error) {
	var tr *tar.Reader
	br := bufio.NewReader(r)
	r = br
	// OCI image layouts name blobs by digest only: sniff the compression.
	magic, _ := br.Peek(4)
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		name += ".gz"
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		name += ".zst"
	}
	switch {
	case strings.HasSuffix(name, ".gz"):
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, err
		}
		tr = tar.NewReader(gz)
	case strings.HasSuffix(name, ".zst"):
		zr, err := zstd.NewReader(r)
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		tr = tar.NewReader(zr)
	default:
		tr = tar.NewReader(r)
	}
	out := map[string]pkgEntry{}
	for i := 0; ; i++ {
		if i > maxTarEntries {
			return nil, errors.New("tar: too many entries")
		}
		h, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		p := path.Clean("/" + strings.TrimPrefix(h.Name, "./"))
		e := pkgEntry{Type: h.Typeflag, Mode: h.Mode, UID: h.Uid, GID: h.Gid, Size: h.Size, Link: h.Linkname}
		if h.Typeflag == tar.TypeReg {
			if h.Size > maxMemberBytes {
				return nil, fmt.Errorf("%s: %s too large", name, p)
			}
			sum := sha256.New()
			var kept bytes.Buffer
			w := io.Writer(sum)
			if keep(p, h.Size) {
				w = io.MultiWriter(sum, &kept)
			}
			if _, err := io.Copy(w, io.LimitReader(tr, maxMemberBytes)); err != nil {
				return nil, err
			}
			e.SHA256 = hex.EncodeToString(sum.Sum(nil))
			if keep(p, h.Size) {
				e.Data = kept.Bytes()
			}
		}
		out[p] = e
	}
}

// debFileBytes returns the bytes of file (an absolute path) in the .deb p.
func debFileBytes(p, file string) ([]byte, error) {
	f, err := os.Open(p) //nolint:gosec // release files
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	d, err := readDebKeep(f, keepPath(file))
	if err != nil {
		return nil, err
	}
	e, ok := d.Data[file]
	if !ok || e.Type != tar.TypeReg {
		return nil, fmt.Errorf("%s: no regular file %s", filepath.Base(p), file)
	}
	return e.Data, nil
}
