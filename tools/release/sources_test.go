package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/halvo/halvo/internal/shared/release"
)

// debianPackage is a line of packages.txt of the daemon image.
type debianPackage struct {
	Name, Version string
	Source        sourceID
}

func debianPackages(t *testing.T) []debianPackage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, daemonImage.Dir, "packages.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var out []debianPackage
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		if len(f) != 4 {
			t.Fatalf("packages.txt: %q", line)
		}
		out = append(out, debianPackage{f[0], f[1], sourceID{f[2], f[3]}})
	}
	return out
}

// fakeSourcePackages writes a small source package for every Debian package
// of a fixture's daemon image, always the same, and returns the matching list.
func fakeSourcePackages(t *testing.T) (dir, lock string) {
	t.Helper()
	dir = t.TempDir()
	ids := []sourceID{{"base-files", "13.8+deb13u7"}, {"netbase", "6.5"}}
	for _, p := range debianPackages(t) {
		if !slices.Contains(ids, p.Source) {
			ids = append(ids, p.Source)
		}
	}
	for _, s := range ids {
		file := s.Name + "_" + s.Version[strings.Index(s.Version, ":")+1:]
		source := "source of " + s.String() + "\n"
		dsc := fmt.Sprintf("-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\nFormat: 3.0 (quilt)\nSource: %s\nBinary: x\nVersion: %s\nChecksums-Sha256:\n %s %d %s.tar.xz\nFiles:\n 0 0 %[5]s.tar.xz\n\n-----BEGIN PGP SIGNATURE-----\n\nx\n",
			s.Name, s.Version, sha256Hex([]byte(source)), len(source), file)
		for name, content := range map[string]string{file + ".dsc": dsc, file + ".tar.xz": source} {
			writeFile(t, filepath.Join(dir, name), content)
			lock += fmt.Sprintf("%s %s %d %s debian/20260101T000000Z/pool/main/x/%s/%s\n", s.Name, s.Version, len(content), sha256Hex([]byte(content)), s.Name, name)
		}
	}
	return dir, lock
}

// The list in the source tree is complete and belongs to the snapshot of the
// Dockerfile.
// Task: TASK-0684 AC-01
func TestSourceLock(t *testing.T) {
	t.Parallel()
	lock, err := readSourceLock(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(imageDockerfile(t, daemonImage), "; day=")
	day, _, _ := strings.Cut(rest, ";")
	if !ok || day == "" {
		t.Fatal("no snapshot day in the Dockerfile")
	}
	for _, f := range lock.files() {
		if !strings.HasPrefix(f.Path, "debian/"+day+"/") && !strings.HasPrefix(f.Path, "debian-security/"+day+"/") {
			t.Errorf("%s is not from the snapshot %s of the Dockerfile", f.Path, day)
		}
	}
}

func TestSourceLockRefusals(t *testing.T) {
	t.Parallel()
	hash := strings.Repeat("ab", 32)
	good := "libmd 1.1.0-2 5 " + hash + " debian/20260101T000000Z/pool/main/libm/libmd/libmd_1.1.0-2.dsc\n"
	const pkgs = "libmd0 1.1.0-2+b1 libmd 1.1.0-2\n"
	for name, c := range map[string]struct{ lock, packages, err string }{
		"good":                       {good, pkgs, ""},
		"empty":                      {"", pkgs, "no source packages"},
		"another source version":     {strings.Replace(good, "1.1.0-2 5", "1.1.0-3 5", 1), pkgs, "no source package libmd 1.1.0-2"},
		"source of another binary":   {good, "libmd0 1.1.0-3 libmd 1.1.0-2\n", "does not come from version 1.1.0-2"},
		"rebuild of another version": {good, "libmd0 1.1.0-3+b1 libmd 1.1.0-2\n", "does not come from version 1.1.0-2"},
		"twice":                      {good + good, pkgs, "occurs twice"},
		"path out of the archive":    {strings.Replace(good, "libm/libmd/", "libm/../", 1), pkgs, "malformed line"},
		"another host":               {strings.Replace(good, "debian/2026", "https://example.invalid/2026", 1), pkgs, "malformed line"},
		"no size":                    {strings.Replace(good, " 5 ", " 0 ", 1), pkgs, "invalid size"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, daemonImage.Dir, sourceLockName), c.lock)
			writeFile(t, filepath.Join(dir, daemonImage.Dir, "packages.txt"), c.packages)
			_, err := readSourceLock(dir)
			if c.err == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			mustContain(t, err, c.err)
		})
	}
}

