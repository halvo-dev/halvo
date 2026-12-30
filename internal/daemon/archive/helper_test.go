//go:build linux || darwin

package archive_test

import (
	"compress/flate"
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"log/slog"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/archive"
	at "github.com/halvo/halvo/internal/daemon/archive/archivetest"
	"github.com/halvo/halvo/internal/daemon/archive/decoder/decodertest"
	"github.com/halvo/halvo/internal/daemon/archive/helper"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/fs"
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := iofs.ReadFile(os.DirFS("testdata"), name)
	must(t, err)
	return b
}

func equalTree(t testing.TB, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

// prompt is a helper that must start within a minute. Without it a place that
// was never given back shows only as a test that hangs.
type prompt struct{ archive.Helper }

type promptStream struct {
	io.ReadCloser
	cancel context.CancelCauseFunc
}

var errNoPlace = errors.New("no helper started within a minute: an ended one still has its place")

func (p prompt) Decode(ctx context.Context, src *fs.Reader) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	late := time.AfterFunc(time.Minute, func() { cancel(errNoPlace) })
	defer late.Stop()
	s, err := p.Helper.Decode(ctx, src)
	if err != nil {
		cancel(nil)
		return nil, err
	}
	return promptStream{s, cancel}, nil
}

func (s promptStream) Close() error {
	defer s.cancel(nil)
	return s.ReadCloser.Close()
}

// fixtures extracts what 7-Zip and RAR wrote with h, and merges one of each
// into a directory with other files.
func fixtures(t *testing.T, h archive.Helper) {
	s := archive.NewTestServer(t)
	lim := archive.Limits{Helper: h}
	tree, _, err := s.Unpack(t.Context(), t, fixture(t, "tree-gnu.tar"), "tree", false, archive.Limits{})
	must(t, err)
	small := maps.Clone(tree)
	delete(small, "top/data.bin")
	withCode := maps.Clone(small)
	withCode["top/code.bin"] = "56731ff4"
	solid := map[string]string{
		"test.bin": "588870a2", "test1.bin": "7d89f86f", "test2.bin": "f81e6fce", "test3.bin": "5e621f2b",
		"test4.bin": "2627f401", "test5.bin": "b0622b64", "test6.bin": "0b79ce23",
	}
	for _, c := range []struct {
		name string
		want map[string]string
		skip int
	}{
		{"7z/lzma2.7z", tree, 0},
		{"7z/lzma.7z", small, 0},
		{"7z/ppmd.7z", small, 0},
		{"7z/bzip2.7z", small, 0},
		{"7z/deflate.7z", small, 0},
		{"7z/copy.7z", small, 0},
		{"7z/files.7z", small, 0},
		{"7z/links.7z", small, 2},
		{"7z/bcj2.7z", withCode, 0},
		{"rar/rar4.rar", map[string]string{"test.txt": "5a5f16e0", "testdir": "/", "testdir/test.txt": "5a5f16e0", "testemptydir": "/"}, 1},
		{"rar/rar4-compressed.rar", map[string]string{"lowdist-reset.bin": "353d5f7a"}, 0},
		{"rar/rar5-compressed.rar", map[string]string{"test.bin": "588870a2"}, 0},
		{"rar/rar5-solid.rar", solid, 0},
		{"rar/rar5-symlink.rar", map[string]string{"file.txt": "a883dafc", "dir": "/"}, 2},
		{"rar/rar5-hardlink.rar", map[string]string{"file.txt": "a883dafc"}, 1},
	} {
		dest := strings.ReplaceAll(c.name, "/", "-") + "-out"
		got, res, err := s.Unpack(t.Context(), t, fixture(t, c.name), dest, false, lim)
		must(t, err)
		equalTree(t, got, c.want)
		if res.SkippedBy != (archive.Skips{Links: c.skip}) {
			t.Errorf("%s: skipped %+v, want %d links", c.name, res.SkippedBy, c.skip)
		}
	}
	// Merges into a directory that has other files, and one of the same name.
	const dest = "rar-rar5-hardlink.rar-out"
	s.Put(t, dest+"/test.txt", "old")
	got, res, err := s.Unpack(t.Context(), t, fixture(t, "rar/rar4.rar"), dest, true, lim)
	must(t, err)
	want := map[string]string{"file.txt": "a883dafc", "test.txt": "5a5f16e0", "testdir": "/", "testdir/test.txt": "5a5f16e0", "testemptydir": "/"}
	equalTree(t, got, want)
	if res.SkippedBy != (archive.Skips{Links: 1}) {
		t.Errorf("merge of a rar: skipped %+v", res.SkippedBy)
	}
	got, _, err = s.Unpack(t.Context(), t, fixture(t, "7z/files.7z"), dest, true, lim)
	must(t, err)
	maps.Copy(want, small)
	equalTree(t, got, want)
}

