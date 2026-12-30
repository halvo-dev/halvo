package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/goreleaser/nfpm/v2"
	"github.com/goreleaser/nfpm/v2/deb"
	"github.com/goreleaser/nfpm/v2/files"
)

// Supported distribution codenames (SPEC-0012 D18: Ubuntu 24.04 and 26.04,
// Debian 12 and 13). Each gets its own manifest entry because clients pick
// the .deb by their /etc/os-release codename (TASK-0114 Platform.Distro);
// the package bytes are the same, since the binaries are static.
var defaultDistros = []string{"noble", "resolute", "bookworm", "trixie"}

// defaultArches are the release architectures (D6).
var defaultArches = []string{"amd64", "arm64"}

// Backup executables shipped with the packages (SPEC-0006 D14). The paths
// are the defaults of halvo serve and halvod run; both verify the binaries
// against the embedded lock at startup.
var (
	panelBackupBinaries  = []string{"restic", "rest-server", "rclone"}
	daemonBackupBinaries = []string{"restic"}
)

const (
	debMaintainer = "Halvo <noreply@halvo.invalid>" // placeholder until ADR-0016 names the domain
	debLicense    = "AGPL-3.0-only"
)

// pkgFile is one file of a package.
type pkgFile struct {
	Src  string
	Dst  string
	Mode fs.FileMode
}

// debSpec describes one .deb (D6, D31).
type debSpec struct {
	Name        string
	Description string
	Depends     []string
	Files       []pkgFile
	// Scripts maps postinst, prerm and postrm to their sources in
	// packaging/deb/<name>/; common.sh is inlined at #@COMMON@.
	ScriptDir string
}

// debSpecs returns the panel and daemon packages for one architecture.
// backupDir holds the verified backup executables of that architecture
// ("" builds packages without them, for tests only).
func debSpecs(src, bins, backupDir string) ([]debSpec, error) {
	pk := filepath.Join(src, "packaging")
	panel := debSpec{
		Name:        "halvo",
		Description: "Halvo game server panel",
		// pg_dump of the server's major (D11 preflight, D38(15)); the installer
		// adds PGDG first (D18, D31).
		Depends: []string{"ca-certificates", "passwd", "postgresql-client-18 | postgresql-client (>= 18)"},
		Files: []pkgFile{
			{filepath.Join(bins, "halvo"), "/usr/bin/halvo", 0o755},
			{filepath.Join(src, "LICENSE"), "/usr/share/doc/halvo/copyright", 0o644},
			{filepath.Join(pk, "systemd", "halvo.service"), "/usr/lib/systemd/system/halvo.service", 0o644},
			{filepath.Join(pk, "systemd", "halvo-update.path"), "/usr/lib/systemd/system/halvo-update.path", 0o644},
			{filepath.Join(pk, "systemd", "halvo-update.service"), "/usr/lib/systemd/system/halvo-update.service", 0o644},
			{filepath.Join(pk, "systemd", "halvo-update-recover.service"), "/usr/lib/systemd/system/halvo-update-recover.service", 0o644},
			// SPEC-0012 D55: the backup gateway units and their root helper.
			{filepath.Join(pk, "systemd", "halvo-backup-gateway@.service"), "/usr/lib/systemd/system/halvo-backup-gateway@.service", 0o644},
			{filepath.Join(pk, "systemd", "halvo-backup-gateway-proxy@.service"), "/usr/lib/systemd/system/halvo-backup-gateway-proxy@.service", 0o644},
			{filepath.Join(pk, "systemd", "halvo-gateway.path"), "/usr/lib/systemd/system/halvo-gateway.path", 0o644},
			{filepath.Join(pk, "systemd", "halvo-gateway.service"), "/usr/lib/systemd/system/halvo-gateway.service", 0o644},
			{filepath.Join(pk, "etc", "halvo.env"), "/usr/share/halvo/halvo.env", 0o644},
			{filepath.Join(pk, "etc", "update.env"), "/usr/share/halvo/update.env", 0o644},
		},
		ScriptDir: filepath.Join(pk, "deb", "halvo"),
	}
	daemon := debSpec{
		Name:        "halvod",
		Description: "Halvo game server daemon",
		Depends:     []string{"ca-certificates", "nftables"},
		Files: []pkgFile{
			{filepath.Join(bins, "halvod"), "/usr/bin/halvod", 0o755},
			{filepath.Join(src, "LICENSE"), "/usr/share/doc/halvod/copyright", 0o644},
			{filepath.Join(pk, "systemd", "halvod.service"), "/usr/lib/systemd/system/halvod.service", 0o644},
			{filepath.Join(pk, "etc", "halvod.env"), "/usr/share/halvod/halvod.env", 0o644},
		},
		ScriptDir: filepath.Join(pk, "deb", "halvod"),
	}
	if backupDir != "" {
		for _, n := range panelBackupBinaries {
			panel.Files = append(panel.Files, pkgFile{filepath.Join(backupDir, n), "/usr/lib/halvo/bin/" + n, 0o755})
		}
		for _, n := range daemonBackupBinaries {
			daemon.Files = append(daemon.Files, pkgFile{filepath.Join(backupDir, n), "/usr/lib/halvo/" + n, 0o755})
		}
		// The BSD license of restic has to come with the binary (TASK-0701).
		license := filepath.Join(pk, "image-halvod", "restic-license.txt")
		panel.Files = append(panel.Files, pkgFile{license, "/usr/share/doc/halvo/restic-license.txt", 0o644})
		daemon.Files = append(daemon.Files, pkgFile{license, "/usr/share/doc/halvod/restic-license.txt", 0o644})
		notices, err := filepath.Glob(filepath.Join(backupDir, "*.NOTICE.*"))
		if err != nil {
			return nil, err
		}
		slices.Sort(notices)
		for _, n := range notices {
			base := filepath.Base(n)
			panel.Files = append(panel.Files, pkgFile{n, "/usr/share/doc/halvo/" + base, 0o644})
			if strings.HasPrefix(base, "restic.") {
				daemon.Files = append(daemon.Files, pkgFile{n, "/usr/share/doc/halvod/" + base, 0o644})
			}
		}
	}
	return []debSpec{panel, daemon}, nil
}

