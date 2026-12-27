package acmecert_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"sync"
	"testing"
	"time"
)

// fakeCA is an ACME CA in memory (an http.RoundTripper, so it also runs in a
// synctest bubble). It checks no signature; what it validates is the test's
// validate function. The suites against a real CA are in pebble_test.go.
type fakeCA struct {
	t     *testing.T
	token string
	// validate decides on the challenge when the client accepts it: true is
	// valid, false invalid; nil leaves the authorization pending for ever.
	validate func(token string) bool
	// finalizing runs when the client asks for the certificate of a
	// validated order; nil does nothing.
	finalizing func()

	mu       sync.Mutex
	requests int
	status   string // of the authorization
	key      *ecdsa.PrivateKey
	cert     []byte
}

func newFakeCA(t *testing.T, token string, validate func(string) bool) *fakeCA {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeCA{t: t, token: token, validate: validate, status: "pending", key: key}
}

func (f *fakeCA) client() *http.Client { return &http.Client{Transport: f} }

func (f *fakeCA) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

const caURL = "https://ca.test"

func (f *fakeCA) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.requests++
	f.mu.Unlock()
	var payload []byte
	if r.Body != nil {
		var jws struct{ Payload string }
		if err := json.NewDecoder(r.Body).Decode(&jws); err == nil {
			payload, _ = base64.RawURLEncoding.DecodeString(jws.Payload)
		}
		_ = r.Body.Close()
	}
	switch r.URL.Path {
	case "/dir":
		return f.json(200, "", map[string]any{"newNonce": caURL + "/nonce", "newAccount": caURL + "/account", "newOrder": caURL + "/new-order"})
	case "/nonce":
		return f.json(200, "", nil)
	case "/account":
		return f.json(201, caURL+"/account/1", map[string]any{"status": "valid"})
	case "/new-order":
		return f.json(201, caURL+"/order", f.order())
	case "/order":
		return f.json(200, "", f.order())
	case "/authz":
		return f.json(200, "", f.authz())
	case "/challenge":
		if f.validate != nil {
			status := "invalid"
			if f.validate(f.token) {
				status = "valid"
			}
			f.mu.Lock()
			f.status = status
			f.mu.Unlock()
		}
		return f.json(200, "", f.authz()["challenges"].([]map[string]any)[0])
	case "/finalize":
		if f.finalizing != nil {
			f.finalizing()
		}
		var req struct{ CSR string }
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		if err := f.issue(req.CSR); err != nil {
			return nil, err
		}
		return f.json(200, caURL+"/order", f.order())
	case "/cert":
		return f.answer(200, "", "application/pem-certificate-chain", f.cert), nil
	}
	return nil, errors.New("fake CA: " + r.URL.Path)
}

func (f *fakeCA) order() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := map[string]any{"status": "pending", "authorizations": []string{caURL + "/authz"}, "finalize": caURL + "/finalize",
		"identifiers": []map[string]string{{"type": "dns", "value": testDomain}}}
	switch {
	case f.cert != nil:
		o["status"], o["certificate"] = "valid", caURL+"/cert"
	case f.status == "valid":
		o["status"] = "ready"
	case f.status == "invalid":
		o["status"] = "invalid"
	}
	return o
}

func (f *fakeCA) authz() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return map[string]any{"status": f.status, "identifier": map[string]string{"type": "dns", "value": testDomain},
		"challenges": []map[string]any{{"type": "http-01", "url": caURL + "/challenge", "token": f.token, "status": f.status}}}
}

func (f *fakeCA) issue(csr string) error {
	der, err := base64.RawURLEncoding.DecodeString(csr)
	if err != nil {
		return err
	}
	req, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake"}, DNSNames: req.DNSNames,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour)}
	cert, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, req.PublicKey, f.key)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.cert = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
	f.mu.Unlock()
	return nil
}

func (f *fakeCA) json(status int, location string, v any) (*http.Response, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return f.answer(status, location, "application/json", body), nil
}

func (f *fakeCA) answer(status int, location, contentType string, body []byte) *http.Response {
	h := http.Header{"Content-Type": {contentType}, "Replay-Nonce": {"nonce"}}
	if location != "" {
		h.Set("Location", location)
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: h, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}
}
