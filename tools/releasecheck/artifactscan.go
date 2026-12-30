package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The artifact secret scan (criterion 14, every profile; TASK-0613): after
// `task release:build`, every file below dist/releases/<version> is read,
// gzip and bzip2 streams are decompressed, tar archives (the tarballs, the
// OCI image archives and their layers) are walked member by member, and
// .deb packages are unpacked with the system `dpkg-deb` (their payload is
// zstd, which the standard library cannot read). Private-key material
// anywhere fails the criterion; the report names the file and the kind of
// key, never its bytes. Anything that cannot be read is a failure too, so
// an unscannable artifact never passes silently. The only files accepted
// without a look inside are the pinned ones of a source archive
// (sourcescan.go).
const (
	scanMaxDepth   = 6
	scanMaxEntries = 200000
	scanMaxBytes   = 16 << 30 // all decompressed bytes of one release
	scanChunk      = 1 << 20
	// scanMaxZipBytes bounds a ZIP archive inside another archive, which is
	// read into memory for archive/zip.
	scanMaxZipBytes = 512 << 20
	// scanCarry is kept from the previous chunk so a key that spans two
	// reads is still seen whole; a PEM RSA-8192 key is about 6.5 KiB.
	scanCarry = 32 << 10
)

// lookPath finds dpkg-deb; tests replace it to prove the fail-closed path.
var lookPath = exec.LookPath

var (
	pemBegin = regexp.MustCompile(`-----BEGIN ((?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?)-----`)
	// A minisign secret key file: its comment line, then the base64 key
	// starting with "EdSc"+"B2" (encrypted) or "Ed\0\0"+"B2" (unencrypted).
	// The prefixes are assembled so this file does not hold the markers
	// that TestNoPrivateKeyMaterialInRepository refuses.
	minisignSecret = regexp.MustCompile(`untrusted comment: [^\r\n]{0,200}\r?\n(?:RWRTY0` + `Iy|RWQAAE` + `Iy)[A-Za-z0-9+/]{100,}`)
	pemBody        = regexp.MustCompile(`^[A-Za-z0-9+/=\s:,\-]*$`)
)

// findSecret reports the kind of private key in b, or "".
func findSecret(b []byte) string {
	for _, m := range pemBegin.FindAllSubmatchIndex(b, -1) {
		kind := string(b[m[2]:m[3]])
		rest := b[m[1]:min(len(b), m[1]+scanCarry)]
		end := bytes.Index(rest, []byte("-----END "+kind+"-----"))
		if end < 0 {
			continue
		}
		body := rest[:end]
		if pemBody.Match(body) && base64Chars(body) >= 64 {
			return "PEM " + kind
		}
	}
	if minisignSecret.Match(b) {
		return "minisign secret key"
	}
	return ""
}

func base64Chars(b []byte) int {
	n := 0
	for _, c := range b {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' {
			n++
		}
	}
	return n
}

type artifactScanner struct {
	problems []string
	entries  int
	total    int64
	timeout  time.Duration
}

// scanArtifacts scans the release directory dir and returns every finding.
// sources are the source archives it must hold, with their pinned files.
func scanArtifacts(dir string, timeout time.Duration, sources pinnedArchives) error {
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	s := &artifactScanner{timeout: timeout}
	files := 0
	missing := maps.Clone(sources)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		switch {
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			s.problems = append(s.problems, rel+": not a regular file; artifacts must not contain links or special files")
			return nil
		}
		files++
		var scanErr error
		if pins, ok := sources[rel]; ok {
			delete(missing, rel)
			scanErr = s.scanSourceArchive(path, rel, pins)
		} else {
			scanErr = s.scanFile(path, rel)
		}
		if scanErr != nil {
			s.problems = append(s.problems, scanErr.Error())
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("artifact secret scan: cannot read the release artifacts: %w", err)
	}
	if files == 0 {
		return fmt.Errorf("artifact secret scan: no release artifacts in %s", dir)
	}
	for _, name := range slices.Sorted(maps.Keys(missing)) {
		s.problems = append(s.problems, name+": missing; the release must carry the source packages")
	}
	return problemsError(s.problems)
}

