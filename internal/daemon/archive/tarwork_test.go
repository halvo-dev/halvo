//go:build linux || darwin

package archive

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// paxRecord is one "<len> key=value\n" PAX record.
func paxRecord(key, value string) []byte {
	body := " " + key + "=" + value + "\n"
	n := len(body) + 1
	for len(fmt.Sprint(n))+len(body) != n {
		n++
	}
	return []byte(fmt.Sprint(n) + body)
}

// localPAX is one local PAX extended header with its padded records.
func localPAX(records []byte) []byte {
	return append(rawTarHeader("././@PaxHeader", 'x', int64(len(records))), pad512(records)...)
}

func gzipped(t testing.TB, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, err := w.Write(b)
	must(t, err)
	must(t, w.Close())
	return buf.Bytes()
}

// DAEMON-02: every byte the tar parser consumes is charged, not only file
// payload: a run of individually valid local PAX headers (consumed inside
// one tar.Reader.Next, so no entry is counted) and the discarded body of a
// skipped entry hit the per-entry metadata window or the ratio bound.
func TestExtractChargesTarParserWork(t *testing.T) {
	e := newEnv(t, 0)
	var flood []byte
	for range 60 {
		flood = append(flood, localPAX(paxRecord("comment", strings.Repeat("p", 100<<10)))...)
	}
	flood = append(flood, rawTar("a", '0', "")...)
	unknown := func(size int) []byte {
		return append(append(rawTarHeader("blob", 'Z', int64(size)), make([]byte, (size+511)/512*512)...), make([]byte, 1024)...)
	}
	noRatio := Limits{MaxRatio: 1 << 40}
	for _, c := range []struct {
		name string
		data []byte
		lim  Limits
	}{
		{"PAX header flood", gzipped(t, flood), noRatio},
		{"PAX header flood, plain tar", flood, Limits{}},
		{"skipped body beyond the window", gzipped(t, unknown(tarHeaderWindow+(1<<20))), noRatio},
		{"skipped body beyond the ratio", gzipped(t, unknown(2<<20)), Limits{MaxRatio: 250, RatioGraceBytes: 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, res, err := e.extract(t, c.data, c.lim)
			if !errors.Is(err, ErrLimit) {
				t.Fatalf("err = %v (result %+v), want %v", err, res, ErrLimit)
			}
		})
	}
	if e.m.len() != 0 {
		t.Fatalf("%d records left", e.m.len())
	}
}

// The parser-work bounds leave valid archives alone: an entry with a PAX
// header near the 1 MiB limit of § Limits, skipped link entries and a
// plain file extract under the default limits, also with a header that
// compresses well.
func TestExtractTarParserWorkAllowsLargeValidHeaders(t *testing.T) {
	e := newEnv(t, 0)
	var data []byte
	data = append(data, localPAX(paxRecord("comment", strings.Repeat("c", 1<<20-64)))...)
	data = append(data, rawTarHeader("big", '0', 4)...)
	data = append(data, pad512([]byte("data"))...)
	for i := range 3 {
		data = append(data, rawTarHeader(fmt.Sprintf("link%d", i), '2', 0)...)
	}
	data = append(data, rawTar("small", '0', "x")...)
	dest, res, err := e.extract(t, gzipped(t, data), DefaultLimits())
	must(t, err)
	if res.Entries != 5 || res.Skipped != 3 || keys(e.tree(t, dest)) != "big\nsmall" {
		t.Fatalf("result %+v, tree:\n%s", res, keys(e.tree(t, dest)))
	}
}
