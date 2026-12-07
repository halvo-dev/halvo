//go:build linux || darwin

package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/fs"
)

const rootID = "srv_01m834d12we2e8b2v8d8353hcz"

// manifest is an in-memory fs.TempManifest.
type manifest struct {
	mu   sync.Mutex
	rows map[string]fs.TempRecord
}

func (m *manifest) Reserve(_ context.Context, root, name string, kind fs.TempKind) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.rows[name]; ok {
		return fs.ErrExists
	}
	m.rows[name] = fs.TempRecord{RootID: root, Name: name, Kind: kind}
	return nil
}

func (m *manifest) Confirm(_ context.Context, _, name string, id, parent fs.Identity, created time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rows[name]
	r.ID, r.ParentID, r.Created = id, parent, created
	m.rows[name] = r
	return nil
}

func (m *manifest) Forget(_ context.Context, _, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, name)
	return nil
}

func (m *manifest) List(_ context.Context, root string) ([]fs.TempRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []fs.TempRecord
	for _, r := range m.rows {
		if r.RootID == root {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *manifest) has(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.rows[name]
	return ok
}

func (m *manifest) len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rows)
}

type env struct {
	root *fs.Root
	src  *fs.DenylistSource // the server's denylist source (loaded, empty)
	dir  string
	area string // the private recovery area (D50: next to the root)
	m    *manifest
	n    int
}

func owner() fs.Owner {
	uid, gid := unix.Geteuid(), unix.Getegid()
	if uid == 0 || gid == 0 {
		return fs.Owner{UID: 1000, GID: 1000}
	}
	return fs.Owner{UID: uid, GID: gid}
}

