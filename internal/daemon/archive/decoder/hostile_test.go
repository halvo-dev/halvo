//go:build linux || darwin

package decoder

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/halvo/halvo/internal/daemon/archive"
	at "github.com/halvo/halvo/internal/daemon/archive/archivetest"
	"github.com/halvo/halvo/internal/daemon/backup"
)

var hello = at.Entry{Name: "a.txt", Data: "hello"}

func refuse(t *testing.T, name string, b []byte, want error) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Helper()
		if _, err := decode(b); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	})
}

// TestWrittenArchives: the archives of the package archivetest are valid, so
// the refusals below come from what is wrong with them.
func TestWrittenArchives(t *testing.T) {
	entries := []at.Entry{
		{Name: "a.txt", Data: "hello"}, {Name: "b/run.sh", Data: "x", Mode: at.File | 0o755}, {Name: "empty"},
		{Name: "b", Mode: at.Dir | 0o750}, {Name: "link", Data: "/etc/passwd", Mode: at.Symlink | 0o777}, {Name: "dev", Mode: at.Device | 0o600},
	}
	want := []string{"0 644 a.txt 5 2cf24dba", "0 644 empty 0 e3b0c442", "0 755 b/run.sh 1 2d711642", "2 777 link", "5 750 b/", "6 600 dev"}
	equal(t, decoded(t, at.Rar4(entries...)), want)
	equal(t, decoded(t, at.Rar5(entries...)), want)
	// In a 7z the entries without content come last.
	entries = []at.Entry{entries[0], entries[1], entries[4], entries[2], entries[3], entries[5]}
	equal(t, decoded(t, at.SevenZip(entries...)), want)
	equal(t, decoded(t, at.SevenZipFolders(at.Folder{Files: entries[:1]}, at.Folder{Files: entries[1:]})), want)
	equal(t, decoded(t, at.SevenZipHeader(nil, nil)), nil)
}

// TestAttackEncryptedAndVolumes: archives with a password and single volumes
// are refused with their own reason.
// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestAttackEncryptedAndVolumes(t *testing.T) {
	for _, name := range []string{"7z/encrypted.7z", "7z/encrypted-names.7z", "rar/rar4-encrypted.rar", "rar/rar4-encrypted-names.rar", "rar/rar5-encrypted.rar", "rar/rar5-encrypted-names.rar"} {
		refuse(t, name, fixture(t, name), errEncrypted)
	}
	for _, name := range []string{"7z/volume.7z.001", "rar/rar4-volume.part1.rar"} {
		refuse(t, name, fixture(t, name), errMultiVolume)
	}
	// A volume whose files are all complete, the first and the second one.
	refuse(t, "rar 5 volume", at.Rar5Files(1, at.Rar5File{Entry: hello}), errMultiVolume)
	second := bytes.Replace(at.Rar5Files(1), at.Rar5Block(1, nil, nil, 1), at.Rar5Block(1, []byte{}, []byte{}, 3, 1), 1)
	refuse(t, "rar 5 second volume", second, errMultiVolume)
	volume := slices.Concat([]byte(at.Rar4Signature), at.Rar4Block(0x73, 1, make([]byte, 6), nil), at.Rar4File(0, 5, hello), at.Rar4Block(0x7b, 0x4000, nil, nil))
	refuse(t, "rar 4 volume", volume, errMultiVolume)
	// The first part of a set that was cut: its packed data goes on elsewhere.
	for name, sizes := range map[string][]uint64{"one": {1 << 20}, "second": {0, 1 << 20}, "overflow": {1, 1<<64 - 1}} {
		h := slices.Concat([]byte{0x01, 0x04, 0x06, 0}, at.Number(uint64(len(sizes))), []byte{0x09})
		for _, n := range sizes {
			h = append(h, at.Number(n)...)
		}
		refuse(t, "7z packed stream beyond the end: "+name, at.SevenZipHeader([]byte(hello.Data), h), errMultiVolume)
	}
	// A coder of encryption behind another one.
	refuse(t, "7z AES", at.SevenZipFolders(at.Folder{Coder: at.Coder("\x06\xf1\x07\x01", 0), Files: []at.Entry{hello}}), errEncrypted)
}

