package image

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	goruntime "runtime"
	"strings"
)

// Manifest limits (§ Limits, D33).
const (
	MaxManifestBytes = 1 << 20
	MaxLayers        = 128
	// DefaultMaxCompressed is --image-max-compressed.
	DefaultMaxCompressed = 4 << 30
)

// Code is a catalog error of contracts/errors.yaml.
type Code string

func (c Code) Error() string { return string(c) }

// Code reports the catalog code (runtime.Code reads it).
func (c Code) Code() string { return string(c) }

const (
	ErrNotAllowed  Code = "image_not_allowed"
	ErrTooLarge    Code = "image_too_large"
	ErrPullFailed  Code = "image_pull_failed"
	ErrUnavailable Code = "image_unavailable"
	ErrPullTimeout Code = "image_pull_timeout"
)

const (
	mediaOCIIndex     = "application/vnd.oci.image.index.v1+json"
	mediaOCIManifest  = "application/vnd.oci.image.manifest.v1+json"
	mediaDockerList   = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaDockerSchema = "application/vnd.docker.distribution.manifest.v2+json"
)

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	Platform  *struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
		Variant      string `json:"variant"`
	} `json:"platform"`
}

type document struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Config        *descriptor  `json:"config"`
	Layers        []descriptor `json:"layers"`
	Manifests     []descriptor `json:"manifests"`
}

// Checked is the platform manifest that passed the size check.
type Checked struct {
	Digest     string // the platform manifest digest the daemon pulls by
	Compressed int64  // declared config + layer bytes
	Layers     int
}

// Platform selects the platform manifest of an index.
type Platform struct{ OS, Architecture, Variant string }

// HostPlatform is linux on the daemon's architecture.
func HostPlatform() Platform { return Platform{OS: "linux", Architecture: goruntime.GOARCH} }

// decodeManifest parses one manifest body (≤ 1 MiB) and returns either an
// index (manifests) or an image manifest (config and layers).
func decodeManifest(body []byte) (*document, error) {
	if len(body) > MaxManifestBytes {
		return nil, ErrTooLarge
	}
	var d document
	dec := json.NewDecoder(strings.NewReader(string(body)))
	if err := dec.Decode(&d); err != nil {
		return nil, ErrPullFailed
	}
	if dec.More() {
		return nil, ErrPullFailed
	}
	if d.SchemaVersion != 2 {
		return nil, ErrPullFailed
	}
	if len(d.Manifests) > 0 && (d.Config != nil || len(d.Layers) > 0) {
		return nil, ErrPullFailed
	}
	if len(d.Manifests) > 1024 {
		return nil, ErrPullFailed
	}
	return &d, nil
}

// Size checks an image manifest: ≤ MaxLayers layers, config + layers ≤
// maxCompressed, no negative or overflowing size (D33).
func Size(d *document, maxCompressed int64) (int64, int, error) {
	if d.Config == nil || !digestPattern.MatchString(d.Config.Digest) || d.Config.Size < 0 {
		return 0, 0, ErrPullFailed
	}
	if len(d.Layers) > MaxLayers {
		return 0, 0, ErrTooLarge
	}
	total := d.Config.Size
	for _, l := range d.Layers {
		if l.Size < 0 || !digestPattern.MatchString(l.Digest) {
			return 0, 0, ErrPullFailed
		}
		if total > math.MaxInt64-l.Size {
			return 0, 0, ErrTooLarge
		}
		total += l.Size
	}
	if total > maxCompressed {
		return 0, 0, ErrTooLarge
	}
	return total, len(d.Layers), nil
}

func selectPlatform(d *document, p Platform) (descriptor, error) {
	for _, m := range d.Manifests {
		if m.Platform == nil || m.Platform.OS != p.OS || m.Platform.Architecture != p.Architecture {
			continue
		}
		if p.Variant != "" && m.Platform.Variant != p.Variant {
			continue
		}
		if !digestPattern.MatchString(m.Digest) || m.Size < 0 || m.Size > MaxManifestBytes {
			return descriptor{}, ErrPullFailed
		}
		return m, nil
	}
	return descriptor{}, ErrPullFailed
}

// Doer sends HTTP requests; production uses safehttp.NewPublic().Unary().
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Registry fetches manifests through the registry API, anonymously or with
// the node's credential of the longest matching prefix (SPEC-0014 D18, D53).
type Registry struct {
	Client Doer
	// Scheme is "https"; tests against a local registry set "http".
	Scheme   string
	Platform Platform
	// Auth holds the node's registry credentials; nil pulls anonymously.
	Auth *Auth
}

// endpoint maps docker.io to its registry API host.
func endpoint(registry string) string {
	if registry == "docker.io" {
		return "registry-1.docker.io"
	}
	return registry
}

var bearerParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