// buildDeb builds one .deb with nfpm. Every timestamp is epoch, so two
// builds of the same inputs are byte-identical.
func buildDeb(spec debSpec, version, arch string, epoch time.Time, work string) ([]byte, error) {
	scripts := map[string]string{}
	common, err := os.ReadFile(filepath.Join(filepath.Dir(spec.ScriptDir), "common.sh"))
	if err != nil {
		return nil, err
	}
	for _, s := range []string{"postinst", "prerm", "postrm"} {
		raw, err := os.ReadFile(filepath.Join(spec.ScriptDir, s)) //nolint:gosec // packaging/ of the source
		if err != nil {
			return nil, err
		}
		if !bytes.Contains(raw, []byte("#@COMMON@")) {
			return nil, fmt.Errorf("%s/%s: no #@COMMON@ marker", spec.ScriptDir, s)
		}
		out := filepath.Join(work, spec.Name+"-"+arch+"."+s)
		if err := os.WriteFile(out, bytes.Replace(raw, []byte("#@COMMON@"), common, 1), 0o755); err != nil { //nolint:gosec // maintainer script
			return nil, err
		}
		scripts[s] = out
	}
	contents := make(files.Contents, 0, len(spec.Files))
	for _, f := range spec.Files {
		if _, err := os.Stat(f.Src); err != nil {
			return nil, err
		}
		contents = append(contents, &files.Content{
			Source: f.Src, Destination: f.Dst, Type: files.TypeFile,
			FileInfo: &files.ContentFileInfo{Mode: f.Mode, MTime: epoch, Owner: "root", Group: "root"},
		})
	}
	info := nfpm.WithDefaults(&nfpm.Info{
		Name: spec.Name, Arch: arch, Platform: "linux", Version: version, Section: "admin", Priority: "optional",
		Maintainer: debMaintainer, Description: spec.Description, License: debLicense, MTime: epoch,
		DisableGlobbing: true,
		Overridables: nfpm.Overridables{
			Depends:  spec.Depends,
			Contents: contents,
			Scripts:  nfpm.Scripts{PostInstall: scripts["postinst"], PreRemove: scripts["prerm"], PostRemove: scripts["postrm"]},
			Deb:      nfpm.Deb{Compression: "zstd"},
		},
	})
	var buf bytes.Buffer
	if err := deb.Default.Package(info, &buf); err != nil {
		return nil, fmt.Errorf("deb %s %s: %w", spec.Name, arch, err)
	}
	return buf.Bytes(), nil
}

// tarEntry is one file of a release tarball.
type tarEntry struct {
	Name string
	Mode int64
	Data []byte
}

// writeTarGz writes a reproducible .tar.gz: writeTar without gzip name or
// time.
func writeTarGz(w io.Writer, root string, entries []tarEntry, epoch time.Time) error {
	gz, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	if err := writeTar(gz, root, entries, epoch); err != nil {
		return err
	}
	return gz.Close()
}

// writeTar writes a reproducible tar archive: fixed order, owner, mode and
// time.
func writeTar(w io.Writer, root string, entries []tarEntry, epoch time.Time) error {
	tw := tar.NewWriter(w)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: root + "/", Mode: 0o755, ModTime: epoch, Format: tar.FormatPAX}); err != nil {
		return err
	}
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b tarEntry) int { return strings.Compare(a.Name, b.Name) })
	for _, e := range sorted {
		h := &tar.Header{Typeflag: tar.TypeReg, Name: path.Join(root, e.Name), Mode: e.Mode, Size: int64(len(e.Data)), ModTime: epoch, Format: tar.FormatPAX}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := tw.Write(e.Data); err != nil {
			return err
		}
	}
	return tw.Close()
}

// readTarGzFile returns the file name below the tarball's root directory.
func readTarGzFile(r io.Reader, name string, limit int64) ([]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
		}
		if err != nil {
			return nil, err
		}
		_, rest, _ := strings.Cut(h.Name, "/")
		if h.Typeflag == tar.TypeReg && rest == name {
			return readLimited(tr, limit)
		}
	}
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("member larger than %d bytes", limit)
	}
	return data, nil
}

func sha256Hex(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func sha256File(p string) (string, int64, error) {
	f, err := os.Open(p) //nolint:gosec // release files
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