// TestAttackHugeDictionary: a dictionary above the limit is refused before
// anything is allocated, for every method that has one.
// AC: SPEC-0003 AC-55
func TestAttackHugeDictionary(t *testing.T) {
	lzma := func(size uint32) []byte {
		return at.Coder("\x03\x01\x01", binary.LittleEndian.AppendUint32([]byte{0x5d}, size)...)
	}
	ppmd := func(size uint32) []byte {
		return at.Coder("\x03\x04\x01", binary.LittleEndian.AppendUint32([]byte{6}, size)...)
	}
	folder := func(coder []byte) []byte {
		return at.SevenZipFolders(at.Folder{Coder: coder, Files: []at.Entry{hello}})
	}
	const gib, limit = 1 << 30, 256 << 20
	refuse(t, "7z LZMA 1 GiB", folder(lzma(gib)), errTooLarge)
	refuse(t, "7z LZMA above", folder(lzma(limit+1)), errTooLarge)
	refuse(t, "7z LZMA2 1 GiB", folder(at.Coder("\x21", 36)), errTooLarge)
	refuse(t, "7z LZMA2 4 GiB", folder(at.Coder("\x21", 40)), errTooLarge)
	refuse(t, "7z LZMA2 beyond", folder(at.Coder("\x21", 41)), errInvalid)
	refuse(t, "7z PPMd 1 GiB", folder(ppmd(gib)), errTooLarge)
	// The largest dictionary is allowed: these end at the content.
	refuse(t, "7z LZMA limit", folder(lzma(limit)), errInvalid)
	refuse(t, "7z LZMA2 limit", folder(at.Coder("\x21", 32)), errInvalid)
	// Properties of another length would be read in another way.
	refuse(t, "7z LZMA short", folder(at.Coder("\x03\x01\x01", 0x5d, 0, 0, 0)), errInvalid)
	refuse(t, "7z LZMA2 long", folder(at.Coder("\x21", 40, 0)), errInvalid)
	refuse(t, "7z LZMA without", folder([]byte{1, 0x03, 3, 1, 1}), errInvalid)
	// The module puts the size of the file behind the properties of LZMA: with
	// four of them its first byte becomes the highest one of the dictionary.
	for method, properties := range map[string]int{"\x03\x01\x01": 5, "\x21": 1, "\x03\x04\x01": 5} {
		for _, n := range []int{0, properties - 1, properties + 1} {
			p := &parser{}
			if p.memory([]byte(method), make([]byte, n)); !errors.Is(p.err, errInvalid) {
				t.Errorf("%x with %d properties: %v", method, n, p.err)
			}
		}
	}
	// Many coders that each stay below it.
	chain := []byte{4}
	for range 4 {
		chain = append(chain, lzma(limit / 2)[1:]...)
	}
	refuse(t, "7z chain", folder(append(chain, 1, 0, 2, 1, 3, 2)), errTooLarge)
	refuse(t, "7z many coders", folder(slices.Concat([]byte{9}, bytes.Repeat(at.Copy[1:], 9), make([]byte, 16))), errUnsupported)

	// The window of zstd is in the stream.
	w, err := zstd.NewWriter(nil, zstd.WithWindowSize(limit), zstd.WithSingleSegment(false))
	if err != nil {
		t.Fatal(err)
	}
	zst := at.Folder{Coder: []byte{1, 0x04, 0x04, 0xf7, 0x11, 0x01}, Files: []at.Entry{hello}}
	var stream bytes.Buffer
	w.Reset(&stream)
	_, _ = io.WriteString(w, hello.Data[:1])
	_ = w.Flush()
	_, _ = io.WriteString(w, hello.Data[1:])
	_ = w.Close()
	zst.Packed = stream.Bytes()
	refuse(t, "7z zstd window", at.SevenZipFolders(zst), errTooLarge)
	small, _ := zstd.NewWriter(nil)
	zst.Packed = small.EncodeAll([]byte(hello.Data), nil)
	equal(t, decoded(t, at.SevenZipFolders(zst)), []string{"0 644 a.txt 5 2cf24dba"})

	// 128 KiB << 13 are 1 GiB. The module takes no larger dictionary than the
	// file has bytes, unless the next file continues it.
	const g = 13
	refuse(t, "rar 1 GiB", at.Rar5Files(0, at.Rar5File{Entry: hello, Size: gib, Compression: at.Rar5Dictionary(g)}), errTooLarge)
	refuse(t, "rar solid 1 GiB", at.Rar5Files(4, at.Rar5File{Entry: hello, Compression: at.Rar5Dictionary(g) | at.Rar5Solid}), errTooLarge)
	refuse(t, "rar above", at.Rar5Files(0, at.Rar5File{Entry: hello, Size: gib, Compression: at.Rar5Dictionary(g - 1)}), errTooLarge)
	refuse(t, "rar limit", at.Rar5Files(0, at.Rar5File{Entry: hello, Size: gib, Compression: at.Rar5Dictionary(g - 2)}), errInvalid)
}

