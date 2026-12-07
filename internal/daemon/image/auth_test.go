package image

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func authJSON(entries map[string]string) []byte {
	auths := map[string]any{}
	for prefix, login := range entries {
		auths[prefix] = map[string]string{"auth": b64(login)}
	}
	b, _ := json.Marshal(map[string]any{"auths": auths})
	return b
}

func mustRef(t *testing.T, s string) Reference {
	t.Helper()
	r, err := Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// AC-04 (D53): the longest prefix wins, on a path boundary.
// AC: SPEC-0014 AC-04
func TestAuthLongestPrefix(t *testing.T) {
	a, err := ParseAuth(authJSON(map[string]string{
		"ghcr.io":              "org-wide:pw1",
		"ghcr.io/acme":         "acme:pw2",
		"ghcr.io/acme/private": "private:pw3",
		"GHCR.IO:443/other/":   "other:pw4",
		"index.docker.io":      "hub:pw5",
		"localhost:5000":       "local:pw6",
	}))
	if err != nil || a.Len() != 6 {
		t.Fatalf("%v %d", err, a.Len())
	}
	for ref, user := range map[string]string{
		"ghcr.io/acme/private/img:1": "private",
		"ghcr.io/acme/private:1":     "private",
		"ghcr.io/acme/public:1":      "acme",
		"ghcr.io/acmecorp/x:1":       "org-wide", // not acme: path boundary
		"ghcr.io/acme/privateer:1":   "acme",
		"ghcr.io/other/x:1":          "other",
		"ghcr.io/x:1":                "org-wide",
		"nginx:1":                    "hub",
		"localhost:5000/a:1":         "local",
		"quay.io/acme/x:1":           "",
		"ghcr.io.evil.example/a:1":   "",
	} {
		c, ok := a.Lookup(mustRef(t, ref))
		if ok != (user != "") || c.Username != user {
			t.Errorf("%s: got %q %v, want %q", ref, c.Username, ok, user)
		}
	}
	if c, ok := a.Lookup(mustRef(t, "ghcr.io/acme/private/img:1")); !ok || c.Password.Reveal() != "pw3" {
		t.Fatal("password")
	}
	if c, ok := (*Auth)(nil).Lookup(mustRef(t, "nginx:1")); ok || c.Username != "" {
		t.Fatal("nil Auth has no credential")
	}
}

// Review L2: Docker Hub prefixes say whether they mean the official image
// (docker.io/library/<name>) or an organization (docker.io/<org>/).
func TestAuthDockerHubPrefixes(t *testing.T) {
	a, err := ParseAuth(authJSON(map[string]string{"docker.io/library/nginx": "official:pw", "docker.io/acme/": "org:pw"}))
	if err != nil {
		t.Fatal(err)
	}
	for ref, user := range map[string]string{"nginx:1": "official", "docker.io/library/nginx:1": "official", "acme/app:1": "org", "docker.io/acme/x/y:1": "org", "redis:1": ""} {
		if c, ok := a.Lookup(mustRef(t, ref)); ok != (user != "") || c.Username != user {
			t.Errorf("%s: %q %v", ref, c.Username, ok)
		}
	}
	_, err = ParseAuth(authJSON(map[string]string{"docker.io/nginx": "u:p"}))
	if err == nil || !strings.Contains(err.Error(), "docker.io/library/nginx") || !strings.Contains(err.Error(), "docker.io/nginx/") {
		t.Fatalf("%v", err)
	}
}

func TestParseAuthRefuses(t *testing.T) {
	var many strings.Builder
	many.WriteString(`{"auths":{`)
	for i := range MaxAuthEntries + 1 {
		if i > 0 {
			many.WriteString(",")
		}
		fmt.Fprintf(&many, `"r%d.example":{"auth":%q}`, i, b64("u:p"))
	}
	many.WriteString(`}}`)
	ok := b64("user:hunter2")
	for name, data := range map[string]string{ //nolint:gosec // test fixtures, not credentials
		"oversize":          `{"auths":{}}` + strings.Repeat(" ", MaxAuthBytes),
		"too many":          many.String(),
		"not json":          `auths`,
		"array":             `[]`,
		"missing auths":     `{}`,
		"unknown top":       `{"auths":{},"credsStore":"desktop"}`,
		"twice auths":       `{"auths":{},"auths":{}}`,
		"unknown entry key": `{"auths":{"ghcr.io":{"auth":"` + ok + `","username":"u"}}}`,
		"password field":    `{"auths":{"ghcr.io":{"password":"hunter2"}}}`,
		"auth not string":   `{"auths":{"ghcr.io":{"auth":1}}}`,
		"entry not object":  `{"auths":{"ghcr.io":"` + ok + `"}}`,
		"duplicate":         `{"auths":{"ghcr.io":{"auth":"` + ok + `"},"GHCR.io/":{"auth":"` + ok + `"}}}`,
		"scheme":            `{"auths":{"https://index.docker.io/v1/":{"auth":"` + ok + `"}}}`,
		"bad host":          `{"auths":{"ghcr io":{"auth":"` + ok + `"}}}`,
		"bad path":          `{"auths":{"ghcr.io/Acme":{"auth":"` + ok + `"}}}`,
		"empty prefix":      `{"auths":{"":{"auth":"` + ok + `"}}}`,
		"not base64":        `{"auths":{"ghcr.io":{"auth":"hunter2!"}}}`,
		"no colon":          `{"auths":{"ghcr.io":{"auth":"` + b64("hunter2") + `"}}}`,
		"empty user":        `{"auths":{"ghcr.io":{"auth":"` + b64(":hunter2") + `"}}}`,
		"empty password":    `{"auths":{"ghcr.io":{"auth":"` + b64("user:") + `"}}}`,
		"control":           `{"auths":{"ghcr.io":{"auth":"` + b64("user:hun\nter2") + `"}}}`,
		"empty entry":       `{"auths":{"ghcr.io":{}}}`,
		"trailing":          `{"auths":{}} {}`,
		"truncated":         `{"auths":{"ghcr.io":{"auth":"` + ok,
		"upper-case AUTH":   `{"auths":{"ghcr.io":{"AUTH":"` + ok + `"}}}`,
		"title-case Auth":   `{"auths":{"ghcr.io":{"Auth":"` + ok + `"}}}`,
		"duplicate auth":    `{"auths":{"ghcr.io":{"auth":"` + ok + `","auth":"` + b64("other:pw") + `"}}}`,
		"upper-case auths":  `{"AUTHS":{}}`,
		"hub single name":   `{"auths":{"docker.io/nginx":{"auth":"` + ok + `"}}}`,
		"hub alias single":  `{"auths":{"index.docker.io/nginx":{"auth":"` + ok + `"}}}`,
	} {
		_, err := ParseAuth([]byte(data))
		if !errors.Is(err, ErrAuthFile) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && (strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), ok)) {
			t.Errorf("%s: error shows the credential: %v", name, err)
		}
	}
	if a, err := ParseAuth([]byte(`{"auths":{}}`)); err != nil || a.Len() != 0 {
		t.Fatal(err)
	}
}

