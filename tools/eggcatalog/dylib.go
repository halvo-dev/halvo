package main

import (
	"debug/macho"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Load commands that name a library the dynamic loader opens.
const (
	lcLoadDylib       macho.LoadCmd = 0xc
	lcLoadWeakDylib   macho.LoadCmd = 0x80000018
	lcReexportDylib   macho.LoadCmd = 0x8000001f
	lcLazyLoadDylib   macho.LoadCmd = 0x20
	lcLoadUpwardDylib macho.LoadCmd = 0x80000023
)

// maxLibraryDepth bounds the walk through libraries that load libraries.
const maxLibraryDepth = 8

// checkLinkedLibraries refuses a Mach-O program that loads a library an
// unprivileged user could replace (TASK-0337 review round 2): every
// library must be a system library (/usr/lib, /System) or pass
// checkTrustedPath, recursively. A Homebrew minisign loads libsodium from
// /opt/homebrew, which the admin user owns. @rpath cannot be resolved
// safely and is refused; @executable_path and @loader_path resolve
// against the program's or library's directory. Files that are not Mach-O
// (ELF on Linux, scripts) are not inspected here.
func checkLinkedLibraries(p string) error {
	return checkLibrariesOf(p, filepath.Dir(p), 0, map[string]bool{})
}

func checkLibrariesOf(p, exeDir string, depth int, seen map[string]bool) error {
	if seen[p] {
		return nil
	}
	seen[p] = true
	if depth > maxLibraryDepth {
		return fmt.Errorf("%s: libraries nested deeper than %d", p, maxLibraryDepth)
	}
	libs, err := machoLibraries(p)
	if err != nil {
		return err
	}
	for _, lib := range libs {
		if systemLibrary(lib) {
			continue
		}
		resolved := lib
		switch {
		case strings.HasPrefix(lib, "@executable_path/"):
			resolved = filepath.Join(exeDir, strings.TrimPrefix(lib, "@executable_path/"))
		case strings.HasPrefix(lib, "@loader_path/"):
			resolved = filepath.Join(filepath.Dir(p), strings.TrimPrefix(lib, "@loader_path/"))
		case strings.HasPrefix(lib, "@"):
			return fmt.Errorf("loads %s, which cannot be resolved safely: install a verified, statically linked build (docs/release.md)", lib)
		case !filepath.IsAbs(lib):
			return fmt.Errorf("loads the relative library %s", lib)
		}
		if err := checkTrustedPath(resolved); err != nil {
			return fmt.Errorf("loads %s, which is %w: install a verified, statically linked build (docs/release.md)", lib, err)
		}
		real, err := filepath.EvalSymlinks(resolved)
		if err != nil {
			return err
		}
		if err := checkLibrariesOf(real, exeDir, depth+1, seen); err != nil {
			return err
		}
	}
	return nil
}

// systemLibrary reports a library of the operating system (on current
// macOS these live in the dyld shared cache, not on disk). /System/Volumes
// is not: it holds the firmlinked data volume (/System/Volumes/Data/opt/
// homebrew is /opt/homebrew) and other writable volumes, so a library
// there goes through checkTrustedPath like any other (TASK-0341).
func systemLibrary(lib string) bool {
	clean := filepath.Clean(lib)
	if clean != lib || strings.HasPrefix(lib, "/System/Volumes/") {
		return false
	}
	return strings.HasPrefix(lib, "/usr/lib/") || strings.HasPrefix(lib, "/System/")
}

// machoLibraries lists the libraries every architecture of a Mach-O (thin
// or universal) file loads; nil for a file that is not Mach-O.
func machoLibraries(p string) ([]string, error) {
	var files []*macho.File
	if fat, err := macho.OpenFat(p); err == nil {
		defer func() { _ = fat.Close() }()
		for _, a := range fat.Arches {
			files = append(files, a.File)
		}
	} else if f, err := macho.Open(p); err == nil {
		defer func() { _ = f.Close() }()
		files = append(files, f)
	} else {
		return nil, nilIfFormat(err)
	}
	var out []string
	for _, f := range files {
		for _, l := range f.Loads {
			raw := l.Raw()
			if len(raw) < 12 {
				continue
			}
			switch macho.LoadCmd(f.ByteOrder.Uint32(raw[0:4])) {
			case lcLoadDylib, lcLoadWeakDylib, lcReexportDylib, lcLazyLoadDylib, lcLoadUpwardDylib:
			default:
				continue
			}
			off := f.ByteOrder.Uint32(raw[8:12])
			if int(off) >= len(raw) {
				return nil, fmt.Errorf("%s: malformed library load command", p)
			}
			name := raw[off:]
			if i := strings.IndexByte(string(name), 0); i >= 0 {
				name = name[:i]
			}
			out = append(out, string(name))
		}
	}
	return out, nil
}

// nilIfFormat turns "not a Mach-O file" into no error.
func nilIfFormat(err error) error {
	if _, ok := errors.AsType[*macho.FormatError](err); ok {
		return nil
	}
	return err
}