// TestAttackHeaderFlood: a header cannot make the helper work or allocate
// without end by its size, its counts or its nesting.
func TestAttackHeaderFlood(t *testing.T) {
	start := func(offset, length uint64) []byte {
		b := at.SevenZipHeader(nil, []byte{1, 0})
		binary.LittleEndian.PutUint64(b[12:], offset)
		binary.LittleEndian.PutUint64(b[20:], length)
		return fixStart(b)
	}
	refuse(t, "7z header above", start(0, maxHeader+1), errTooLarge)
	refuse(t, "7z header behind the end", start(0, maxHeader), errMultiVolume)
	refuse(t, "7z offset overflow", start(1<<63, 2), errMultiVolume)
	refuse(t, "7z offset beyond", start(^uint64(0), 2), errMultiVolume)

	// A small packed header that unpacks to more than the limit.
	encoded := func(size uint64, coder []byte) []byte {
		h := slices.Concat([]byte{0x17, 0x06, 0, 1, 0x09, 5, 0, 0x07, 0x0b, 1, 0}, coder, []byte{0x0c}, at.Number(size), []byte{0, 0})
		return at.SevenZipHeader([]byte(hello.Data), h)
	}
	refuse(t, "7z packed header above", encoded(maxHeader+1, at.Copy), errTooLarge)
	refuse(t, "7z packed header size", encoded(1<<62, at.Copy), errTooLarge)
	refuse(t, "7z packed header short", encoded(6, at.Copy), errInvalid)
	refuse(t, "7z packed header dictionary", encoded(5, at.Coder("\x21", 40)), errTooLarge)
	refuse(t, "7z packed header encrypted", encoded(5, at.Coder("\x06\xf1\x07\x01", 0)), errEncrypted)
	// A packed header in a packed header.
	inner := encoded(5, at.Copy)
	inner = inner[signatureHeader+len(hello.Data):]
	refuse(t, "7z nested header", at.SevenZipHeader(inner, slices.Concat([]byte{0x17, 0x06, 0, 1, 0x09}, at.Number(uint64(len(inner))), []byte{0, 0x07, 0x0b, 1, 0}, at.Copy, []byte{0x0c}, at.Number(uint64(len(inner))), []byte{0, 0})), errUnsupported)

	files := func(n uint64, rest ...byte) []byte {
		return at.SevenZipHeader(nil, slices.Concat([]byte{0x01, 0x05}, at.Number(n), rest))
	}
	refuse(t, "7z files", files(maxEntries+1), errEntries)
	refuse(t, "7z files without end", files(1<<63), errEntries)
	refuse(t, "7z files missing", files(maxEntries), errInvalid)
	streams := func(b ...[]byte) []byte {
		return at.SevenZipHeader(nil, slices.Concat(append([][]byte{{0x01, 0x04}}, b...)...))
	}
	refuse(t, "7z packed streams", streams([]byte{0x06, 0}, at.Number(4*maxEntries+1)), errEntries)
	refuse(t, "7z folders", streams([]byte{0x07, 0x0b}, at.Number(maxEntries+1)), errEntries)
	refuse(t, "7z streams of a folder", streams([]byte{0x06, 0, 1, 0x09, 0, 0, 0x07, 0x0b, 1, 0}, at.Copy, []byte{0x0c, 0, 0, 0x08, 0x0d}, at.Number(maxEntries+1)), errEntries)
	refuse(t, "7z streams overflow", streams([]byte{0x06, 0, 2, 0x09, 0, 0, 0, 0x07, 0x0b, 2, 0}, at.Copy, at.Copy, []byte{0x0c, 0, 0, 0, 0x08, 0x0d}, at.Number(maxEntries), at.Number(1)), errEntries)
	refuse(t, "7z coder properties", streams([]byte{0x07, 0x0b, 1, 0, 1, 0x21, 0x21}, at.Number(1025)), errUnsupported)

	// rar: a header of 2 MiB is the most the module reads.
	long := slices.Concat([]byte(at.Rar5Signature), []byte{0, 0, 0, 0}, binary.AppendUvarint(nil, 64<<20), make([]byte, 1024))
	refuse(t, "rar 5 header above", long, errInvalid)
}