// The archive holds every source file unchanged, and a second build with
// other files in the directory is the same.
// Task: TASK-0684 AC-01
func TestSourceArchive(t *testing.T) {
	t.Parallel()
	src := newFixture(t, fixtureOptions{})
	dir, lockText := fakeSourcePackages(t)
	lock, err := parseSourceLock([]byte(lockText))
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := parseEpoch(t.Context(), src, "")
	if err != nil {
		t.Fatal(err)
	}
	o := buildOptions{buildSpec: buildSpec{Src: src, Version: "1.2.0", Epoch: epoch}}
	build := func() ([]byte, error) {
		rel := t.TempDir()
		if err := writeSourceArchive(t.Context(), o, rel, dir, io.Discard); err != nil {
			return nil, err
		}
		return os.ReadFile(filepath.Join(rel, "halvod-sources_1.2.0.tar")) //nolint:gosec // test file
	}
	first, err := build()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "other_1.0.tar.xz"), "of another version")
	if again, err := build(); err != nil || !bytes.Equal(first, again) {
		t.Fatalf("the second archive differs (%v)", err)
	}
	got := map[string]string{}
	// Without PAX records and unused fields: the release check refuses both.
	for tr := (&strictTar{r: bytes.NewReader(first)}); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = sha256Hex(data)
	}
	for _, f := range lock.files() {
		if got["halvod-sources_1.2.0/"+f.name()] != f.SHA256 {
			t.Errorf("%s is missing or changed", f.name())
		}
	}
	// The directory itself, README.txt and the two lists.
	if len(got) != len(lock.files())+4 {
		t.Errorf("%d members for %d source files", len(got), len(lock.files()))
	}

	// The publish gate takes the files back out of the archive.
	archive := filepath.Join(t.TempDir(), "halvod-sources_1.2.0.tar")
	writeFile(t, archive, string(first))
	out := t.TempDir()
	if err := unpackSources(archive, lock, out); err != nil {
		t.Fatal(err)
	}
	for _, f := range lock.files() {
		if err := f.checkFile(filepath.Join(out, f.name())); err != nil {
			t.Error(err)
		}
	}
	mustContain(t, unpackSources(archive, sourceLock{{"x", "1"}: {{Size: 1, SHA256: "x", Path: "debian/x_1.dsc"}}}, out), `lacks ["x_1.dsc"]`)
	source := []byte("source of netbase 6.5\n")
	writeFile(t, archive, string(bytes.Replace(first, source, bytes.ToUpper(source), 1)))
	mustContain(t, unpackSources(archive, lock, out), "netbase_6.5.tar.xz")
}

