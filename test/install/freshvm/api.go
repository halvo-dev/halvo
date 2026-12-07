package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP is HMAC-SHA-1 (the panel's TOTP)
	"crypto/sha256"
	"crypto/tls"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"time"
)

// api is a panel client: one cookie jar (the setup session cookie and the
// panel session cookie), TLS pinned to the certificate fingerprint that
// `halvo setup code` printed on the VM's terminal (as an operator compares
// it in the browser, D21).
type api struct {
	base string
	hc   *http.Client
	// observe receives only the method, route and duration; never bodies,
	// headers or query parameters carrying credentials.
	observe func(method, route string, took time.Duration)
}

// normFingerprint turns "AB:CD:…" or "abcd…" into lowercase hex.
func normFingerprint(fp string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(strings.TrimSpace(fp)))
}

func newAPI(base, fingerprint string) (*api, error) {
	want := normFingerprint(fingerprint)
	if len(want) != 64 {
		return nil, fmt.Errorf("panel fingerprint %q is not a SHA-256", fingerprint)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			// The self-signed panel certificate is checked by its pinned
			// fingerprint below, not by a CA (D21, T-I04).
			InsecureSkipVerify: true, //nolint:gosec // replaced by VerifyConnection's pin
			// VerifyConnection runs on resumed sessions too.
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("no panel certificate")
				}
				sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
				if hex.EncodeToString(sum[:]) != want {
					return errors.New("the panel certificate does not match the printed fingerprint")
				}
				return nil
			},
		},
		ResponseHeaderTimeout: 60 * time.Second,
	}
	return &api{base: strings.TrimSuffix(base, "/"), hc: &http.Client{Jar: jar, Transport: tr, Timeout: 90 * time.Second}}, nil
}

// apiError is a non-expected answer of the panel.
type apiError struct {
	Method, Path string
	Status       int
	Code         string
	Body         string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d %s: %s", e.Method, e.Path, e.Status, e.Code, e.Body)
}

// call sends one request; any status outside want is an *apiError. out, if
// not nil, receives the decoded JSON body.
func (a *api) call(ctx context.Context, method, path string, in, out any, want ...int) error {
	started := time.Now()
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return err
	}
	defer func() {
		if a.observe != nil {
			a.observe(method, req.URL.Path, time.Since(started))
		}
	}()
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	res, err := a.hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return err
	}
	for _, w := range want {
		if res.StatusCode == w {
			if out != nil && len(data) > 0 {
				return json.Unmarshal(data, out)
			}
			return nil
		}
	}
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(data, &p)
	text := string(data)
	if len(text) > 2000 {
		text = text[:2000] + "…"
	}
	return &apiError{Method: method, Path: path, Status: res.StatusCode, Code: p.Code, Body: text}
}

// problemCode returns the code of an *apiError, or "".
func problemCode(err error) (int, string) {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status, e.Code
	}
	return 0, ""
}

// totp is RFC 6238 (SHA-1, 30 s, 6 digits) for the secret of TotpSetup.
func totp(secret string, at time.Time) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(secret))
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(at.Unix()/30)) //nolint:gosec // Unix time after 1970
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1_000_000), nil
}