func newEnv(t testing.TB, quota int64) *env {
	t.Helper()
	if quota == 0 {
		quota = 1 << 30
	}
	dir := t.TempDir()
	area := dir + ".recovery"
	must(t, os.Mkdir(area, 0700))
	m := &manifest{rows: map[string]fs.TempRecord{}}
	src := fs.NewDenylistSource()
	src.Set(nil)
	r, err := fs.New(context.Background(), dir, fs.Config{
		QuotaBytes: quota, Options: fs.Options{MinFreeBytes: 1, Owner: owner()},
		TempManifest: m, RootID: rootID, RecoveryDir: area, Denylist: src,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	return &env{root: r, src: src, dir: dir, area: area, m: m}
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// put stores data as the root file name.
func (e *env) put(t testing.TB, name string, data []byte) {
	t.Helper()
	must(t, e.root.Create(context.Background(), name, bytes.NewReader(data), int64(len(data)), 0))
}

// extract stores data, extracts it to a fresh destination and returns the
// destination, the result and the error.
func (e *env) extract(t testing.TB, data []byte, lim Limits) (string, Result, error) {
	t.Helper()
	e.n++
	src, dest := fmt.Sprintf("in-%d", e.n), fmt.Sprintf("out-%d", e.n)
	e.put(t, src, data)
	staging, err := e.root.CreateStaging(context.Background(), fmt.Sprintf("extract-%d", e.n))
	must(t, err)
	res, err := Extract(context.Background(), e.root, src, dest, staging, lim, nil)
	if err != nil {
		e.cleanup(t, staging)
		if _, lerr := e.root.Lstat(context.Background(), dest); !errors.Is(lerr, fs.ErrNotFound) {
			t.Fatalf("failed extraction left a destination: %v", lerr)
		}
	}
	return dest, res, err
}

// cleanup runs Cleanup until done and checks that the staging is gone.
func (e *env) cleanup(t testing.TB, staging fs.TempRecord) {
	t.Helper()
	for i := 0; ; i++ {
		done, err := Cleanup(context.Background(), e.root, staging)
		must(t, err)
		if done {
			break
		}
		if i > 1000 {
			t.Fatal("cleanup does not finish")
		}
	}
	if e.m.has(staging.Name) {
		t.Fatal("staging record kept after cleanup")
	}
	if _, err := os.Lstat(filepath.Join(e.area, staging.Name)); !os.IsNotExist(err) {
		t.Fatal("staging directory left after cleanup")
	}
}

// node describes one extracted entry.
type node struct {
	dir  bool
	exec bool
	sum  [32]byte
}

// tree reads the tree below name through the root (never through os).
func (e *env) tree(t testing.TB, name string) map[string]node {
	t.Helper()
	out := map[string]node{}
	var walk func(p, rel string)
	walk = func(p, rel string) {
		d, err := e.root.OpenDir(context.Background(), p)
		must(t, err)
		defer func() { _ = d.Close() }()
		for {
			page, err := d.Next(context.Background(), 256)
			for _, c := range page {
				cp, cr := p+"/"+c.Name, strings.TrimPrefix(rel+"/"+c.Name, "/")
				switch {
				case c.IsDir():
					out[cr] = node{dir: true}
					walk(cp, cr)
				case c.IsRegular():
					f, err := e.root.Open(context.Background(), cp, 0)
					must(t, err)
					h := sha256.New()
					_, err = io.Copy(h, f)
					must(t, err)
					_ = f.Close()
					var n node
					copy(n.sum[:], h.Sum(nil))
					n.exec = c.Perm()&0100 != 0
					if c.Perm()&^0777 != 0 || c.Mode&(unix.S_ISUID|unix.S_ISGID|unix.S_ISVTX) != 0 {
						t.Fatalf("%s: special mode bits %o", cr, c.Mode)
					}
					out[cr] = n
				default:
					t.Fatalf("%s: unexpected type %o", cr, c.Mode)
				}
			}
			if errors.Is(err, io.EOF) || err == nil && len(page) == 0 {
				return
			}
			must(t, err)
		}
	}
	walk(name, "")
	return out
}

func keys(m map[string]node) string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	sort.Strings(k)
	return strings.Join(k, "\n")
}

// zipEntry is one entry of a test zip.
type zipEntry struct {
	name string
	data string
	mode os.FileMode
}

func makeZip(t testing.TB, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			h.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(h)
		must(t, err)
		_, err = io.WriteString(w, e.data)
		must(t, err)
	}
	must(t, zw.Close())
	return buf.Bytes()
}

// tarEntry is one entry of a test tar.
type tarEntry struct {
	hdr  tar.Header
	data string
}

func makeTar(t testing.TB, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := e.hdr
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag == tar.TypeReg && h.Size == 0 {
			h.Size = int64(len(e.data))
		}
		if h.Mode == 0 {
			h.Mode = 0644
		}
		must(t, tw.WriteHeader(&h))
		if e.data != "" {
			_, err := io.WriteString(tw, e.data)
			must(t, err)
		}
	}
	must(t, tw.Close())
	return buf.Bytes()
}

// rawTarHeader builds one 512-byte USTAR header block.
func rawTarHeader(name string, typeflag byte, size int64) []byte {
	b := make([]byte, 512)
	copy(b[0:100], name)
	copy(b[100:108], "0000644\x00")
	copy(b[108:116], "0000000\x00")
	copy(b[116:124], "0000000\x00")
	copy(b[124:136], fmt.Sprintf("%011o\x00", size))
	copy(b[136:148], "00000000000\x00")
	b[156] = typeflag
	copy(b[257:263], "ustar\x00")
	copy(b[263:265], "00")
	copy(b[148:156], "        ")
	var sum int
	for _, c := range b {
		sum += int(c)
	}
	copy(b[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return b
}

func pad512(b []byte) []byte {
	if r := len(b) % 512; r != 0 {
		b = append(b, make([]byte, 512-r)...)
	}
	return b
}

// rawTar is a one-entry tar built from raw header bytes (names archive/tar
// refuses to write).
func rawTar(name string, typeflag byte, data string) []byte {
	b := rawTarHeader(name, typeflag, int64(len(data)))
	b = append(b, pad512([]byte(data))...)
	return append(b, make([]byte, 1024)...)
}