// Check fetches the manifest of ref, selects the host platform, and checks
// the declared compressed size and layer count against maxCompressed.
func (r Registry) Check(ctx context.Context, ref Reference, maxCompressed int64) (Checked, error) {
	tag := ref.Digest
	if tag == "" {
		tag = ref.Tag
	}
	token := ""
	cred, hasCred := r.Auth.Lookup(ref)
	var login *Credential
	if hasCred {
		login = &cred
	}
	body, media, err := r.get(ctx, ref, tag, login, &token)
	if err != nil {
		return Checked{}, err
	}
	digest := "sha256:" + sum(body)
	if ref.Digest != "" && digest != ref.Digest {
		return Checked{}, ErrPullFailed
	}
	d, err := decodeManifest(body)
	if err != nil {
		return Checked{}, err
	}
	if len(d.Manifests) > 0 || media == mediaOCIIndex || media == mediaDockerList {
		m, err := selectPlatform(d, r.Platform)
		if err != nil {
			return Checked{}, err
		}
		body, _, err = r.get(ctx, ref, m.Digest, login, &token)
		if err != nil {
			return Checked{}, err
		}
		if "sha256:"+sum(body) != m.Digest {
			return Checked{}, ErrPullFailed
		}
		digest = m.Digest
		if d, err = decodeManifest(body); err != nil {
			return Checked{}, err
		}
		if len(d.Manifests) > 0 {
			return Checked{}, ErrPullFailed // nested index
		}
	}
	total, layers, err := Size(d, maxCompressed)
	if err != nil {
		return Checked{}, err
	}
	return Checked{Digest: digest, Compressed: total, Layers: layers}, nil
}

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// get fetches one manifest. token is the Authorization header value of
// this check ("Bearer …" or, for a Basic challenge with a login, "Basic …").
func (r Registry) get(ctx context.Context, ref Reference, reference string, login *Credential, token *string) ([]byte, string, error) {
	scheme := r.Scheme
	if scheme == "" {
		scheme = "https"
	}
	u := url.URL{Scheme: scheme, Host: endpoint(ref.Registry), Path: "/v2/" + ref.Repository + "/manifests/" + reference}
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, "", ErrPullFailed
		}
		req.Header.Set("Accept", strings.Join([]string{mediaOCIIndex, mediaOCIManifest, mediaDockerList, mediaDockerSchema}, ", "))
		if *token != "" {
			req.Header.Set("Authorization", *token)
		}
		res, err := r.Client.Do(req)
		if err != nil {
			return nil, "", fetchError(ctx, err)
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, MaxManifestBytes+1))
		_ = res.Body.Close()
		if err != nil {
			return nil, "", fetchError(ctx, err)
		}
		switch {
		case res.StatusCode == http.StatusOK:
			if len(body) > MaxManifestBytes {
				return nil, "", ErrTooLarge
			}
			media, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
			return body, strings.TrimSpace(media), nil
		case res.StatusCode == http.StatusUnauthorized && attempt == 0 && *token == "":
			t, err := r.authorize(ctx, res.Header.Get("WWW-Authenticate"), ref, login)
			if err != nil {
				return nil, "", err
			}
			*token = t
		default:
			return nil, "", ErrPullFailed
		}
	}
	return nil, "", ErrPullFailed
}

func fetchError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ErrPullTimeout
	}
	_ = err // transport details stay out of the catalog code
	return ErrPullFailed
}

// authorize answers a 401 challenge: a Basic challenge with the login, a
// Bearer challenge through the token flow. It returns the Authorization
// header value.
func (r Registry) authorize(ctx context.Context, challenge string, ref Reference, login *Credential) (string, error) {
	scheme, _, _ := strings.Cut(challenge, " ")
	if strings.EqualFold(scheme, "Basic") && login != nil {
		return "Basic " + basicAuth(*login), nil
	}
	t, err := r.bearerToken(ctx, challenge, ref, login)
	if err != nil {
		return "", err
	}
	return "Bearer " + t, nil
}

func basicAuth(c Credential) string {
	return base64.StdEncoding.EncodeToString([]byte(c.Username + ":" + c.Password.Reveal()))
}

// bearerToken follows the registry token flow, with the login as Basic
// credentials when the node has one for ref (D53), anonymously otherwise.
// The realm must be https (D33), so a login never travels in cleartext.
func (r Registry) bearerToken(ctx context.Context, challenge string, ref Reference, login *Credential) (string, error) {
	scheme, params, ok := strings.Cut(challenge, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", ErrPullFailed
	}
	values := map[string]string{}
	for _, m := range bearerParam.FindAllStringSubmatch(params, 8) {
		values[strings.ToLower(m[1])] = m[2]
	}
	realm, err := url.Parse(values["realm"])
	if err != nil || realm.Scheme != "https" || realm.Host == "" || realm.User != nil {
		return "", ErrPullFailed
	}
	q := realm.Query()
	if values["service"] != "" {
		q.Set("service", values["service"])
	}
	q.Set("scope", "repository:"+ref.Repository+":pull")
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", ErrPullFailed
	}
	if login != nil {
		req.SetBasicAuth(login.Username, login.Password.Reveal())
	}
	res, err := r.Client.Do(req)
	if err != nil {
		return "", fetchError(ctx, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", ErrPullFailed
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&t); err != nil {
		return "", ErrPullFailed
	}
	token := t.Token
	if token == "" {
		token = t.AccessToken
	}
	if token == "" || len(token) > 16<<10 || strings.ContainsAny(token, "\r\n ") {
		return "", ErrPullFailed
	}
	return token, nil
}