// AC-04, S-13: a credential never renders its password, through fmt,
// slog (text and JSON) or encoding/json.
// AC: SPEC-0014 AC-04
func TestCredentialNeverLogged(t *testing.T) {
	a, err := ParseAuth(authJSON(map[string]string{"ghcr.io/acme": "acme:hunter2"}))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := a.Lookup(mustRef(t, "ghcr.io/acme/x:1"))
	var buf bytes.Buffer
	for _, h := range []slog.Handler{slog.NewTextHandler(&buf, nil), slog.NewJSONHandler(&buf, nil)} {
		slog.New(h).Info("pull", "login", c, "ptr", &c, "auth", a)
	}
	j, _ := json.Marshal(c)
	buf.Write(j)
	fmt.Fprintf(&buf, "%v %+v %#v %s %v %+v", c, c, c, c, a, a)
	if strings.Contains(buf.String(), "hunter2") || strings.Contains(buf.String(), b64("acme:hunter2")) {
		t.Fatalf("password rendered: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "acme") {
		t.Fatalf("prefix and user should render: %s", buf.String())
	}
}

func TestLoadAuth(t *testing.T) {
	d := filepath.Join(t.TempDir(), "credentials")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, "registry-auth")
	if err := os.WriteFile(p, authJSON(map[string]string{"ghcr.io": "u:p"}), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{p, "credential:registry-auth"} {
		if a, err := LoadAuth(ref, d); err != nil || a.Len() != 1 {
			t.Fatalf("%s: %v", ref, err)
		}
	}
	if err := os.Chmod(p, 0o644); err != nil { //nolint:gosec // the unsafe mode under test
		t.Fatal(err)
	}
	if _, err := LoadAuth(p, ""); err == nil || !strings.Contains(err.Error(), "readable by others") {
		t.Fatalf("world-readable auth file: %v", err)
	}
}

// privateRegistry serves eggs/yolk only with a login: through the token
// flow (Basic at the realm) or, with basic, a Basic challenge directly.
type privateRegistry struct {
	*fakeRegistry
	basic bool
	mu    sync.Mutex
	seen  []string // Authorization headers
}

func newPrivateRegistry(t *testing.T, basic bool) *privateRegistry {
	p := &privateRegistry{fakeRegistry: &fakeRegistry{manifests: map[string][]byte{}, tags: map[string]string{}}, basic: basic}
	login := "Basic " + b64("acme:hunter2")
	p.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Header.Get("Authorization"))
		p.mu.Unlock()
		if r.URL.Path == "/token" {
			if r.Header.Get("Authorization") != login {
				w.WriteHeader(401)
				return
			}
			_, _ = w.Write([]byte(`{"token":"private"}`))
			return
		}
		want, challenge := "Bearer private", `Bearer realm="https://`+r.Host+`/token",service="fake"`
		if p.basic {
			want, challenge = login, `Basic realm="fake"`
		}
		if r.Header.Get("Authorization") != want {
			w.Header().Set("WWW-Authenticate", challenge)
			w.WriteHeader(401)
			return
		}
		p.fakeRegistry.mu.Lock()
		defer p.fakeRegistry.mu.Unlock()
		ref := strings.TrimPrefix(r.URL.Path, "/v2/eggs/yolk/manifests/")
		if d, ok := p.tags[ref]; ok {
			ref = d
		}
		b, ok := p.manifests[ref]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", mediaOCIManifest)
		_, _ = w.Write(b)
	}))
	t.Cleanup(p.server.Close)
	return p
}

