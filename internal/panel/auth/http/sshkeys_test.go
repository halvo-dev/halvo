package http_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/panel/auth/authfake"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0009 AC-28 over HTTP (TASK-0151; D9, D21, D23, D42): the SSH-key
// routes and the SFTP switch — sudo for creation and removal, 201/204 and
// the rotated cookie, the fixed refusal reasons without key material, the
// strict bodies.

type sshKeyBody struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	CreatedAt   string `json:"created_at"`
}

var sshKeyIDPattern = regexp.MustCompile(`^sshk_[0-9a-z]{26}$`)

func sshKeyLine(t *testing.T, comment string) (string, ssh.PublicKey) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))) + " " + comment, k
}

func TestSshKeysHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	authfake.Install(p)
	u := p.CreateUser("http-sshk", false)
	plain := p.Login(u)
	line, pub := sshKeyLine(t, "secret-comment@host")
	const base = "/api/client/account/ssh-keys"

	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: base, Cookie: plain, Body: map[string]any{"name": "Laptop", "public_key": line}})
	if res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
		t.Fatalf("create without sudo: %d %s", res.Status, res.Body)
	}
	c := sudo(t, p, plain, u.Password)
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: base, Cookie: c, Body: map[string]any{"name": "Laptop", "public_key": line}})
	var k sshKeyBody
	res.JSON(t, &k)
	if res.Status != http.StatusCreated || res.Header.Get("Cache-Control") != "no-store" || !sshKeyIDPattern.MatchString(k.ID) ||
		k.Name != "Laptop" || k.Type != "ssh-ed25519" || k.Fingerprint != ssh.FingerprintSHA256(pub) || !strings.HasSuffix(k.CreatedAt, "Z") {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	if strings.Contains(string(res.Body), "secret-comment") {
		t.Fatal("the comment was echoed")
	}
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: base, Cookie: c, Body: map[string]any{"name": "Again", "public_key": line}})
	if res.Status != http.StatusConflict || res.Code() != "ssh_key_exists" {
		t.Fatalf("duplicate: %d %s", res.Status, res.Body)
	}

	// Refused key lines: 422 ssh_key_invalid with one fixed reason as the
	// whole detail; neither the key nor the comment comes back.
	b64 := strings.Fields(line)[1]
	for body, reason := range map[string]string{
		"ssh-ed25519 AAAA secret-comment":            "malformed",
		`command="x" ` + line:                        "options_not_allowed",
		"ssh-dss " + b64 + " secret-comment":         "malformed",
		line + " " + strings.Repeat("x", 16<<10):     "too_long",
		strings.Replace(line, "ssh-ed25519", "x", 1): "malformed",
	} {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: base, Cookie: c, Body: map[string]any{"name": "Bad", "public_key": body}})
		var prob struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		}
		res.JSON(t, &prob)
		if res.Status != http.StatusUnprocessableEntity || prob.Code != "ssh_key_invalid" || prob.Detail != reason {
			t.Errorf("%.40q: %d %s, want %s", body, res.Status, res.Body, reason)
		}
		if strings.Contains(string(res.Body), "secret-comment") || strings.Contains(string(res.Body), b64[:16]) {
			t.Errorf("%.40q: the refusal echoes the line: %s", body, res.Body)
		}
	}
	for _, bad := range []struct {
		body    any
		pointer string
	}{
		{map[string]any{"name": "x"}, "/public_key"},
		{map[string]any{"public_key": line}, "/name"},
		{map[string]any{"name": "", "public_key": line}, "/name"},
		{map[string]any{"name": strings.Repeat("n", 65), "public_key": line}, "/name"},
		{map[string]any{"name": 5, "public_key": line}, "/name"},
		{map[string]any{"name": "x", "public_key": line, "comment": "x"}, "/comment"},
	} {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: base, Cookie: c, Body: bad.body})
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" || !strings.Contains(string(res.Body), `"pointer":"`+bad.pointer+`"`) {
			t.Errorf("%v: %d %s", bad.body, res.Status, res.Body)
		}
	}

	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: base, Cookie: c})
	var list struct {
		Data []sshKeyBody `json:"data"`
	}
	res.JSON(t, &list)
	if res.Status != http.StatusOK || len(list.Data) != 1 || list.Data[0] != k {
		t.Fatalf("list: %d %s", res.Status, res.Body)
	}

	// The removal needs sudo, answers 204 with the rotated cookie and ends
	// the user's other sessions (D42, D72).
	other := p.Login(u)
	res = p.Do(paneltest.Request{Method: http.MethodDelete, Path: base + "/" + k.ID, Cookie: other})
	if res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
		t.Fatalf("delete without sudo: %d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodDelete, Path: base + "/sshk_notanid", Cookie: c})
	if res.Status != http.StatusUnprocessableEntity && res.Status != http.StatusBadRequest {
		t.Fatalf("malformed ID: %d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodDelete, Path: base + "/" + ids.New(ids.SSHKey), Cookie: c})
	if res.Status != http.StatusNotFound || res.Code() != "not_found" {
		t.Fatalf("unknown key: %d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodDelete, Path: base + "/" + k.ID, Cookie: c})
	rotated := sessionCookieOr(res, "")
	if res.Status != http.StatusNoContent || rotated == "" || rotated == c {
		t.Fatalf("delete: %d %s (cookie %q)", res.Status, res.Body, rotated)
	}
	if getSession(p, other) != http.StatusUnauthorized {
		t.Fatal("another session survived the removal")
	}
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: base, Cookie: rotated})
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"data":[]`) {
		t.Fatalf("list after removal: %d %s", res.Status, res.Body)
	}
}

func TestAccountSftpHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	authfake.Install(p)
	u := p.CreateUser("http-sftp", false)
	c := p.Login(u)
	res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account/sftp", Cookie: c, Body: map[string]any{"password_login": false}})
	if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" || strings.TrimSpace(string(res.Body)) != `{"password_login":false}` {
		t.Fatalf("switch off: %d %s", res.Status, res.Body)
	}
	var a accountBody
	p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: c}).JSON(t, &a)
	if a.Sftp.PasswordLogin {
		t.Fatal("getAccount still reports password SFTP")
	}
	for _, bad := range []any{map[string]any{}, map[string]any{"password_login": "no"}, map[string]any{"password_login": nil},
		map[string]any{"password_login": true, "other": 1}} {
		res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account/sftp", Cookie: c, Body: bad})
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" {
			t.Errorf("%v: %d %s", bad, res.Status, res.Body)
		}
	}
}

func TestParseSSHKeyBodies(t *testing.T) {
	parse := func(raw string) (authhttp.SSHKeyCreate, error) {
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			t.Fatal(err)
		}
		return authhttp.ParseSSHKeyCreate(jsonbody.Object(obj))
	}
	if in, err := parse(`{"name":"Büro","public_key":"ssh-ed25519 AAAA"}`); err != nil || in.Name != "Büro" || in.PublicKey != "ssh-ed25519 AAAA" {
		t.Fatalf("%+v %v", in, err)
	}
	for _, raw := range []string{`{}`, `{"name":"a"}`, `{"name":"a","public_key":1}`, `{"name":"a\u0000b","public_key":"x"}`, `{"name":"a","public_key":"x","x":1}`} {
		if _, err := parse(raw); err == nil {
			t.Errorf("%s parsed", raw)
		}
	}
	if v, err := authhttp.ParseSftpSettingsUpdate(jsonbody.Object{"password_login": true}); err != nil || !v {
		t.Fatalf("%v %v", v, err)
	}
}
