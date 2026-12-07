//go:build linux || darwin

package transfer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"testing"

	"github.com/halvo/halvo/internal/daemon/archive"
)

func sectionBytes(t testing.TB, kind uint8, size int64, member []byte) []byte {
	t.Helper()
	h, err := Section{Kind: kind, Size: size}.MarshalBinary()
	must(t, err)
	return append(h, member...)
}

func tarOf(t testing.TB, nameContent ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for i := 0; i+1 < len(nameContent); i += 2 {
		must(t, tw.WriteHeader(&tar.Header{Name: nameContent[i], Mode: 0600, Size: int64(len(nameContent[i+1])), Typeflag: tar.TypeReg, Format: tar.FormatPAX}))
		_, err := tw.Write([]byte(nameContent[i+1]))
		must(t, err)
	}
	must(t, tw.Close())
	return b.Bytes()
}

// member is one archive.StreamTree-shaped gzip member over tarData.
func member(t testing.TB, tarData []byte, entries int64, sum [32]byte) []byte {
	t.Helper()
	tr := archive.StreamTrailer{Entries: entries, TarBytes: int64(len(tarData)), SHA256: sum}
	b, err := tr.MarshalBinary()
	must(t, err)
	var out bytes.Buffer
	zw, err := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	must(t, err)
	_, err = zw.Write(append(append([]byte{}, tarData...), b...))
	must(t, err)
	must(t, zw.Close())
	return out.Bytes()
}

func emptyStream(t testing.TB) []byte {
	t.Helper()
	data := tarOf(t)
	return member(t, data, 0, sha256.Sum256(data))
}

func corruptTrailer(t testing.TB, data []byte) []byte {
	t.Helper()
	sum := sha256.Sum256(data)
	sum[0] ^= 1
	return member(t, data, 1, sum)
}

type blockingReader struct {
	r       io.Reader
	started chan struct{}
	release chan struct{}
	once    bool
}

func (b *blockingReader) Read(p []byte) (int, error) {
	if !b.once {
		b.once = true
		close(b.started)
		<-b.release
	}
	return b.r.Read(p)
}

func header(kind, version byte, reserved []byte, size uint64) []byte {
	b := make([]byte, SectionHeaderSize)
	copy(b, "HALVOSEC")
	b[8], b[9] = version, kind
	copy(b[10:16], reserved)
	binary.BigEndian.PutUint64(b[16:], size)
	return b
}

// Re-check R2: the parser refuses every malformed header before any
// arithmetic; the size range is 0 … MaxInt64.
func TestParseSection(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    []byte
		ok   bool
		size int64
	}{
		{"zero size", header(1, 1, nil, 0), true, 0},
		{"max int64", header(2, 1, nil, math.MaxInt64), true, math.MaxInt64},
		{"max int64 + 1", header(1, 1, nil, math.MaxInt64+1), false, 0},
		{"max uint64", header(1, 1, nil, math.MaxUint64), false, 0},
		{"unknown kind", header(3, 1, nil, 1), false, 0},
		{"kind zero", header(0, 1, nil, 1), false, 0},
		{"version 0", header(1, 0, nil, 1), false, 0},
		{"version 2", header(1, 2, nil, 1), false, 0},
		{"reserved byte", header(1, 1, []byte{0, 0, 0, 0, 0, 1}, 1), false, 0},
		{"wrong magic", append([]byte("HALVOTRS"), header(1, 1, nil, 1)[8:]...), false, 0},
		{"short", header(1, 1, nil, 1)[:23], false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := ParseSection(tc.b)
			if tc.ok != (err == nil) || (err != nil && !errors.Is(err, ErrFraming)) || (tc.ok && s.Size != tc.size) {
				t.Fatal(s, err)
			}
		})
	}
	if _, err := (Section{Kind: 1, Size: -1}).MarshalBinary(); err == nil {
		t.Fatal("negative size encoded")
	}
}

// The member reader yields exactly one gzip member and leaves the framer at
// the next header, so archive's trailing-data check holds per section.
func TestFramerMemberBoundary(t *testing.T) {
	m1, m2 := emptyStream(t), member(t, tarOf(t, "a", "b"), 1, sha256.Sum256(tarOf(t, "a", "b")))
	body := append(sectionBytes(t, SectionData, 0, m1), sectionBytes(t, SectionRepository, 1, m2)...)
	f := newFramer(bytes.NewReader(body), true)
	for _, want := range [][]byte{m1, m2} {
		if _, err := f.next(); err != nil {
			t.Fatal(err)
		}
		r, stop := f.member()
		got, err := io.ReadAll(r)
		must(t, err)
		must(t, stop())
		if !bytes.Equal(got, want) {
			t.Fatalf("member has %d bytes, want %d", len(got), len(want))
		}
	}
	must(t, f.end())
	// A truncated member fails the shadow decoder.
	f = newFramer(bytes.NewReader(sectionBytes(t, SectionData, 0, m1[:len(m1)-3])), false)
	_, err := f.next()
	must(t, err)
	r, stop := f.member()
	if _, err = io.ReadAll(r); err == nil {
		t.Fatal("truncated member read without error")
	}
	if stop() == nil {
		t.Fatal("no shadow error")
	}
}

// S-07: a large stream through the framer needs no memory beyond its
// buffers and the consumer may stop early without leaking the decoder.
func TestFramerConsumerStopsEarly(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 4<<20)
	m := member(t, tarOf(t, "big", string(big)), 1, sha256.Sum256(tarOf(t, "big", string(big))))
	f := newFramer(bytes.NewReader(sectionBytes(t, SectionData, int64(len(big)), m)), false)
	_, err := f.next()
	must(t, err)
	r, stop := f.member()
	buf := make([]byte, 100)
	_, err = io.ReadFull(r, buf)
	must(t, err)
	if err = stop(); err == nil {
		t.Fatal("an early stop must report the interrupted shadow decoder")
	}
}

func FuzzSectionHeader(f *testing.F) {
	f.Add(header(1, 1, nil, 0))
	f.Add(header(2, 1, nil, math.MaxUint64))
	f.Fuzz(func(t *testing.T, b []byte) {
		s, err := ParseSection(b)
		if err != nil {
			return
		}
		if s.Size < 0 || (s.Kind != SectionData && s.Kind != SectionRepository) {
			t.Fatal(s)
		}
		round, err := s.MarshalBinary()
		if err != nil || !bytes.Equal(round, b) {
			t.Fatal("round trip", err)
		}
	})
}