// swapped is an archive that changes on the disk after the first read of its
// header.
type swapped struct {
	*bytes.Reader
	after  *bytes.Reader
	header int64
	reads  int
}

func (s *swapped) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) > s.header {
		if s.reads++; s.reads > 1 {
			return s.after.ReadAt(p, off)
		}
	}
	return s.Reader.ReadAt(p, off)
}

// TestAttackHeaderChangesAfterItsCheck: the server that owns the archive can
// write to it while the helper reads. The module gets the header that was
// checked, not the one that is in the file by then.
func TestAttackHeaderChangesAfterItsCheck(t *testing.T) {
	good := at.SevenZip(hello)
	bad := at.SevenZipFolders(at.Folder{Coder: []byte{1, 0x01, 0x21}, Files: []at.Entry{hello}})
	if len(good) != len(bad) {
		t.Fatal("the headers differ in length")
	}
	s := &swapped{Reader: bytes.NewReader(good), after: bytes.NewReader(bad), header: int64(signatureHeader + len(hello.Data))}
	var out bytes.Buffer
	if err := Decode(s, int64(len(good)), &out); err != nil {
		t.Fatal(err)
	}
	equal(t, list(t, &out), []string{"0 644 a.txt 5 2cf24dba"})
}

// panicking stands in for a module that indexes by a value of the archive.
type panicking struct{ *bytes.Reader }

func (p panicking) ReadAt(b []byte, off int64) (int, error) {
	if len(b) > 8 { // not the first look at the magic bytes
		b = b[len(b)+int(off)+1:]
	}
	return p.Reader.ReadAt(b, off)
}

// TestAttackPanic: a panic in a decoder is an invalid archive and does not
// print where it happened.
func TestAttackPanic(t *testing.T) {
	b := at.SevenZip(hello)
	if err := Decode(panicking{bytes.NewReader(b)}, int64(len(b)), io.Discard); !errors.Is(err, errInvalid) || !strings.Contains(err.Error(), "panic") {
		t.Fatal(err)
	}
}

// TestAttackTooManyEntries: the daemon counts the entries. The helper does not
// need to stop first, but it must reach the limit in a short time.
func TestAttackTooManyEntries(t *testing.T) {
	entries := make([]at.Entry, maxEntries+1)
	for i := range entries {
		entries[i] = at.Entry{Name: fmt.Sprintf("%x", i)}
	}
	refuse(t, "7z", at.SevenZip(entries...), errEntries)
	for name, b := range map[string][]byte{"7z most": at.SevenZip(entries[1:]...), "rar 4": at.Rar4(entries...), "rar 5": at.Rar5(entries...)} {
		stream, err := decode(b)
		if n := bytes.Count(stream, []byte("ustar\x00")); err != nil || n < maxEntries {
			t.Errorf("%s: %d entries, %v", name, n, err)
		}
	}
}

