// Command transferprobe is the malicious source of the E2E transfer suite
// (SPEC-0011 T-X01, TASK-0110 negative case 1). It plays a compromised
// source node that holds the current attempt's real data-path token and
// sends a crafted stream to the target's streamTransfer endpoint:
//
//	transferprobe stream -master FILE -transfer ID -jti JTI -url https://IP:PORT -case CASE
//
// The sealed token of servers.transfers (token_sealed, base64) arrives on
// stdin and is opened with the run's master key (keys.Open with the
// identity the panel sealed it under); it is never printed. CASE is one of
//
//	escape-parent    one entry "../halvo-escape-…" (one level up)
//	escape-absolute  one entry "/tmp/halvo-escape-…"
//	escape-dotdot    one entry "a/../../halvo-escape-…"
//	escape-deep      one entry "../../../../../../../../halvo-escape-…",
//	                 above the node's whole root
//	hardlink         a hard link entry to /etc/passwd
//	oversize         a section that declares 1 KiB and carries 4 MiB (D44)
//	trailer          a valid tar of two files with a wrong SHA-256 in its trailer
//	truncated        a valid stream cut before its trailer
//	valid            a valid stream of two files (the harness replays an
//	                 older attempt's token with it)
//
// Each escape stream holds a valid entry first and exactly one escaping one
// with a correct trailer, so extraction reaches it. Every escaping name
// starts with "halvo-escape-" so the harness can search the target for it. Output: one line "status <code> <problem type>".
// Exit codes: 0 the request completed (any status), 1 usage, 2 failure.
//
// The probe trusts no CA and checks no pin: it is the attacker, and the
// target authenticates it only by the token (D11, D35(3)).
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/transfer"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/ids"
)

const (
	exitOK = iota
	exitUsage
	exitFailed
)

// EscapePrefix starts every name the escape case tries to place outside
// the staging tree.
const EscapePrefix = "halvo-escape-"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "stream" {
		_, _ = fmt.Fprintln(stderr, "usage: transferprobe stream -master FILE -transfer ID -jti JTI -url https://IP:PORT -case CASE")
		return exitUsage
	}
	f := flag.NewFlagSet("stream", flag.ContinueOnError)
	f.SetOutput(stderr)
	master := f.String("master", "", "the run's master key file")
	transferID := f.String("transfer", "", "transfer ID")
	jti := f.String("jti", "", "token_jti of the current attempt")
	target := f.String("url", "", "the target's data-path origin")
	kind := f.String("case", "", "one of the cases above")
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 || *master == "" || !ids.Valid(ids.Transfer, *transferID) ||
		*jti == "" || len(*jti) > 64 || !validOrigin(*target) {
		_, _ = fmt.Fprintln(stderr, "usage: invalid flags")
		return exitUsage
	}
	body, err := craft(*kind)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "usage:", err)
		return exitUsage
	}
	token, err := openToken(stdin, *master, *transferID, *jti)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "transferprobe: cannot open the attempt token")
		return exitFailed
	}
	status, problem, err := send(ctx, *target, *transferID, token, body)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "transferprobe: request failed:", err)
		return exitFailed
	}
	if _, err := fmt.Fprintf(stdout, "status %d %s\n", status, problem); err != nil {
		return exitFailed
	}
	return exitOK
}

func validOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.Path == "" && u.RawQuery == "" && u.User == nil
}

// openToken reads the base64 envelope from stdin and opens it under the
// panel's sealing identity (internal/panel/servers tokenIdentity).
func openToken(stdin io.Reader, masterFile, transferID, jti string) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 128<<10))
	if err != nil {
		return "", err
	}
	sealed, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(raw)), ""))
	if err != nil {
		return "", err
	}
	master, err := keys.LoadMasterKey(masterFile)
	if err != nil {
		return "", err
	}
	tok, err := keys.Open(master, "transfer/"+transferID+"/token/"+jti, sealed)
	if err != nil {
		return "", err
	}
	return tok.Reveal(), nil
}

type entry struct {
	name string
	body []byte
	link string // a hard link entry's target; body is empty
}