// A .dsc of another package or version, or with other files, is refused, even
// if the list pins it.
// Task: TASK-0684 AC-01
func TestSourcePackageDescription(t *testing.T) {
	t.Parallel()
	dir, lockText := fakeSourcePackages(t)
	lock, err := parseSourceLock([]byte(lockText))
	if err != nil {
		t.Fatal(err)
	}
	s := sourceID{"gmp", "2:6.3.0+dfsg-3"}
	const dsc = "gmp_6.3.0+dfsg-3.dsc"
	good, err := os.ReadFile(filepath.Join(dir, dsc)) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	check := func(files []sourceFile, change func(string) string) error {
		return checkSourcePackage(s, files, func(string) []byte { return []byte(change(string(good))) })
	}
	same := func(d string) string { return d }
	if err := check(lock[s], same); err != nil {
		t.Fatal(err)
	}
	replace := func(old, new string) func(string) string { //nolint:predeclared // as in strings.Replace
		return func(d string) string { return strings.Replace(d, old, new, 1) }
	}
	mustContain(t, check(lock[s], replace("Version: 2:6.3.0+dfsg-3", "Version: 2:6.3.0+dfsg-4")), "describes the source package gmp 2:6.3.0+dfsg-4")
	mustContain(t, check(lock[s], replace("Source: gmp", "Source: glibc")), "describes the source package glibc")
	mustContain(t, check(lock[s], replace("\nFiles:", "\n "+strings.Repeat("ab", 32)+" 5 gmp_6.3.0+dfsg.orig.tar.xz.asc\nFiles:")), "are not those of its .dsc")
	mustContain(t, check(lock[s], replace("Checksums-Sha256:", "Checksums-Sha1:")), "are not those of its .dsc")
	// What follows the signature does not count.
	mustContain(t, check(lock[s], func(d string) string {
		return strings.Replace(d, "Version: 2:6.3.0+dfsg-3\n", "", 1) + "\nVersion: 2:6.3.0+dfsg-3\n"
	}), "describes the source package gmp ,")
	mustContain(t, check(slices.DeleteFunc(slices.Clone(lock[s]), func(f sourceFile) bool { return f.name() == dsc }), same), "has no .dsc")
	mustContain(t, check(slices.DeleteFunc(slices.Clone(lock[s]), func(f sourceFile) bool { return f.name() != dsc }), same), "are not those of its .dsc")
}

// The source of every Debian package in the image has to be in the list, in
// the version its dpkg entry names, and the list has nothing else.
// Task: TASK-0684 AC-01
func TestImageSources(t *testing.T) {
	t.Parallel()
	lock := sourceLock{{"libmd", "1.1.0-2"}: nil, {"tzdata", "2026f-0+deb13u1"}: nil, {"netbase", "6.5"}: nil}
	for s := range lock {
		lock[s] = []sourceFile{{}}
	}
	good := map[string]string{
		"libmd0":        "Package: libmd0\nSource: libmd (1.1.0-2)\nVersion: 1.1.0-2+b1\nDescription: x\n Source: other\n",
		"tzdata-legacy": "Package: tzdata-legacy\nSource: tzdata\nVersion: 2026f-0+deb13u1\n",
		"netbase":       "Package: netbase\nVersion: 6.5\n",
	}
	check := func(change map[string]string) error {
		v := &imageView{Files: map[string]pkgEntry{
			"/var/lib/dpkg/status.d/netbase.md5sums": {Type: tar.TypeReg, Data: []byte("x\n")},
			"/etc/passwd":                            {Type: tar.TypeReg, Data: []byte("Package: passwd\n")},
		}}
		for _, m := range []map[string]string{good, change} {
			for name, data := range m {
				v.Files["/var/lib/dpkg/status.d/"+name] = pkgEntry{Type: tar.TypeReg, Data: []byte(data)}
				if data == "" {
					delete(v.Files, "/var/lib/dpkg/status.d/"+name)
				}
			}
		}
		return checkImageSources(v, lock)
	}
	if err := check(nil); err != nil {
		t.Fatal(err)
	}
	mustContain(t, check(map[string]string{"libmd0": "Package: libmd0\nSource: libmd (1.1.0-3)\nVersion: 1.1.0-3+b1\n"}), "no source package libmd 1.1.0-3")
	mustContain(t, check(map[string]string{"libmd0": "Package: libmd0\nSource: libmd\nVersion: 1.1.0-2+b1\n"}), "no source package libmd 1.1.0-2+b1")
	mustContain(t, check(map[string]string{"new": "Package: new\nVersion: 1\n"}), "no source package new 1")
	mustContain(t, check(map[string]string{"netbase": ""}), "the image has no package of it")
}

