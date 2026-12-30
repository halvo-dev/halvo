package main

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Every release carries the Debian source packages of the daemon image
// (TASK-0684): of the packages whose files the Dockerfile copies and of those
// in the distroless base. source-packages.txt pins every file by SHA-256, so
// the archive follows from the source tree and the epoch alone, and the
// rebuild compares it byte for byte.

const (
	// sourceLockName is the list of source files in the image's directory, one
	// per line: source package, version, size, SHA-256, path below
	// snapshotURL.
	sourceLockName = "source-packages.txt"
	snapshotURL    = "https://snapshot.debian.org/archive/"
	// sourceAttempts bounds the downloads of one file.
	sourceAttempts = 4
)

// sourceArchiveName is the archive in the release.
func sourceArchiveName(v string) string { return daemonImage.Name + "-sources_" + v + ".tar" }

// sourceArchiveReadme is README.txt of the archive.
const sourceArchiveReadme = `Source code of the Debian packages in the Halvo daemon image

This archive belongs to the images halvod_<version>_linux_<arch>.tar of the
same release. It holds the unmodified Debian source package of every Debian
package that a file in the image comes from.

  packages.txt         the packages of the files that Halvo copied into the
                       image: package, version, source package, source version.
                       The other source packages belong to the base image.
  source-packages.txt  every source file: source package, version, size,
                       SHA-256, path below ` + snapshotURL + `

"dpkg-source -x <file>.dsc" unpacks a source package.
`

// sourceFile is one file of a Debian source package.
type sourceFile struct {
	Size   int64
	SHA256 string
	Path   string // below snapshotURL
}

func (f sourceFile) name() string { return path.Base(f.Path) }

// sourceID names a source package, for example {"glibc", "2.41-12+deb13u4"}.
type sourceID struct{ Name, Version string }

func (s sourceID) String() string { return s.Name + " " + s.Version }

// sourceLock are the files of each source package.
type sourceLock map[sourceID][]sourceFile