// craft builds the framed body of one case: a data section header and one
// gzip member of tar ‖ trailer.
func craft(kind string) ([]byte, error) {
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return nil, err
	}
	tag := fmt.Sprintf("%x", suffix)
	inside := entry{name: "ok.txt", body: []byte("inside\n")}
	escape := func(name string) ([]byte, error) {
		entries := []entry{inside, {name: name, body: []byte("escaped\n")}}
		return frame(entries, payload(entries), false, false)
	}
	switch kind {
	case "escape-parent":
		return escape("../" + EscapePrefix + tag + "-parent")
	case "escape-absolute":
		return escape("/tmp/" + EscapePrefix + tag + "-absolute")
	case "escape-dotdot":
		return escape("a/../../" + EscapePrefix + tag + "-dotdot")
	case "escape-deep":
		return escape(strings.Repeat("../", 8) + EscapePrefix + tag + "-deep")
	case "hardlink":
		entries := []entry{inside, {name: EscapePrefix + tag + "-hardlink", link: "/etc/passwd"}}
		return frame(entries, payload(entries), false, false)
	case "oversize":
		big := make([]byte, 4<<20)
		if _, err := rand.Read(big); err != nil {
			return nil, err
		}
		return frame([]entry{{name: "big.bin", body: big}}, 1024, false, false)
	case "trailer":
		entries := []entry{{name: "a.txt", body: []byte("one\n")}, {name: "b.txt", body: []byte("two\n")}}
		return frame(entries, payload(entries), true, false)
	case "truncated":
		entries := []entry{{name: "a.txt", body: []byte("one\n")}, {name: "b.txt", body: []byte("two\n")}}
		return frame(entries, payload(entries), false, true)
	case "valid":
		entries := []entry{{name: "a.txt", body: []byte("one\n")}, {name: "b.txt", body: []byte("two\n")}}
		return frame(entries, payload(entries), false, false)
	}
	return nil, errors.New("unknown case")
}

func payload(entries []entry) int64 {
	var n int64
	for _, e := range entries {
		n += int64(len(e.body))
	}
	return n
}

func frame(entries []entry, declared int64, wrongTrailer, truncate bool) ([]byte, error) {
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), ModTime: time.Unix(1_700_000_000, 0), Format: tar.FormatPAX, Typeflag: tar.TypeReg}
		if e.link != "" {
			hdr.Typeflag, hdr.Linkname, hdr.Size = tar.TypeLink, e.link, 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(e.body); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	trailer := archive.StreamTrailer{Entries: int64(len(entries)), TarBytes: int64(tarBuf.Len()), SHA256: sha256.Sum256(tarBuf.Bytes())}
	if wrongTrailer {
		trailer.SHA256[0] ^= 0xff
	}
	tb, err := trailer.MarshalBinary()
	if err != nil {
		return nil, err
	}
	header, err := transfer.Section{Kind: transfer.SectionData, Size: declared}.MarshalBinary()
	if err != nil {
		return nil, err
	}
	var member bytes.Buffer
	zw, err := gzip.NewWriterLevel(&member, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(tarBuf.Bytes()); err != nil {
		return nil, err
	}
	if _, err := zw.Write(tb); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	body := member.Bytes()
	if truncate {
		// Cut inside the member: the trailer and the gzip footer are gone.
		body = body[:len(body)/2]
	}
	return append(header, body...), nil
}

func send(ctx context.Context, origin, transferID, token string, body []byte) (int, string, error) {
	tr := &http.Transport{
		Proxy: nil,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, //nolint:gosec // the attacker of T-X01 checks nothing; the target authenticates it by the token only
		},
		ResponseHeaderTimeout: 2 * time.Minute,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 3 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/transfers/"+transferID+"/stream", bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = res.Body.Close() }()
	var problem struct {
		Type string `json:"type"`
	}
	if res.StatusCode != http.StatusNoContent {
		_ = json.NewDecoder(bufio.NewReader(io.LimitReader(res.Body, 64<<10))).Decode(&problem)
	}
	if problem.Type == "" {
		problem.Type = "-"
	}
	return res.StatusCode, problem.Type, nil
}