// TestDirectoryWithoutAttributes: a 7z without attributes, whose directory
// comes after a file in it.
// Task: TASK-0577
func TestDirectoryWithoutAttributes(t *testing.T) {
	b := at.SevenZip(at.Entry{Name: "plugins/a.yml", Data: "hello", NoAttributes: true}, at.Entry{Name: "plugins", Mode: at.Dir, NoAttributes: true})
	got, _, err := archive.NewTestServer(t).Unpack(t.Context(), t, b, "out", false, archive.Limits{Helper: decodertest.InProcess{}})
	must(t, err)
	equalTree(t, got, map[string]string{"plugins": "/", "plugins/a.yml": "2cf24dba"})
}

// refused extracts what must be refused with h.
func refused(t *testing.T, h archive.Helper) {
	s := archive.NewTestServer(t)
	for name, c := range map[string]struct {
		data   []byte
		want   error
		reason string
	}{
		"encrypted 7z":          {fixture(t, "7z/encrypted.7z"), archive.ErrInvalid, "encrypted"},
		"encrypted names 7z":    {fixture(t, "7z/encrypted-names.7z"), archive.ErrInvalid, "encrypted"},
		"encrypted rar 4":       {fixture(t, "rar/rar4-encrypted.rar"), archive.ErrInvalid, "encrypted"},
		"encrypted rar 5":       {fixture(t, "rar/rar5-encrypted.rar"), archive.ErrInvalid, "encrypted"},
		"encrypted names rar 4": {fixture(t, "rar/rar4-encrypted-names.rar"), archive.ErrInvalid, "encrypted"},
		"encrypted names rar 5": {fixture(t, "rar/rar5-encrypted-names.rar"), archive.ErrInvalid, "encrypted"},
		"volume 7z":             {fixture(t, "7z/volume.7z.001"), archive.ErrInvalid, "volume"},
		"volume rar":            {fixture(t, "rar/rar4-volume.part1.rar"), archive.ErrInvalid, "volume"},
		"dictionary 7z": {at.SevenZipFolders(at.Folder{Coder: at.Coder("\x21", 36), Files: []at.Entry{{Name: "a", Data: "x"}}}),
			archive.ErrInvalid, "dictionary"},
		"dictionary rar": {at.Rar5Files(4, at.Rar5File{Entry: at.Entry{Name: "a", Data: "x"}, Compression: at.Rar5Dictionary(13) | at.Rar5Solid}),
			archive.ErrInvalid, "dictionary"},
		"truncated 7z":  {fixture(t, "7z/lzma2.7z")[:60_000], archive.ErrInvalid, "truncated"},
		"truncated rar": {fixture(t, "rar/rar5-solid.rar")[:900], archive.ErrInvalid, "truncated"},
		"damaged 7z":    {[]byte(strings.Replace(string(at.SevenZip(at.Entry{Name: "a", Data: "hello"})), "hello", "hellO", 1)), archive.ErrInvalid, "corrupt"},
		"damaged rar":   {[]byte(strings.Replace(string(at.Rar4(at.Entry{Name: "a", Data: "hello"})), "hello", "hellO", 1)), archive.ErrInvalid, "corrupt"},
	} {
		_, _, err := s.Unpack(t.Context(), t, c.data, "out", false, archive.Limits{Helper: h})
		if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.reason) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Names, links and limits, the same for each format.
	for format, write := range map[string]func(...at.Entry) []byte{"7z": at.SevenZip, "rar 4": at.Rar4, "rar 5": at.Rar5} {
		x := func(name string) at.Entry { return at.Entry{Name: name, Data: "x"} }
		for name, c := range map[string]struct {
			entries []at.Entry
			want    error
		}{
			"parent":       {[]at.Entry{x("../evil")}, archive.ErrUnsafeEntry},
			"inner parent": {[]at.Entry{x("a/../../evil")}, archive.ErrUnsafeEntry},
			"absolute":     {[]at.Entry{x("/etc/cron.d/evil")}, archive.ErrUnsafeEntry},
			"long name":    {[]at.Entry{x(strings.Repeat("n", 300))}, archive.ErrLimit},
			"depth":        {[]at.Entry{x(strings.Repeat("d/", 70) + "f")}, archive.ErrLimit},
			"twice":        {[]at.Entry{x("a"), x("a")}, archive.ErrInvalid},
			"below a file": {[]at.Entry{x("a"), x("a/b")}, archive.ErrInvalid},
			"entries":      {[]at.Entry{x("1"), x("2"), x("3"), x("4"), x("5"), x("6")}, archive.ErrLimit},
			"size":         {[]at.Entry{{Name: "a", Data: strings.Repeat("x", 4097)}}, archive.ErrLimit},
		} {
			_, _, err := s.Unpack(t.Context(), t, write(c.entries...), "out", false, archive.Limits{Helper: h, MaxEntries: 5, MaxTotalBytes: 4096})
			if !errors.Is(err, c.want) {
				t.Errorf("%s: %s: %v", format, name, err)
			}
		}
		got, res, err := s.Unpack(t.Context(), t, write(x("a"), at.Entry{Name: "l", Data: "/etc", Mode: at.Symlink | 0o777}, x("l/passwd"),
			at.Entry{Name: "dev", Mode: at.Device | 0o666}, at.Entry{Name: "fifo", Mode: at.Fifo | 0o666}), strings.ReplaceAll(format, " ", ""), false, archive.Limits{Helper: h})
		must(t, err)
		// The link was left out, so the name below it is in a new directory.
		equalTree(t, got, map[string]string{"a": "2d711642", "l": "/", "l/passwd": "2d711642"})
		if res.SkippedBy != (archive.Skips{Links: 1, Specials: 2}) {
			t.Errorf("%s: skipped %+v", format, res.SkippedBy)
		}
	}
	// A bomb: 64 KiB for 64 MiB of zeros, more than the ratio allows.
	if _, _, err := s.Unpack(t.Context(), t, bomb(t), "out", false, archive.Limits{Helper: h, RatioGraceBytes: 1 << 20}); !errors.Is(err, archive.ErrLimit) || !strings.Contains(err.Error(), "ratio") {
		t.Error("ratio:", err)
	}
	s.SetDenylist(t, "*.jar")
	if _, _, err := s.Unpack(t.Context(), t, at.Rar5(at.Entry{Name: "evil.jar", Data: "x"}), "out", false, archive.Limits{Helper: h}); !errors.Is(err, fs.ErrDenied) {
		t.Error("denylist:", err)
	}
}