// TestAttackDamagedArchive: every archive that ends early or has one wrong
// byte in its content is refused, and the tar stream never ends well.
func TestAttackDamagedArchive(t *testing.T) {
	// RAR before 3.0 wrote no end, so a rar 4 archive that ends behind a whole
	// block is not known to be damaged.
	rar4 := at.Rar4(hello)
	boundaries := []int{len(at.Rar4()) - 7, len(rar4) - 7}
	for name, b := range map[string][]byte{
		"7z": fixture(t, "7z/files.7z"), "7z solid": fixture(t, "7z/lzma.7z"),
		"rar 4": rar4, "rar 5": at.Rar5(hello), "rar compressed": fixture(t, "rar/rar5-compressed.rar"),
	} {
		t.Run(name, func(t *testing.T) {
			for n := range len(b) {
				stream, err := decode(b[:n])
				if err == nil && (name != "rar 4" || !slices.Contains(boundaries, n)) {
					t.Fatalf("%d of %d bytes: accepted", n, len(b))
				}
				if err != nil && bytes.HasSuffix(stream, make([]byte, 1024)) {
					t.Fatalf("%d of %d bytes: the stream ended well", n, len(b))
				}
			}
		})
	}
	for name, b := range map[string][]byte{"7z": at.SevenZip(hello), "rar 4": at.Rar4(hello), "rar 5": at.Rar5(hello)} {
		refuse(t, name+" checksum", bytes.Replace(b, []byte("hello"), []byte("hellO"), 1), errInvalid)
	}
	refuse(t, "7z start checksum", append([]byte("7z\xbc\xaf\x27\x1c\x00\x04xxxx"), make([]byte, 20)...), errInvalid)
	refuse(t, "7z header checksum", bytes.Replace(at.SevenZip(hello), []byte("a\x00.\x00"), []byte("b\x00.\x00"), 1), errInvalid)
	refuse(t, "short", []byte("Rar!"), errMultiVolume)
	refuse(t, "zip", []byte("PK\x03\x04aaaaaaaa"), errInvalid)
}

// TestAttackSizes: an entry whose content is longer or shorter than its size
// is refused.
func TestAttackSizes(t *testing.T) {
	refuse(t, "7z longer", at.SevenZipFolders(at.Folder{Size: 1 << 40, Files: []at.Entry{hello}}), errInvalid)
	refuse(t, "7z beyond", at.SevenZipFolders(at.Folder{Size: 1 << 63, Files: []at.Entry{hello}}), errInvalid)
	refuse(t, "rar 4 longer", slices.Concat([]byte(at.Rar4Signature), at.Rar4Block(0x73, 0, make([]byte, 6), nil), at.Rar4File(0, 6, hello)), errInvalid)
	refuse(t, "rar 5 longer", at.Rar5Files(0, at.Rar5File{Entry: hello, Size: 1 << 40}), errInvalid)
	refuse(t, "rar 5 shorter", at.Rar5Files(0, at.Rar5File{Entry: hello, Size: 4}), errInvalid)
	refuse(t, "rar 5 unknown size", at.Rar5Files(0, at.Rar5File{Entry: hello, Flags: 8}), errUnsupported)
	// The modules check the sizes too, but not for each kind of entry.
	for _, mode := range []iofs.FileMode{0o644, iofs.ModeSymlink, iofs.ModeDevice} {
		for _, size := range []int64{-1, 4, 6} {
			o := &output{tw: tar.NewWriter(io.Discard), buf: make([]byte, 16)}
			if err := o.entry("a", mode, size, strings.NewReader("hello")); err == nil {
				t.Errorf("%v: 5 bytes pass as %d", mode, size)
			}
		}
	}
}