var (
	sourceField = regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]+$`)
	sourcePath  = regexp.MustCompile(`^debian(?:-security)?/[0-9]{8}T[0-9]{6}Z/pool/(?:updates/)?main/[a-z0-9]+/[a-z0-9][a-z0-9.+-]+/[A-Za-z0-9][A-Za-z0-9._+~-]+$`)
	sha256Field = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// A rebuild without a source change (binNMU) adds +b<n> to the version of
	// the binary package only.
	binNMU = regexp.MustCompile(`\+b[0-9]+$`)
)

// readSourceLock reads the source files of the daemon image from the source
// tree src. Every package of packages.txt must have its source package in
// the list, in the version its binary was built from.
func readSourceLock(src string) (sourceLock, error) {
	dir := filepath.Join(src, filepath.FromSlash(daemonImage.Dir))
	data, err := os.ReadFile(filepath.Join(dir, sourceLockName)) //nolint:gosec // source file
	if err != nil {
		return nil, err
	}
	lock, err := parseSourceLock(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", sourceLockName, err)
	}
	if data, err = os.ReadFile(filepath.Join(dir, "packages.txt")); err != nil { //nolint:gosec // source file
		return nil, err
	}
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		if len(f) != 4 {
			return nil, fmt.Errorf("packages.txt: malformed line %q", line)
		}
		s := sourceID{f[2], f[3]}
		if binNMU.ReplaceAllString(f[1], "") != s.Version {
			return nil, fmt.Errorf("packages.txt: %s %s does not come from version %s of its source", f[0], f[1], s.Version)
		}
		if lock[s] == nil {
			return nil, fmt.Errorf("%s has no source package %s, which %s %s comes from", sourceLockName, s, f[0], f[1])
		}
	}
	return lock, nil
}

func parseSourceLock(data []byte) (sourceLock, error) {
	lock := sourceLock{}
	names := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		if len(f) != 5 || !sourceField.MatchString(f[0]) || !sha256Field.MatchString(f[3]) || !sourcePath.MatchString(f[4]) {
			return nil, fmt.Errorf("malformed line %q", line)
		}
		size, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil || size <= 0 || size > release.MaxArtifactBytes {
			return nil, fmt.Errorf("invalid size in line %q", line)
		}
		file := sourceFile{Size: size, SHA256: f[3], Path: f[4]}
		if names[file.name()] {
			return nil, fmt.Errorf("%s occurs twice", file.name())
		}
		names[file.name()] = true
		s := sourceID{f[0], f[1]}
		lock[s] = append(lock[s], file)
	}
	if len(lock) == 0 {
		return nil, errors.New("no source packages")
	}
	return lock, nil
}

// files returns every file, sorted by name.
func (l sourceLock) files() []sourceFile {
	files := slices.Concat(slices.Collect(maps.Values(l))...)
	slices.SortFunc(files, func(a, b sourceFile) int { return strings.Compare(a.name(), b.name()) })
	return files
}

// checkSourcePackage compares the .dsc of a source package, which data
// returns by name, with the list: it must describe exactly this source package
// in this version, and exactly the other files of it.
func checkSourcePackage(s sourceID, files []sourceFile, data func(name string) []byte) error {
	i := slices.IndexFunc(files, func(f sourceFile) bool { return strings.HasSuffix(f.name(), ".dsc") })
	if i < 0 {
		return fmt.Errorf("source package %s has no .dsc", s)
	}
	field := controlFields(data(files[i].name()))
	if got := (sourceID{field["Source"], field["Version"]}); got != s {
		return fmt.Errorf("%s describes the source package %s, want %s", files[i].name(), got, s)
	}
	want := map[string]bool{}
	for line := range strings.Lines(field["Checksums-Sha256"]) {
		if f := strings.Fields(line); len(f) > 0 {
			want[strings.Join(f, " ")] = true
		}
	}
	got := map[string]bool{}
	for j, f := range files {
		if j != i {
			got[fmt.Sprintf("%s %d %s", f.SHA256, f.Size, f.name())] = true
		}
	}
	if len(want) == 0 || !maps.Equal(got, want) {
		return fmt.Errorf("the files of source package %s are not those of its .dsc:\n%q, want\n%q", s, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	return nil
}

// controlFields returns the fields of the first paragraph of a Debian control
// file, also of a signed one (.dsc). A continuation line starts with a space
// and is added to its field.
func controlFields(data []byte) map[string]string {
	out := map[string]string{}
	name := ""
	for line := range strings.Lines(string(data)) {
		switch {
		case strings.HasPrefix(line, "-----BEGIN PGP SIGNED MESSAGE"), name == "" && strings.HasPrefix(line, "Hash:"):
			continue
		case strings.TrimSpace(line) == "":
			if name != "" {
				return out
			}
		case strings.HasPrefix(line, " "), strings.HasPrefix(line, "\t"):
			if name != "" {
				out[name] += "\n" + strings.TrimSpace(line)
			}
		default:
			if k, v, ok := strings.Cut(line, ":"); ok {
				name = k
				out[k] = strings.TrimSpace(v)
			}
		}
	}
	return out
}

// checkImageSources compares the Debian packages of a daemon image, by their
// dpkg entries, with the list: the source package of every one is in it, in
// the version the entry names (Source; without a version, or without the
// field, the source has that of the package), and nothing else is.
func checkImageSources(v *imageView, lock sourceLock) error {
	found := map[sourceID]bool{}
	for p, e := range v.Files {
		if !isDpkgStatus(p, e) {
			continue
		}
		field := controlFields(e.Data)
		s := sourceID{field["Package"], field["Version"]}
		if src := field["Source"]; src != "" {
			name, version, ok := strings.Cut(src, " (")
			s.Name = name
			if ok {
				s.Version = strings.TrimSuffix(version, ")")
			}
		}
		if lock[s] == nil {
			return fmt.Errorf("%s has no source package %s, which %s %s in the image comes from", sourceLockName, s, field["Package"], field["Version"])
		}
		found[s] = true
	}
	for s := range lock {
		if !found[s] {
			return fmt.Errorf("%s lists the source package %s, but the image has no package of it", sourceLockName, s)
		}
	}
	return nil
}

func isDpkgStatus(p string, e pkgEntry) bool {
	return strings.HasPrefix(p, "/var/lib/dpkg/status.d/") && !strings.HasSuffix(p, ".md5sums") && e.Type == tar.TypeReg
}

// writeSourceArchive writes the archive of the source packages into rel. The
// files come from dir; missing ones are downloaded into it.
func writeSourceArchive(ctx context.Context, o buildOptions, rel, dir string, stdout io.Writer) error {
	lock, err := readSourceLock(o.Src)
	if err != nil {
		return err
	}
	if err := fetchSources(ctx, nil, lock.files(), dir, stdout); err != nil {
		return err
	}
	entries := []tarEntry{{"README.txt", 0o644, []byte(sourceArchiveReadme)}}
	for _, n := range []string{"packages.txt", sourceLockName} {
		data, err := os.ReadFile(filepath.Join(o.Src, filepath.FromSlash(daemonImage.Dir), n)) //nolint:gosec // source file
		if err != nil {
			return err
		}
		entries = append(entries, tarEntry{n, 0o644, data})
	}
	content := map[string][]byte{}
	for _, f := range lock.files() {
		// Read once: what is checked is what is written.
		data, err := readLimitedFile(filepath.Join(dir, f.name()), f.Size)
		if err != nil {
			return err
		}
		if err := f.check(int64(len(data)), sha256Hex(data)); err != nil {
			return err
		}
		content[f.name()] = data
		entries = append(entries, tarEntry{f.name(), 0o644, data})
	}
	for s, files := range lock {
		if err := checkSourcePackage(s, files, func(name string) []byte { return content[name] }); err != nil {
			return err
		}
	}
	name := sourceArchiveName(o.Version)
	out, err := os.Create(filepath.Join(rel, name)) //nolint:gosec // release file
	if err != nil {
		return err
	}
	if err := writeTar(out, strings.TrimSuffix(name, ".tar"), entries, o.Epoch); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func (f sourceFile) check(size int64, sum string) error {
	if size != f.Size || sum != f.SHA256 {
		return fmt.Errorf("%s: %d bytes with SHA-256 %s, want %d with %s", f.name(), size, sum, f.Size, f.SHA256)
	}
	return nil
}

func (f sourceFile) checkFile(p string) error {
	sum, size, err := sha256File(p)
	if err != nil {
		return err
	}
	return f.check(size, sum)
}

// fetchSources downloads the files that dir does not hold yet, one after the
// other: the snapshot archive slows down clients with many connections.
func fetchSources(ctx context.Context, client httpDoer, files []sourceFile, dir string, stdout io.Writer) error {
	missing := slices.DeleteFunc(slices.Clone(files), func(f sourceFile) bool { return f.checkFile(filepath.Join(dir, f.name())) == nil })
	if len(missing) == 0 {
		return nil
	}
	if client == nil {
		c, err := safehttp.NewPublic(safehttp.PublicConfig{MaxRedirects: 5})
		if err != nil {
			return err
		}
		defer c.CloseIdleConnections()
		client = c.Stream()
	}
	_, _ = fmt.Fprintf(stdout, "fetch %d Debian source files from %s\n", len(missing), snapshotURL)
	for _, f := range missing {
		if err := fetchSource(ctx, client, f, dir); err != nil {
			return fmt.Errorf("source package file %s: %w", f.name(), err)
		}
	}
	return nil
}

// fetchSource needs no temporary name: whoever reads the file checks its
// content, and the next run fetches an incomplete one again.
func fetchSource(ctx context.Context, client httpDoer, f sourceFile, dir string) error {
	dst := filepath.Join(dir, f.name())
	u := snapshotURL + (&url.URL{Path: f.Path}).EscapedPath()
	delay := backoff.New(time.Second, 10*time.Second)
	for attempt := 1; ; attempt++ {
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		err := download(ctx, client, u, f.Size, dst)
		if err == nil {
			// Another content is no failed transfer; it stays wrong.
			return f.checkFile(dst)
		}
		if attempt == sourceAttempts || !backoff.Wait(ctx, delay.Next()) {
			return err
		}
	}
}

// unpackSources writes the source files in the release's archive to dir, so
// that the publish gate repeats the archive without another download. It
// refuses an archive that lacks one or holds another content.
func unpackSources(archive string, lock sourceLock, dir string) error {
	f, err := os.Open(archive) //nolint:gosec // release file
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	want := map[string]sourceFile{}
	for _, s := range lock.files() {
		want[s.name()] = s
	}
	for tr := tar.NewReader(f); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(archive), err)
		}
		s, ok := want[path.Base(h.Name)]
		if !ok || h.Typeflag != tar.TypeReg {
			continue // the comparison with the repeated archive finds it
		}
		data, err := readLimited(tr, s.Size)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", filepath.Base(archive), s.name(), err)
		}
		if err := s.check(int64(len(data)), sha256Hex(data)); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(archive), err)
		}
		if err := os.WriteFile(filepath.Join(dir, s.name()), data, 0o600); err != nil {
			return err
		}
		delete(want, s.name())
	}
	if len(want) > 0 {
		return fmt.Errorf("%s lacks %q", filepath.Base(archive), slices.Sorted(maps.Keys(want)))
	}
	return nil
}
