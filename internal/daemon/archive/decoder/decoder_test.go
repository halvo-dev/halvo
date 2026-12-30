//go:build linux || darwin

package decoder

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	at "github.com/halvo/halvo/internal/daemon/archive/archivetest"
)

const testdata = "../testdata"

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := iofs.ReadFile(os.DirFS(testdata), name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decode(b []byte) ([]byte, error) {
	var out bytes.Buffer
	err := Decode(bytes.NewReader(b), int64(len(b)), &out)
	return out.Bytes(), err
}

// list describes the entries of a tar stream, sorted: the type, the
// permission bits, the name, and the length and a part of the checksum of the
// content.
func list(t testing.TB, stream io.Reader) []string {
	t.Helper()
	var out []string
	r := tar.NewReader(stream)
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			slices.Sort(out)
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("%c %o %s", h.Typeflag, h.Mode, h.Name)
		if h.Typeflag == tar.TypeReg {
			line += content(body)
		}
		out = append(out, line)
	}
}

func content(b []byte) string {
	sum := sha256.Sum256(b)
	return fmt.Sprintf(" %d %x", len(b), sum[:4])
}

func decoded(t testing.TB, b []byte) []string {
	t.Helper()
	stream, err := decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return list(t, bytes.NewReader(stream))
}

func equal(t testing.TB, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestSevenZipFixtures: what 7-Zip wrote decodes to the tree it came from,
// with every method, solid or not, and with a plain or a packed header.
// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestSevenZipFixtures(t *testing.T) {
	tree := list(t, bytes.NewReader(fixture(t, "tree-gnu.tar")))
	small := slices.DeleteFunc(slices.Clone(tree), func(s string) bool { return strings.Contains(s, "top/data.bin") })
	if len(small) != len(tree)-1 {
		t.Fatal("top/data.bin is not in the tree")
	}
	equal(t, decoded(t, fixture(t, "7z/lzma2.7z")), tree)
	for _, name := range []string{"lzma", "ppmd", "bzip2", "deflate", "copy", "files"} {
		t.Run(name, func(t *testing.T) { equal(t, decoded(t, fixture(t, "7z/"+name+".7z")), small) })
	}
	t.Run("bcj2", func(t *testing.T) {
		var code []byte
		for i := range uint32(1024) {
			code = binary.LittleEndian.AppendUint32(append(code, 0x8b, 0xc3, 0xe8), 0x10000-7*i)
		}
		want := append(slices.Clone(small), "0 644 top/code.bin"+content(code))
		slices.Sort(want)
		equal(t, decoded(t, fixture(t, "7z/bcj2.7z")), want)
	})
	t.Run("links", func(t *testing.T) {
		want := append(slices.Clone(small), "2 777 top/link", "2 777 top/outside")
		slices.Sort(want)
		equal(t, decoded(t, fixture(t, "7z/links.7z")), want)
	})
}

// TestSevenZipWithoutAttributes: a directory is one also when the archive has
// no attributes that say so, for all of its entries or for some.
// Task: TASK-0577
func TestSevenZipWithoutAttributes(t *testing.T) {
	entries := []at.Entry{
		{Name: "plugins/a.yml", Data: "hello"}, {Name: "plugins", Mode: at.Dir | 0o755}, {Name: "empty"}, {Name: "plugins/b", Mode: at.Dir | 0o700},
	}
	equal(t, decoded(t, at.SevenZip(entries...)), []string{"0 644 empty" + content(nil), "0 644 plugins/a.yml" + content([]byte("hello")), "5 700 plugins/b/", "5 755 plugins/"})
	for i := range entries {
		entries[i].NoAttributes = i != 3
	}
	equal(t, decoded(t, at.SevenZip(entries...)), []string{"0 666 empty" + content(nil), "0 666 plugins/a.yml" + content([]byte("hello")), "5 700 plugins/b/", "5 777 plugins/"})
	entries[3].NoAttributes = true
	equal(t, decoded(t, at.SevenZip(entries...)), []string{"0 666 empty" + content(nil), "0 666 plugins/a.yml" + content([]byte("hello")), "5 777 plugins/", "5 777 plugins/b/"})
	// More directories than one byte has marks, and none.
	many := []at.Entry{{Name: "f", Data: "x", NoAttributes: true}}
	want := []string{"0 666 f" + content([]byte("x"))}
	for i := range 20 {
		name := fmt.Sprintf("n%02d", i)
		if e := (at.Entry{Name: name, NoAttributes: true}); i%3 == 0 {
			many, want = append(many, e), append(want, "0 666 "+name+content(nil))
		} else {
			e.Mode = at.Dir
			many, want = append(many, e), append(want, "5 777 "+name+"/")
		}
	}
	slices.Sort(want)
	equal(t, decoded(t, at.SevenZip(many...)), want)
}

// TestRarFixtures: what RAR wrote decodes to its files, for rar 4 and rar 5.
// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestRarFixtures(t *testing.T) {
	for name, want := range map[string][]string{
		"rar4": {
			"0 644 test.txt 20 5a5f16e0", "0 644 testdir/test.txt 20 5a5f16e0", "2 777 testlink", "5 755 testdir/", "5 755 testemptydir/",
		},
		"rar4-compressed": {"0 40 lowdist-reset.bin 64 353d5f7a"},
		"rar5-compressed": {"0 644 test.bin 1200 588870a2"},
		"rar5-solid": {
			"0 644 test.bin 1200 588870a2", "0 644 test1.bin 4096 7d89f86f", "0 644 test2.bin 4096 f81e6fce", "0 644 test3.bin 4096 5e621f2b",
			"0 644 test4.bin 4096 2627f401", "0 644 test5.bin 4096 b0622b64", "0 644 test6.bin 4096 0b79ce23",
		},
		"rar5-symlink":  {"0 644 file.txt 5 a883dafc", "2 755 dirlink", "2 755 symlink.txt", "5 755 dir/"},
		"rar5-hardlink": {"0 644 file.txt 5 a883dafc", "2 644 hardlink.txt"},
	} {
		t.Run(name, func(t *testing.T) { equal(t, decoded(t, fixture(t, "rar/"+name+".rar")), want) })
	}
}

// TestFixturesAreListed: every fixture is in the list that names its origin,
// with its checksum, and the list names nothing else.
func TestFixturesAreListed(t *testing.T) {
	want := map[string]string{}
	for _, dir := range []string{"7z", "rar"} {
		files, err := os.ReadDir(filepath.Join(testdata, dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if name := dir + "/" + f.Name(); f.Name() != "generate.sh" {
				want[name] = fmt.Sprintf("%x", sha256.Sum256(fixture(t, name)))
			}
		}
	}
	for line := range strings.Lines(string(fixture(t, "README.md"))) {
		cells := strings.Split(line, "`")
		if len(cells) < 5 || len(cells[3]) != 64 {
			continue
		}
		if want[cells[1]] != cells[3] {
			t.Errorf("%s: the list says %s, the file has %q", cells[1], cells[3], want[cells[1]])
		}
		delete(want, cells[1])
	}
	for name := range want {
		t.Errorf("%s is not in the list", name)
	}
}
