package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The secret scan refuses xz, but nearly every Debian source package is an xz
// archive. These packages are public files of Debian that the source tree pins
// by SHA-256, so the scan accepts exactly the pinned files, and only in the
// archives that carry them (TASK-0684).

// sourceArchives maps the name of a source archive, without
// "_<version>.tar", to the list of its pinned files in the source tree.
var sourceArchives = map[string]string{
	"halvo-sources": "packaging/image-halvod/source-packages.txt",
}

// sourceDocuments are the other members of a source archive. They are scanned
// like every other file.
var sourceDocuments = []string{"README.txt", "packages-halvod.txt", "packages-halvo-panel.txt", "source-packages.txt"}

// pinnedFile is what the list says about one file.
type pinnedFile struct {
	size   int64
	sha256 string
}

// pinnedArchives holds the pinned files, by name, of each source archive, by
// its file name.
type pinnedArchives map[string]map[string]pinnedFile

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// readPinnedArchives reads the lists of the candidate checkout root.
func readPinnedArchives(root, version string, lists map[string]string) (pinnedArchives, error) {
	out := pinnedArchives{}
	for name, list := range lists {
		text, err := readFile(root, list)
		if err != nil {
			return nil, err
		}
		pins, err := parsePins(text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", list, err)
		}
		out[name+"_"+version+".tar"] = pins
	}
	return out, nil
}

// parsePins reads a list of source files: one per line with source package,
// version, size, SHA-256 and path.
func parsePins(text string) (map[string]pinnedFile, error) {
	pins := map[string]pinnedFile{}
	for line := range strings.Lines(text) {
		f := strings.Fields(line)
		if len(f) != 5 || !sha256Pattern.MatchString(f[3]) {
			return nil, fmt.Errorf("malformed line %q", line)
		}
		size, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil || size <= 0 {
			return nil, fmt.Errorf("invalid size in line %q", line)
		}
		name := path.Base(f[4])
		if _, ok := pins[name]; ok || slices.Contains(sourceDocuments, name) {
			return nil, fmt.Errorf("%s occurs twice", name)
		}
		pins[name] = pinnedFile{size: size, sha256: f[3]}
	}
	if len(pins) == 0 {
		return nil, errors.New("no source files")
	}
	return pins, nil
}

// scanSourceArchive scans a source archive. A member with the name, size and
// SHA-256 of a pinned file is accepted without a look inside. Every pinned
// file must be there once, and nothing else but the documents, which are
// scanned. Every other byte of the archive must follow from the names, modes
// and times of these files: PAX records, header fields without a use, the
// padding and data after the end are refused.
func (s *artifactScanner) scanSourceArchive(file, name string, pins map[string]pinnedFile) error {
	f, err := os.Open(file) //nolint:gosec // build output below dist/, never a credential path
	if err != nil {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	defer func() { _ = f.Close() }()
	again, err := os.Open(file) //nolint:gosec // the same file, read a second time
	if err != nil {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	defer func() { _ = again.Close() }()
	plain := &comparingWriter{name: name, want: bufio.NewReader(again)}
	tw := tar.NewWriter(plain)
	header := func(h *tar.Header) error {
		return tw.WriteHeader(&tar.Header{Typeflag: h.Typeflag, Name: h.Name, Mode: h.Mode, Size: h.Size, ModTime: h.ModTime, Format: tar.FormatUSTAR})
	}
	root := strings.TrimSuffix(name, ".tar") + "/"
	seen := map[string]bool{}
	for tr := tar.NewReader(f); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("artifact secret scan: %s: %w", name, err)
		}
		if s.entries++; s.entries > scanMaxEntries {
			return fmt.Errorf("artifact secret scan: more than %d archive entries", scanMaxEntries)
		}
		if h.Typeflag == tar.TypeDir && h.Name == root {
			if err := header(h); err != nil {
				return err
			}
			continue
		}
		member := name + ":" + h.Name
		base, inRoot := strings.CutPrefix(h.Name, root)
		pin, pinned := pins[base]
		switch {
		case !inRoot || h.Typeflag != tar.TypeReg || !pinned && !slices.Contains(sourceDocuments, base):
			return fmt.Errorf("artifact secret scan: %s is not in the list of source packages", member)
		case seen[base]:
			return fmt.Errorf("artifact secret scan: %s occurs twice", member)
		}
		seen[base] = true
		// The list bounds the read, not the archive.
		if pinned && h.Size != pin.size {
			return fmt.Errorf("artifact secret scan: %s has %d bytes, the list of source packages %d", member, h.Size, pin.size)
		}
		if err := header(h); err != nil {
			return err
		}
		if !pinned {
			// What the scan leaves unread is missing in tw, which refuses it.
			if err := s.scanStream(io.TeeReader(tr, tw), member, 1); err != nil {
				return err
			}
			continue
		}
		sum := sha256.New()
		if _, err := io.CopyN(io.MultiWriter(sum, tw), tr, pin.size); err != nil {
			return fmt.Errorf("artifact secret scan: %s: %w", member, err)
		}
		if got := hex.EncodeToString(sum.Sum(nil)); got != pin.sha256 {
			return fmt.Errorf("artifact secret scan: %s has %d bytes with SHA-256 %s, the list of source packages %d with %s", member, h.Size, got, pin.size, pin.sha256)
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if _, err := plain.want.ReadByte(); !errors.Is(err, io.EOF) {
		return plain.differs()
	}
	for _, base := range slices.Sorted(maps.Keys(pins)) {
		if !seen[base] {
			return fmt.Errorf("artifact secret scan: %s lacks %s of the list of source packages", name, base)
		}
	}
	return nil
}

// comparingWriter compares what is written to it with want.
type comparingWriter struct {
	name string
	want *bufio.Reader
	off  int64
}

func (c *comparingWriter) Write(p []byte) (int, error) {
	got := make([]byte, len(p))
	if _, err := io.ReadFull(c.want, got); err != nil || !bytes.Equal(got, p) {
		return 0, c.differs()
	}
	c.off += int64(len(p))
	return len(p), nil
}

func (c *comparingWriter) differs() error {
	return fmt.Errorf("artifact secret scan: %s holds data besides its files at or after offset %d (PAX records, padding or data after the end)", c.name, c.off)
}
