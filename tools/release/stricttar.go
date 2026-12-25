package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

const tarBlock = 512

// strictTar reads the only form of tar that release images have: ustar or
// old GNU headers with every field in place, no PAX or GNU extension, zero
// padding, an end marker and nothing after it. archive/tar accepts far more
// and hides some of it (it skips global PAX records and data after the end),
// and other readers disagree on what it means. Here every byte is checked or
// returned, except the times of the entries.
type strictTar struct {
	r    io.Reader
	off  int64 // read so far
	body int64 // unread bytes of the current entry
	pad  int64 // padding after them
}

// strictEntry is a file, directory or symlink. Name is as in the header.
type strictEntry struct {
	Name     string
	Type     byte // tar.TypeReg, tar.TypeDir or tar.TypeSymlink
	Mode     int64
	UID, GID int64
	Size     int64
	Link     string
	Offset   int64 // of the content in the tar
}

// Read reads the content of the current entry.
func (t *strictTar) Read(p []byte) (int, error) {
	if t.body == 0 {
		return 0, io.EOF
	}
	n, err := t.r.Read(p[:min(int64(len(p)), t.body)])
	t.off += int64(n)
	t.body -= int64(n)
	if err == io.EOF && t.body > 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// Next returns the next entry, or io.EOF after a complete archive.
func (t *strictTar) Next() (*strictEntry, error) {
	if _, err := io.Copy(io.Discard, t); err != nil {
		return nil, err
	}
	var block [tarBlock]byte
	if err := t.full(block[:t.pad]); err != nil {
		return nil, err
	}
	if !isZero(block[:t.pad]) {
		return nil, fmt.Errorf("data in the padding before offset %d", t.off)
	}
	t.pad = 0
	start := t.off
	if err := t.full(block[:]); err != nil {
		return nil, err
	}
	if isZero(block[:]) {
		return nil, t.end()
	}
	e, err := parseTarHeader(block[:])
	if err != nil {
		return nil, fmt.Errorf("tar header at offset %d (%s): %w", start, headerName(block[:]), err)
	}
	e.Offset = t.off
	t.body, t.pad = e.Size, (tarBlock-e.Size%tarBlock)%tarBlock
	return e, nil
}

func (t *strictTar) full(p []byte) error {
	n, err := io.ReadFull(t.r, p)
	t.off += int64(n)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("the tar has no end marker")
	}
	return err
}

// end checks what follows the first zero block: a second one and only zeros,
// at most maxSmallFile of them.
func (t *strictTar) end() error {
	var second [tarBlock]byte
	if err := t.full(second[:]); err != nil {
		return err
	}
	rest, err := io.ReadAll(io.LimitReader(t.r, maxSmallFile))
	if err != nil {
		return err
	}
	if !isZero(second[:]) || !isZero(rest) || len(rest) == maxSmallFile {
		return errors.New("data after the end of the tar")
	}
	return io.EOF
}

func isZero(b []byte) bool { return len(bytes.Trim(b, "\x00")) == 0 }

func headerName(h []byte) string {
	name, _, _ := bytes.Cut(h[:100], []byte{0})
	return strconv.Quote(string(name))
}

func parseTarHeader(h []byte) (*strictEntry, error) {
	if m := string(h[257:265]); m != "ustar\x0000" && m != "ustar  \x00" {
		return nil, fmt.Errorf("format %q is not ustar", m)
	}
	var sum int64
	for i, c := range h {
		if i >= 148 && i < 156 {
			c = ' '
		}
		sum += int64(c)
	}
	if string(h[148:156]) != fmt.Sprintf("%06o\x00 ", sum) {
		return nil, errors.New("wrong checksum")
	}
	// Docker goes by the numbers.
	for _, owner := range [][]byte{h[265:297], h[297:329]} {
		if s := string(bytes.TrimRight(owner, "\x00")); s != "" && s != "root" {
			return nil, fmt.Errorf("owner name %q", s)
		}
	}
	e := &strictEntry{Type: h[156]}
	if e.Type != tar.TypeReg && e.Type != tar.TypeDir && e.Type != tar.TypeSymlink {
		return nil, fmt.Errorf("entry type %q is not a file, directory or symlink", e.Type)
	}
	// The ustar name prefix and the fields of the old GNU format.
	if !isZero(h[345:]) {
		return nil, errors.New("header fields beyond the plain ones")
	}
	for _, f := range []struct {
		name string
		data []byte
		to   *string
	}{{"name", h[:100], &e.Name}, {"link target", h[157:257], &e.Link}} {
		s, rest, _ := bytes.Cut(f.data, []byte{0})
		if !isZero(rest) {
			return nil, fmt.Errorf("data after the %s", f.name)
		}
		if bytes.ContainsFunc(s, func(r rune) bool { return r < ' ' || r > '~' }) {
			return nil, fmt.Errorf("%s %q is not printable ASCII", f.name, s)
		}
		*f.to = string(s)
	}
	var mtime, major, minor int64
	for _, f := range []struct {
		name string
		data []byte
		to   *int64
	}{
		{"mode", h[100:108], &e.Mode},
		{"owner", h[108:116], &e.UID},
		{"group", h[116:124], &e.GID},
		{"size", h[124:136], &e.Size},
		{"time", h[136:148], &mtime},
		{"device", h[329:337], &major},
		{"device", h[337:345], &minor},
	} {
		s, rest, _ := bytes.Cut(f.data, []byte{0})
		if len(s) == 0 && f.name == "device" && isZero(rest) {
			continue
		}
		n, err := strconv.ParseUint(string(s), 8, 40)
		if err != nil || !isZero(rest) {
			return nil, fmt.Errorf("%s %q is not a plain octal number", f.name, f.data)
		}
		*f.to = int64(n)
	}
	switch {
	case e.Mode > 0o7777:
		return nil, fmt.Errorf("mode %o", e.Mode)
	case major != 0 || minor != 0:
		return nil, errors.New("a device number")
	case e.Type != tar.TypeReg && e.Size != 0:
		return nil, errors.New("content in an entry that is no file")
	case (e.Type == tar.TypeSymlink) != (e.Link != ""):
		return nil, fmt.Errorf("link target %q with type %q", e.Link, e.Type)
	case e.Type == tar.TypeDir != strings.HasSuffix(e.Name, "/"):
		return nil, errors.New("only and every directory ends in a slash")
	}
	return e, nil
}

// path returns the absolute path of an image layer's entry. Only relative
// names in their shortest form are accepted, with or without "./".
func (e *strictEntry) path() (string, error) {
	if e.Name == "./" {
		return "/", nil
	}
	p := "/" + strings.TrimPrefix(strings.TrimSuffix(e.Name, "/"), "./")
	if p == "/" || path.Clean(p) != p {
		return "", errors.New("not a clean relative path")
	}
	return p, nil
}