// bomb is a small 7z with 64 MiB of zeros.
func bomb(t testing.TB) []byte {
	t.Helper()
	var packed strings.Builder
	w, err := flate.NewWriter(&packed, flate.BestCompression)
	must(t, err)
	_, err = io.CopyN(w, zeros{}, 64<<20)
	must(t, errors.Join(err, w.Close()))
	return at.SevenZipFolders(at.Folder{Coder: []byte{1, 0x03, 4, 1, 8}, Packed: []byte(packed.String()), Size: 64 << 20, Files: []at.Entry{{Name: "zeros", Data: "?"}}})
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestSevenZipAndRar(t *testing.T) { fixtures(t, decodertest.InProcess{}) }

// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestAttackSevenZipAndRar(t *testing.T) { refused(t, decodertest.InProcess{}) }

// TestHelperUnavailable: a node without the cgroups of the sandbox refuses
// both formats with its own error, decodes nothing itself and keeps no place.
// Task: TASK-0577
func TestHelperUnavailable(t *testing.T) {
	var log strings.Builder
	h := prompt{helper.New(t.Context(), backup.ArchiveGroups{Root: t.TempDir()}, slog.New(slog.NewTextHandler(&log, nil)))}
	s := archive.NewTestServer(t)
	for range archive.MaxHelpers + 1 {
		if _, _, err := s.Unpack(t.Context(), t, fixture(t, "7z/copy.7z"), "out", false, archive.Limits{Helper: h}); !errors.Is(err, archive.ErrUnavailable) {
			t.Fatal(err)
		}
	}
	if strings.Count(log.String(), "level=ERROR") != archive.MaxHelpers+1 || strings.Contains(log.String(), "archive-1") {
		t.Fatal(log.String())
	}
}
