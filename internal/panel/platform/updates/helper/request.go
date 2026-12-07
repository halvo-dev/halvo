package helper

import (
	"errors"
	"fmt"
	"io"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/panel/platform/updates"
)

// ErrNoRequest means request.json does not exist (nothing to do).
var ErrNoRequest = errors.New("helper: no update request")

// ErrRequestRefused matches every refused request (T-U02).
var ErrRequestRefused = errors.New("helper: update request refused")

// ReadRequest reads the panel's request (D10, D29, D39): the request
// directory is opened with O_NOFOLLOW|O_DIRECTORY and must be a directory
// owned by halvoUID; request.json is opened relative to it with O_NOFOLLOW
// and must be a regular file owned by halvoUID with at most
// updates.MaxRequestBytes. Nothing in the directory is created, renamed or
// removed; only the version and channel of the parsed request are trusted
// (the run ID names the journal entry).
func ReadRequest(dirPath string, halvoUID int) (updates.Request, error) {
	return readRequestFile(dirPath, updates.RequestFile, halvoUID)
}

// readRequestFile reads name (request.json or stage.json) as ReadRequest
// describes.
func readRequestFile(dirPath, name string, halvoUID int) (updates.Request, error) {
	fd, err := unix.Open(dirPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return updates.Request{}, ErrNoRequest
	}
	if err != nil {
		return updates.Request{}, fmt.Errorf("%w: request directory: %w", ErrRequestRefused, err)
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return updates.Request{}, fmt.Errorf("%w: %w", ErrRequestRefused, err)
	}
	if int(st.Uid) != halvoUID {
		return updates.Request{}, fmt.Errorf("%w: request directory owned by uid %d", ErrRequestRefused, st.Uid)
	}
	rfd, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return updates.Request{}, ErrNoRequest
	}
	if err != nil {
		// ELOOP: a symlink at the request.
		return updates.Request{}, fmt.Errorf("%w: %s: %w", ErrRequestRefused, name, err)
	}
	f := fileFromFD(rfd, dirPath+"/"+name)
	defer func() { _ = f.Close() }()
	if err := unix.Fstat(rfd, &st); err != nil {
		return updates.Request{}, fmt.Errorf("%w: %w", ErrRequestRefused, err)
	}
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFREG:
		return updates.Request{}, fmt.Errorf("%w: %s is not a regular file", ErrRequestRefused, name)
	case int(st.Uid) != halvoUID:
		return updates.Request{}, fmt.Errorf("%w: %s owned by uid %d", ErrRequestRefused, name, st.Uid)
	case st.Size > updates.MaxRequestBytes:
		return updates.Request{}, fmt.Errorf("%w: %s has %d bytes", ErrRequestRefused, name, st.Size)
	}
	data, err := io.ReadAll(io.LimitReader(f, updates.MaxRequestBytes+1))
	if err != nil {
		return updates.Request{}, fmt.Errorf("%w: %w", ErrRequestRefused, err)
	}
	r, err := updates.ParseRequest(data)
	if err != nil {
		return updates.Request{}, fmt.Errorf("%w: %w", ErrRequestRefused, err)
	}
	return r, nil
}