func (s *artifactScanner) scanFile(path, name string) error {
	f, err := os.Open(path) //nolint:gosec // build output below dist/, never a credential path
	if err != nil {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, 8)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	// The format is decided by the content, never by the file name.
	switch {
	case bytes.HasPrefix(head, arMagic):
		return s.scanDeb(path, name)
	case isZip(head):
		info, err := f.Stat()
		if err != nil {
			return fmt.Errorf("artifact secret scan: %s: %w", name, err)
		}
		zr, err := zip.NewReader(f, info.Size())
		if err != nil {
			return fmt.Errorf("artifact secret scan: %s: cannot open the ZIP archive: %w", name, err)
		}
		return s.scanZip(zr, name, 0)
	}
	return s.scanStream(f, name, 0)
}

// scanDeb scans the control and data archives of a .deb as dpkg-deb
// writes them: uncompressed tar streams.
func (s *artifactScanner) scanDeb(path, name string) error {
	tool, err := lookPath("dpkg-deb")
	if err != nil {
		return fmt.Errorf("artifact secret scan: %s: dpkg-deb not found (install dpkg): the .deb payload cannot be scanned: %w", name, err)
	}
	for _, mode := range []string{"--ctrl-tarfile", "--fsys-tarfile"} {
		if err := s.scanCommand(name+" ("+mode+")", tool, mode, path); err != nil {
			return err
		}
	}
	return nil
}

func (s *artifactScanner) scanCommand(name, tool string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, args...) //nolint:gosec // fixed tool and mode; the path is a build output
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	scanErr := s.scanStream(out, name, 1)
	_, _ = io.Copy(io.Discard, out)
	waitErr := cmd.Wait()
	if scanErr != nil {
		return scanErr
	}
	if waitErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return fmt.Errorf("artifact secret scan: %s: dpkg-deb failed: %w %s", name, waitErr, msg)
	}
	return nil
}

var (
	arMagic = []byte("!<arch>\n")
	// refusedFormats are archive and compression formats the scan cannot
	// open with the standard library; any of them fails closed (TASK-0613
	// review). Only .deb packages are unpacked, by dpkg-deb, at the root.
	refusedFormats = []struct {
		name  string
		magic []byte
	}{
		{"zstd", []byte{0x28, 0xb5, 0x2f, 0xfd}},
		{"xz", []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}},
		{"lzip", []byte("LZIP")},
		{"lz4", []byte{0x04, 0x22, 0x4d, 0x18}},
		{"7z", []byte{'7', 'z', 0xbc, 0xaf, 0x27, 0x1c}},
		{"rar", []byte("Rar!\x1a\x07")},
		{"Unix compress", []byte{0x1f, 0x9d}},
		{"cpio", []byte("070701")},
		{"cpio", []byte("070702")},
		{"cpio", []byte("070707")},
		{"cpio", []byte{0xc7, 0x71}},
		{"squashfs", []byte("hsqs")},
		{"ar (a nested .deb)", arMagic},
	}
)

func isZip(head []byte) bool {
	return bytes.HasPrefix(head, []byte("PK\x03\x04")) || bytes.HasPrefix(head, []byte("PK\x05\x06")) || bytes.HasPrefix(head, []byte("PK\x07\x08"))
}

func isBzip2(head []byte) bool {
	return len(head) >= 10 && bytes.HasPrefix(head, []byte("BZh")) && head[3] >= '1' && head[3] <= '9' &&
		(bytes.Equal(head[4:10], []byte{0x31, 0x41, 0x59, 0x26, 0x53, 0x59}) || bytes.Equal(head[4:10], []byte{0x17, 0x72, 0x45, 0x38, 0x50, 0x90}))
}

// isTar recognizes a tar header by its checksum, so ustar, GNU and legacy
// V7 archives (no "ustar" magic) are all walked member by member.
func isTar(head []byte) bool {
	if len(head) < 512 || head[0] == 0 {
		return false
	}
	field := strings.Trim(string(head[148:156]), " \x00")
	want, err := strconv.ParseInt(field, 8, 64)
	if field == "" || err != nil {
		return false
	}
	var unsigned, signed int64
	for i, b := range head[:512] {
		if i >= 148 && i < 156 {
			b = ' '
		}
		unsigned += int64(b)
		signed += int64(int8(b))
	}
	return want == unsigned || want == signed
}

