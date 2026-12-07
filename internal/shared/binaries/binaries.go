// Package binaries verifies the pinned, separately licensed backup executables.
package binaries

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrRequirement is safe to expose as host_requirement_failed.
var ErrRequirement = errors.New("host_requirement_failed: pinned binary verification failed")

//go:embed binaries.lock.json
var lockJSON []byte

// Asset records both the distribution archive and the extracted executable.
type Asset struct {
	URL           string   `json:"url"`
	ArchiveSHA256 string   `json:"archive_sha256"`
	SHA256        string   `json:"sha256"`
	Member        string   `json:"member"`
	Notices       []string `json:"notices"`
}

// Pin records the upstream release and its minimum acceptable security version.
type Pin struct {
	Version        string           `json:"version"`
	ReleaseDate    string           `json:"release_date"`
	License        string           `json:"license"`
	SecurityFloor  string           `json:"security_floor"`
	SecurityReview string           `json:"security_review"`
	Assets         map[string]Asset `json:"assets"`
}

// Pins returns an independent copy of the embedded manifest after policy checks.
func Pins() (map[string]Pin, error) {
	var pins map[string]Pin
	if json.Unmarshal(lockJSON, &pins) != nil {
		return nil, ErrRequirement
	}
	for _, name := range []string{"restic", "rest-server", "rclone"} {
		p, ok := pins[name]
		if !ok || validatePin(name, p, nil) != nil {
			return nil, ErrRequirement
		}
	}
	return pins, nil
}

// ValidatePin enforces the recorded floor, the non-downgradable floors and cooldown.
func ValidatePin(name string, p Pin, now time.Time) error {
	return validatePin(name, p, &now)
}
func validatePin(name string, p Pin, now *time.Time) error {
	floors := map[string]string{"restic": "0.19.1", "rest-server": "0.14.0", "rclone": "1.76.0"}
	floor, ok := floors[name]
	date, err := time.Parse(time.DateOnly, p.ReleaseDate)
	if !ok || err != nil || now != nil && now.Before(date.AddDate(0, 0, 14)) || !versionAtLeast(p.SecurityFloor, floor) || !versionAtLeast(p.Version, p.SecurityFloor) || p.SecurityReview == "" {
		return ErrRequirement
	}
	if (name == "rclone" && p.License != "MIT") || (name != "rclone" && p.License != "BSD-2-Clause") {
		return ErrRequirement
	}
	for _, platform := range []string{"linux/amd64", "linux/arm64"} {
		a, ok := p.Assets[platform]
		if !ok || !validHash(a.SHA256) || !validHash(a.ArchiveSHA256) || !strings.HasPrefix(a.URL, "https://") || (name == "rclone" && len(a.Notices) == 0) {
			return ErrRequirement
		}
	}
	return nil
}

func validHash(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && s == strings.ToLower(s)
}
func versionAtLeast(a, b string) bool {
	parse := func(s string) ([]int, error) {
		parts := strings.Split(s, ".")
		if len(parts) != 3 {
			return nil, ErrRequirement
		}
		out := make([]int, 3)
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 || strconv.Itoa(n) != p {
				return nil, ErrRequirement
			}
			out[i] = n
		}
		return out, nil
	}
	x, e1 := parse(a)
	y, e2 := parse(b)
	if e1 != nil || e2 != nil {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return true
}

type identity struct {
	dev      string
	ino      uint64
	size     int64
	modified time.Time
	changed  syscall.Timespec
}
type cached struct {
	id     identity
	digest string
}

var hashCache = struct {
	sync.Mutex
	values map[string]cached
}{values: make(map[string]cached)}

func fileIdentity(f *os.File) (identity, error) {
	s, err := f.Stat()
	if err != nil || !s.Mode().IsRegular() {
		return identity{}, ErrRequirement
	}
	st, ok := s.Sys().(*syscall.Stat_t)
	if !ok {
		return identity{}, ErrRequirement
	}
	return identity{dev: fmt.Sprint(st.Dev), ino: st.Ino, size: s.Size(), modified: s.ModTime(), changed: changeTime(st)}, nil
}

func verifyFile(f *os.File, expected string) error {
	before, err := fileIdentity(f)
	if err != nil {
		return ErrRequirement
	}
	key := f.Name()
	hashCache.Lock()
	c, hit := hashCache.values[key]
	hashCache.Unlock()
	if hit && c.id == before && c.digest == expected {
		return nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, 256<<20+1)); err != nil {
		return ErrRequirement
	}
	after, err := fileIdentity(f)
	digest := hex.EncodeToString(h.Sum(nil))
	if err != nil || before != after || digest != expected {
		return ErrRequirement
	}
	hashCache.Lock()
	if len(hashCache.values) >= 32 {
		clear(hashCache.values)
	}
	hashCache.values[key] = cached{before, digest}
	hashCache.Unlock()
	_, err = f.Seek(0, io.SeekStart)
	if err != nil {
		return ErrRequirement
	}
	return nil
}

// Open verifies an opened descriptor. Callers execute this descriptor on Linux,
// rather than resolving the configured path again after verification.
func Open(name, path string) (*os.File, error) {
	pins, err := Pins()
	if err != nil {
		return nil, err
	}
	p, ok := pins[name]
	if !ok {
		return nil, ErrRequirement
	}
	a, ok := p.Assets[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return nil, ErrRequirement
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, ErrRequirement
	}
	defer func() { _ = root.Close() }()
	directory, err := root.Stat(".")
	if err != nil || !trustedOwnerMode(directory) {
		return nil, ErrRequirement
	}
	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, ErrRequirement
	}
	stat, err := f.Stat()
	if err != nil || stat.Mode().Perm()&0o111 == 0 || !trustedOwnerMode(stat) {
		_ = f.Close()
		return nil, ErrRequirement
	}
	if err := verifyFile(f, a.SHA256); err != nil {
		_ = f.Close()
		return nil, err
	}
	stat, err = f.Stat()
	directory, dirErr := root.Stat(".")
	if err != nil || dirErr != nil || !trustedOwnerMode(stat) || !trustedOwnerMode(directory) {
		_ = f.Close()
		return nil, ErrRequirement
	}
	return f, nil
}

// Only root and the service account may mutate the executable or its parent.
// FD execution protects path lookup; this policy excludes other local writers
// that could otherwise modify the same inode between hashing and execve.
func trustedOwnerMode(info os.FileInfo) bool {
	if info.Mode().Perm()&0o022 != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && (st.Uid == 0 || fmt.Sprint(st.Uid) == strconv.Itoa(os.Geteuid()))
}

// Verify checks the configured executable against the current platform's pin.
func Verify(name, path string) error {
	f, err := Open(name, path)
	if err != nil {
		return err
	}
	return f.Close()
}

// Platform returns the Linux development target, including on macOS.
func Platform() string { return "linux/" + runtime.GOARCH }
