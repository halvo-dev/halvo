package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
// an unscannable artifact never passes silently.
const (
	scanMaxDepth   = 6
	scanMaxEntries = 200000
	scanMaxBytes   = 16 << 30 // all decompressed bytes of one release
	scanChunk      = 1 << 20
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
func scanArtifacts(dir string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	s := &artifactScanner{timeout: timeout}
	files := 0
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
		if err := s.scanFile(path, rel); err != nil {
			s.problems = append(s.problems, err.Error())
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("artifact secret scan: cannot read the release artifacts: %w", err)
	}
	if files == 0 {
		return fmt.Errorf("artifact secret scan: no release artifacts in %s", dir)
	}
	return problemsError(s.problems)
}

func (s *artifactScanner) scanFile(path, name string) error {
	if strings.HasSuffix(name, ".deb") {
		return s.scanDeb(path, name)
	}
	f, err := os.Open(path) //nolint:gosec // build output below dist/, never a credential path
	if err != nil {
		return fmt.Errorf("artifact secret scan: %s: %w", name, err)
	}
	defer func() { _ = f.Close() }()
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

func isTar(head []byte) bool {
	return len(head) >= 262 && bytes.Equal(head[257:262], []byte("ustar"))
}

// scanStream decompresses or unpacks r by its content and scans every
// plain byte stream. It returns the first finding or read error.
func (s *artifactScanner) scanStream(r io.Reader, name string, depth int) error {
	if depth > scanMaxDepth {
		return fmt.Errorf("artifact secret scan: %s: nested deeper than %d levels", name, scanMaxDepth)
	}
	br := bufio.NewReaderSize(r, 64<<10)
	head, _ := br.Peek(512)
	switch {
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		gz, err := gzip.NewReader(br)
		if err != nil {
			return fmt.Errorf("artifact secret scan: %s: %w", name, err)
		}
		return s.scanStream(gz, name, depth+1)
	case bytes.HasPrefix(head, []byte("BZh")) && len(head) >= 10 && bytes.Equal(head[4:10], []byte{0x31, 0x41, 0x59, 0x26, 0x53, 0x59}):
		return s.scanStream(bzip2.NewReader(br), name, depth+1)
	case bytes.HasPrefix(head, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return fmt.Errorf("artifact secret scan: %s: zstd data cannot be scanned (only .deb payloads are unpacked, with dpkg-deb)", name)
	case bytes.HasPrefix(head, []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		return fmt.Errorf("artifact secret scan: %s: xz data cannot be scanned", name)
	case bytes.HasPrefix(head, []byte("!<arch>\n")) && depth > 0:
		return fmt.Errorf("artifact secret scan: %s: a nested ar archive cannot be scanned", name)
	case isTar(head):
		return s.scanTar(br, name, depth)
	}
	return s.scanBytes(br, name)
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

func (s *artifactScanner) scanBytes(r io.Reader, name string) error {
	buf := make([]byte, scanCarry+scanChunk)
	carry := 0
	for {
		n, err := io.ReadFull(r, buf[carry:])
		s.total += int64(n)
		if s.total > scanMaxBytes {
			return fmt.Errorf("artifact secret scan: more than %d decompressed bytes", int64(scanMaxBytes))
		}
		window := buf[:carry+n]
		if kind := findSecret(window); kind != "" {
			return fmt.Errorf("artifact secret scan: %s contains a %s", name, kind)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("artifact secret scan: %s: %w", name, err)
		}
		carry = min(scanCarry, len(window))
		copy(buf, window[len(window)-carry:])
	}
}