// scanStream decompresses or unpacks r by its content and scans every
// plain byte stream. A compressed stream is read to its end, so its
// trailer and checksum are verified; any read or format error fails.
func (s *artifactScanner) scanStream(r io.Reader, name string, depth int) error {
	if depth > scanMaxDepth {
		return fmt.Errorf("artifact secret scan: %s: nested deeper than %d levels", name, scanMaxDepth)
	}
	br := bufio.NewReaderSize(r, 64<<10)
	head, err := br.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	for _, f := range refusedFormats {
		if bytes.HasPrefix(head, f.magic) {
			return fmt.Errorf("artifact secret scan: %s: %s data cannot be scanned (only .deb packages at the release root are unpacked, with dpkg-deb)", name, f.name)
		}
	}
	switch {
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		gz, err := gzip.NewReader(br)
		if err != nil {
			return fmt.Errorf("artifact secret scan: %s: %w", name, err)
		}
		return s.scanCompressed(gz, name, depth)
	case isBzip2(head):
		return s.scanCompressed(io.NopCloser(bzip2.NewReader(br)), name, depth)
	case isZip(head):
		return s.scanNestedZip(br, name, depth)
	case isTar(head):
		return s.scanTar(br, name, depth)
	}
	return s.scanBytes(br, name)
}

// scanCompressed scans a decompressed stream, then reads it to the end:
// only there do gzip and bzip2 check their trailer and checksum.
func (s *artifactScanner) scanCompressed(rc io.ReadCloser, name string, depth int) error {
	if err := s.scanStream(rc, name, depth+1); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, rc); err != nil {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	if err := rc.Close(); err != nil {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	return nil
}

func (s *artifactScanner) scanTar(r io.Reader, name string, depth int) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("artifact secret scan: %s: %w", name, err)
		}
		if s.entries++; s.entries > scanMaxEntries {
			return fmt.Errorf("artifact secret scan: more than %d archive entries", scanMaxEntries)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if err := s.scanStream(tr, name+":"+h.Name, depth+1); err != nil {
			return err
		}
	}
}

// scanNestedZip reads a ZIP archive inside another archive into memory
// (archive/zip needs random access), bounded by scanMaxZipBytes.
func (s *artifactScanner) scanNestedZip(r io.Reader, name string, depth int) error {
	data, err := io.ReadAll(io.LimitReader(r, scanMaxZipBytes+1))
	if err != nil {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	if len(data) > scanMaxZipBytes {
		return fmt.Errorf("artifact secret scan: %s: nested ZIP archive larger than %d bytes", name, scanMaxZipBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("artifact secret scan: %s: cannot open the ZIP archive: %w", name, err)
	}
	return s.scanZip(zr, name, depth)
}

// scanZip scans every member of a ZIP archive and reads each to its end,
// so archive/zip verifies its CRC-32. Members with a compression method
// other than store or deflate fail.
func (s *artifactScanner) scanZip(zr *zip.Reader, name string, depth int) error {
	for _, f := range zr.File {
		if s.entries++; s.entries > scanMaxEntries {
			return fmt.Errorf("artifact secret scan: more than %d archive entries", scanMaxEntries)
		}
		if f.FileInfo().IsDir() {
			continue
		}
		member := name + ":" + f.Name
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("artifact secret scan: %s: %w", member, err)
		}
		if err := s.scanCompressed(rc, member, depth); err != nil {
			_ = rc.Close()
			return err
		}
	}
	return nil
}

// fill reads into b until it is full or the stream ends. Only a clean end
// of the stream is io.EOF; every other error, including io.ErrUnexpectedEOF
// from a truncated decompressor, is returned as it is.
func fill(r io.Reader, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := r.Read(b[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func (s *artifactScanner) scanBytes(r io.Reader, name string) error {
	buf := make([]byte, scanCarry+scanChunk)
	carry := 0
	for {
		n, err := fill(r, buf[carry:])
		s.total += int64(n)
		if s.total > scanMaxBytes {
			return fmt.Errorf("artifact secret scan: more than %d decompressed bytes", int64(scanMaxBytes))
		}
		window := buf[:carry+n]
		if kind := findSecret(window); kind != "" {
			return fmt.Errorf("artifact secret scan: %s contains a %s", name, kind)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("artifact secret scan: %s: %w", name, err)
		}
		carry = min(scanCarry, len(window))
		copy(buf, window[len(window)-carry:])
	}
}
