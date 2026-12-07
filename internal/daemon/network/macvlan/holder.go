package macvlan

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
)

// HoldCommand is the halvod subcommand the sandbox runs (D4): it only
// waits for SIGTERM or SIGINT and exits 0.
const HoldCommand = "netns-hold"

// Hold is `halvod netns-hold`. As PID 1 of the sandbox it needs explicit
// handlers, or the kernel ignores the stop signal.
func Hold() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	<-signals
}

// maxHolderBytes bounds the files copied into the holder image.
const maxHolderBytes = 512 << 20

// HolderRootfs is the root filesystem of the local-only image
// halvo/netns-holder (D4, SPEC-0002 D15): the daemon's own binary at
// /halvod and, for a dynamically linked binary, its ELF interpreter and the
// shared libraries it needs (resolved from the standard library
// directories), at their absolute paths. digest is the SHA-256 of the tar
// and labels the image, so a different binary rebuilds it.
func HolderRootfs(executable string) (rootfs []byte, digest string, err error) {
	files := []string{}
	if err = collectELF(executable, &files, 0); err != nil {
		return nil, "", err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dirs := map[string]bool{}
	total := int64(0)
	add := func(name, source string) error {
		b, err := os.ReadFile(source) //nolint:gosec // the daemon's own binary and its system libraries
		if err != nil {
			return err
		}
		total += int64(len(b))
		if total > maxHolderBytes {
			return errors.New("macvlan: holder image too large")
		}
		for d := filepath.Dir(name); d != "/" && d != "."; d = filepath.Dir(d) {
			if !dirs[d] {
				dirs[d] = true
			}
		}
		return writeFile(tw, name, b)
	}
	// Directories first, sorted, so every parent exists.
	type entry struct{ name, source string }
	entries := []entry{{"/halvod", executable}}
	for _, f := range files[1:] {
		entries = append(entries, entry{f, f})
	}
	for _, e := range entries {
		for d := filepath.Dir(e.name); d != "/" && d != "."; d = filepath.Dir(d) {
			dirs[d] = true
		}
	}
	sorted := make([]string, 0, len(dirs))
	for d := range dirs {
		sorted = append(sorted, d)
	}
	slices.Sort(sorted)
	for _, d := range sorted {
		if err = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d[1:] + "/", Mode: 0o755}); err != nil {
			return nil, "", err
		}
	}
	for _, e := range entries {
		if err = add(e.name, e.source); err != nil {
			return nil, "", err
		}
	}
	if err = tw.Close(); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:]), nil
}

func writeFile(tw *tar.Writer, name string, b []byte) error {
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name[1:], Mode: 0o555, Size: int64(len(b))}); err != nil {
		return err
	}
	_, err := tw.Write(b)
	return err
}

// libraryDirs are searched for DT_NEEDED entries (glibc multiarch layouts).
var libraryDirs = []string{"/lib/x86_64-linux-gnu", "/usr/lib/x86_64-linux-gnu", "/lib/aarch64-linux-gnu", "/usr/lib/aarch64-linux-gnu", "/lib64", "/usr/lib64", "/lib", "/usr/lib"}

// collectELF appends path and, recursively, its interpreter and needed
// libraries to files (each once).
func collectELF(path string, files *[]string, depth int) error {
	if depth > 8 {
		return errors.New("macvlan: library dependencies too deep")
	}
	if slices.Contains(*files, path) {
		return nil
	}
	*files = append(*files, path)
	f, err := elf.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	for _, p := range f.Progs {
		if p.Type != elf.PT_INTERP {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(p.Open(), 4096))
		if err != nil {
			return err
		}
		interp := string(bytes.TrimRight(b, "\x00"))
		if !filepath.IsAbs(interp) {
			return errors.New("macvlan: relative ELF interpreter")
		}
		if err = collectELF(interp, files, depth+1); err != nil {
			return err
		}
	}
	libs, err := f.ImportedLibraries()
	if err != nil {
		return nil // static binary without a dynamic section
	}
	for _, lib := range libs {
		if filepath.Base(lib) != lib {
			return errors.New("macvlan: unexpected library path")
		}
		found := ""
		for _, d := range libraryDirs {
			candidate := filepath.Join(d, lib)
			if st, err := os.Stat(candidate); err == nil && st.Mode().IsRegular() {
				found = candidate
				break
			}
		}
		if found == "" {
			return errors.New("macvlan: shared library of the daemon binary not found: " + lib)
		}
		if err = collectELF(found, files, depth+1); err != nil {
			return err
		}
	}
	return nil
}
