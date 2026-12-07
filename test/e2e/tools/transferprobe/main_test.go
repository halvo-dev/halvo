package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/transfer"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

type decoded struct {
	section transfer.Section
	names   []string
	payload int64
	trailer []byte
	tar     []byte
}

func decode(t *testing.T, body []byte) decoded {
	t.Helper()
	sec, err := transfer.ParseSection(body[:transfer.SectionHeaderSize])
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(body[transfer.SectionHeaderSize:]))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	d := decoded{section: sec, tar: plain[:len(plain)-archive.StreamTrailerSize], trailer: plain[len(plain)-archive.StreamTrailerSize:]}
	tr := tar.NewReader(bytes.NewReader(d.tar))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		d.names = append(d.names, h.Name)
		d.payload += h.Size
	}
	return d
}

func TestCraftedCases(t *testing.T) {
	for _, kind := range []string{"escape-parent", "escape-absolute", "escape-dotdot", "escape-deep"} {
		body, err := craft(kind)
		if err != nil {
			t.Fatal(err)
		}
		d := decode(t, body)
		if d.section.Kind != transfer.SectionData || d.section.Size != d.payload {
			t.Fatalf("%s section %+v, payload %d", kind, d.section, d.payload)
		}
		if len(d.names) != 2 || d.names[0] != "ok.txt" || !strings.Contains(d.names[1], EscapePrefix) {
			t.Fatalf("%s: entries %v", kind, d.names)
		}
		if n := d.names[1]; !strings.HasPrefix(n, "../") && !strings.HasPrefix(n, "/") && !strings.Contains(n, "/../") {
			t.Errorf("%s: %q does not escape", kind, n)
		}
		sum := sha256.Sum256(d.tar)
		if !bytes.Equal(d.trailer[32:], sum[:]) {
			t.Fatalf("%s must carry a correct trailer", kind)
		}
	}
	if d := decode(t, must(t, "escape-deep")); strings.Count(d.names[1], "../") != 8 {
		t.Fatalf("deep escape %q", d.names[1])
	}
	link := decode(t, must(t, "hardlink"))
	if len(link.names) != 2 {
		t.Fatalf("hardlink entries %v", link.names)
	}
	if d := decode(t, must(t, "oversize")); d.section.Size != 1024 || d.payload != 4<<20 {
		t.Fatalf("oversize declares %d for %d", d.section.Size, d.payload)
	}
	d := decode(t, must(t, "trailer"))
	sum := sha256.Sum256(d.tar)
	if bytes.Equal(d.trailer[32:], sum[:]) || d.section.Size != d.payload {
		t.Fatal("the trailer case must differ only in the SHA-256")
	}
	d = decode(t, must(t, "valid"))
	sum = sha256.Sum256(d.tar)
	if !bytes.Equal(d.trailer[32:], sum[:]) {
		t.Fatal("the valid case must be valid")
	}
	cut := must(t, "truncated")
	zr, err := gzip.NewReader(bytes.NewReader(cut[transfer.SectionHeaderSize:]))
	if err == nil {
		if _, err = io.ReadAll(zr); err == nil {
			t.Fatal("the truncated member decodes completely")
		}
	}
	if _, err := craft("other"); err == nil {
		t.Fatal("unknown case accepted")
	}
}

func must(t *testing.T, kind string) []byte {
	t.Helper()
	b, err := craft(kind)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStreamOpensTheSealedTokenAndPosts(t *testing.T) {
	dir := t.TempDir()
	masterFile := filepath.Join(dir, "master.key")
	if err := os.WriteFile(masterFile, bytes.Repeat([]byte{7}, keys.MasterKeySize), 0o600); err != nil {
		t.Fatal(err)
	}
	master, err := keys.LoadMasterKey(masterFile)
	if err != nil {
		t.Fatal(err)
	}
	id := ids.New(ids.Transfer)
	sealed, err := keys.Seal(master, "transfer/"+id+"/token/jti-1", secret.New("the-token"))
	if err != nil {
		t.Fatal(err)
	}
	var auth, path string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"type":"urn:halvo:problem:transfer_verification_failed"}`)
	}))
	defer srv.Close()
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"stream", "-master", masterFile, "-transfer", id, "-jti", "jti-1", "-url", srv.URL, "-case", "trailer"},
		strings.NewReader(base64.StdEncoding.EncodeToString(sealed)), &out, &errb)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if out.String() != "status 422 urn:halvo:problem:transfer_verification_failed\n" {
		t.Fatalf("output %q", out.String())
	}
	if auth != "Bearer the-token" || path != "/api/transfers/"+id+"/stream" {
		t.Fatalf("request %q %q", auth, path)
	}
	if strings.Contains(out.String()+errb.String(), "the-token") {
		t.Fatal("the token was printed")
	}
	// A wrong identity cannot open the envelope.
	code = run(context.Background(), []string{"stream", "-master", masterFile, "-transfer", id, "-jti", "jti-2", "-url", srv.URL, "-case", "trailer"},
		strings.NewReader(base64.StdEncoding.EncodeToString(sealed)), io.Discard, io.Discard)
	if code != exitFailed {
		t.Fatalf("another jti opened the token (exit %d)", code)
	}
}