// AC-04 (D18, D53): a private registry is checked and pulled with the
// node's login of the longest prefix; without one the check fails, and
// local-only images never use it.
// AC: SPEC-0014 AC-04
func TestPrivateRegistry(t *testing.T) {
	for _, basic := range []bool{false, true} {
		t.Run(fmt.Sprintf("basic=%v", basic), func(t *testing.T) {
			f := newPrivateRegistry(t, basic)
			d := f.put("v1", manifestJSON(1, 1))
			auth, err := ParseAuth(authJSON(map[string]string{f.host(): "wrong:x", f.host() + "/eggs": "acme:hunter2"}))
			if err != nil {
				t.Fatal(err)
			}
			reg := f.registry()
			if _, err = reg.Check(context.Background(), f.ref(t, "v1"), DefaultMaxCompressed); !errors.Is(err, ErrPullFailed) {
				t.Fatalf("anonymous: %v", err)
			}
			reg.Auth = auth
			if c, err := reg.Check(context.Background(), f.ref(t, "v1"), DefaultMaxCompressed); err != nil || c.Digest != d {
				t.Fatalf("with login: %+v %v", c, err)
			}

			e := &fakeEngine{present: map[string]bool{}}
			set, err := NewSet([]string{"halvo/test-server:m1"}, []string{f.host() + "/eggs/"})
			if err != nil {
				t.Fatal(err)
			}
			p := &Puller{Set: set, Engine: e, Registry: reg, Disk: &fakeDisk{holds: map[string]uint64{}, max: 1 << 40}}
			if _, _, err = p.Ensure(context.Background(), "k", f.host()+"/eggs/yolk:v1"); err != nil {
				t.Fatal(err)
			}
			if len(e.logins) != 1 || e.logins[0] == nil || e.logins[0].Username != "acme" || e.logins[0].Password.Reveal() != "hunter2" {
				t.Fatalf("engine login %+v", e.logins)
			}
			if _, _, err = p.Ensure(context.Background(), "k", "halvo/test-server:m1"); !errors.Is(err, ErrUnavailable) || len(e.logins) != 1 {
				t.Fatalf("local-only: %v, %d pulls", err, len(e.logins))
			}
		})
	}
}

// An anonymous public pull passes no login to the engine.
func TestPullWithoutLogin(t *testing.T) {
	f := newFakeRegistry(t)
	f.put("v1", manifestJSON(1, 1))
	e := &fakeEngine{present: map[string]bool{}}
	p := puller(t, f, e, &fakeDisk{holds: map[string]uint64{}, max: 1 << 40})
	reg := f.registry()
	reg.Auth, _ = ParseAuth(authJSON(map[string]string{"quay.io": "u:p"}))
	p.Registry = reg
	if _, _, err := p.Ensure(context.Background(), "k", f.host()+"/eggs/yolk:v1"); err != nil || len(e.logins) != 1 || e.logins[0] != nil {
		t.Fatalf("%v %v", err, e.logins)
	}
}