// TestLinksOfRar: every kind of link becomes a link without content, which the
// daemon counts and leaves out.
func TestLinksOfRar(t *testing.T) {
	for kind := range uint64(5) {
		b := at.Rar5Files(0, at.Rar5File{Entry: at.Entry{Name: "link"}, Size: 5, Extra: at.Rar5Redirect(kind+1, "a.txt")}, at.Rar5File{Entry: hello})
		equal(t, decoded(t, b), []string{"0 644 a.txt 5 2cf24dba", "2 644 link"})
	}
	// Attributes of Windows: a reparse point is a link.
	h := at.SevenZip(at.Entry{Name: "junction", Data: "C:\\", Mode: 0x0400})
	h = bytes.Replace(h, []byte{0, 0x80, 0, 0x04}, []byte{0x20, 0x04, 0, 0}, 1)
	equal(t, decoded(t, fixStart(h)), []string{"2 0 junction"})
}

// TestNamesStayAsTheyAre: the decoder passes on every name; refusing them is
// the work of the daemon (TestAttackHelperNames in the package archive).
func TestNamesStayAsTheyAre(t *testing.T) {
	for _, name := range []string{"../../etc/passwd", "/etc/passwd", "a/../../b", strings.Repeat("n", 5000)} {
		e := at.Entry{Name: name, Data: "x"}
		for _, b := range [][]byte{at.SevenZip(e), at.Rar4(e), at.Rar5(e)} {
			equal(t, decoded(t, b), []string{"0 644 " + name + " 1 2d711642"})
		}
	}
}

// TestExitCodes: each reason has its own exit code, and the daemon gives each
// code the reason back.
func TestExitCodes(t *testing.T) {
	for err, want := range map[error]string{
		errInvalid: "corrupt", errEncrypted: "encrypted", errMultiVolume: "volume", errTooLarge: "dictionary",
		errEntries: "too many entries", errUnsupported: "unsupported", io.ErrClosedPipe: "corrupt",
	} {
		code := exitCode(fmt.Errorf("wrapped: %w", err))
		got := archive.HelperError(code)
		limit := errors.Is(err, errEntries)
		if !strings.Contains(got.Error(), want) || errors.Is(got, archive.ErrLimit) != limit || errors.Is(got, archive.ErrInvalid) == limit {
			t.Errorf("%v: code %d is %v", err, code, got)
		}
	}
	if exitCode(nil) != 0 {
		t.Error("success is not 0")
	}
	if err := archive.HelperError(2); !errors.Is(err, archive.ErrInvalid) {
		t.Error("a crash is", err)
	}
}

// TestRun: the helper's exit code comes with the stream.
func TestRun(t *testing.T) {
	b := fixture(t, "7z/copy.7z")
	var out bytes.Buffer
	if code := Run(bytes.NewReader(b), int64(len(b)), &out); code != 0 {
		t.Fatal("exit code", code)
	}
	equal(t, list(t, &out), decoded(t, b))
	if code := Run(bytes.NewReader(b), int64(len(b)), failingWriter{}); code != archive.HelperInvalid {
		t.Fatal("exit code without a reader:", code)
	}
	if code := Run(bytes.NewReader(b), 100, &out); code != archive.HelperMultiVolume {
		t.Fatal("exit code of a truncated archive:", code)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// TestAttackMainOutsideTheSandbox: the helper decodes nothing when it was not
// started by the sandbox, so the daemon cannot run it in its own process.
// Task: TASK-0577
func TestAttackMainOutsideTheSandbox(t *testing.T) {
	if code := Main(); code != int(backup.ArchiveRefused) {
		t.Fatal("exit code", code)
	}
}

// fixStart corrects the checksums of a 7z whose header was changed.
func fixStart(b []byte) []byte {
	offset, length := binary.LittleEndian.Uint64(b[12:]), binary.LittleEndian.Uint64(b[20:])
	if end := signatureHeader + offset + length; end <= uint64(len(b)) && length < 1<<20 && offset < 1<<20 {
		return at.SevenZipHeader(b[signatureHeader:signatureHeader+offset], b[signatureHeader+offset:end])
	}
	fixed := at.SevenZipHeader(nil, nil)
	copy(fixed[12:32], b[12:32])
	return append(at.SevenZipStart(fixed[12:32]), b[signatureHeader:]...)
}