// Without the archive, or with another one, neither the rebuild nor the
// publish gate lets a release pass.
// Task: TASK-0684 AC-01
func TestSourceArchiveInTheRelease(t *testing.T) {
	parallelFixtureTest(t)
	const version = "2.0.0"
	c := newVerifyCase(t, version)
	rel := releaseDir(c.out, version)
	name := sourceArchiveName(version)
	m := readManifest(t, c.out, version)
	i := slices.IndexFunc(m.Artifacts, func(a release.Artifact) bool { return a.Name == name })
	if i < 0 || m.Artifacts[i].Kind != release.KindSBOM || m.Artifacts[i].Arch != "all" {
		t.Fatalf("the manifest has no entry for %s: %+v", name, m.Artifacts)
	}
	// resign lists and signs what is in the directory now.
	resign := func() {
		reassemble(t, c.opts.Src, c.out, version)
		signLayout(t, c.out, version, c.key)
	}
	local := copyFixtureDir(t, c.out)
	compare := func() error {
		return compareRelease(readManifest(t, c.out, version), releaseDir(local, version), rel, false)
	}
	if err := compare(); err != nil {
		t.Fatal(err)
	}
	// One byte in the padding after the last member.
	data, err := os.ReadFile(filepath.Join(rel, name)) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(rel, name), string(data)+"\x00")
	resign()
	mustContain(t, compare(), "artifacts differ from the local rebuild: "+name)
	mustContain(t, verifyRelease(t.Context(), c.opts), "artifacts differ from the local rebuild: "+name)
	if err := os.Remove(filepath.Join(rel, name)); err != nil {
		t.Fatal(err)
	}
	resign()
	mustContain(t, compare(), name+" is in the local rebuild but missing in the draft")
	mustContain(t, verifyRelease(t.Context(), c.opts), name)
}

type fakeSnapshot func(*http.Request) (int, string, error)

func (f fakeSnapshot) Do(r *http.Request) (*http.Response, error) {
	code, body, err := f(r)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: code, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body))}, nil
}

// Only missing and damaged files are downloaded; a failed transfer is
// repeated, another content is refused.
// Task: TASK-0684 AC-01
func TestFetchSources(t *testing.T) {
	t.Parallel()
	const body = "source"
	file := func(name string) sourceFile {
		return sourceFile{Size: int64(len(body)), SHA256: sha256Hex([]byte(body)), Path: "debian/20260101T000000Z/pool/main/x/x/" + name}
	}
	files := []sourceFile{file("a_1+dfsg.tar.xz"), file("b.dsc"), file("c.dsc")}
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "b.dsc"), body)
		writeFile(t, filepath.Join(dir, "c.dsc"), "damage")
		var asked []string
		err := fetchSources(t.Context(), fakeSnapshot(func(r *http.Request) (int, string, error) {
			asked = append(asked, r.URL.String())
			switch len(asked) {
			case 1:
				return http.StatusServiceUnavailable, "", nil
			case 2:
				return 0, "", errors.New("connection reset")
			}
			return http.StatusOK, body, nil
		}), files, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		a, c := snapshotURL+files[0].Path, snapshotURL+files[2].Path
		if !slices.Equal(asked, []string{a, a, a, c}) {
			t.Errorf("requests %q", asked)
		}
		ents, err := os.ReadDir(dir)
		if err != nil || len(ents) != 3 {
			t.Fatalf("%v %v", ents, err)
		}
		for _, f := range files {
			if err := f.checkFile(filepath.Join(dir, path.Base(f.Path))); err != nil {
				t.Error(err)
			}
		}
	})
	synctest.Test(t, func(t *testing.T) {
		n := 0
		get := func(code int, body string) error {
			n = 0
			return fetchSources(t.Context(), fakeSnapshot(func(*http.Request) (int, string, error) { n++; return code, body, nil }), files[:1], t.TempDir(), io.Discard)
		}
		mustContain(t, get(http.StatusOK, "s0urce"), "want 6 with")
		if n != 1 {
			t.Errorf("another content: %d requests, want 1", n)
		}
		mustContain(t, get(http.StatusNotFound, ""), "HTTP 404")
		if n != sourceAttempts {
			t.Errorf("not found: %d requests, want %d", n, sourceAttempts)
		}
	})
}
