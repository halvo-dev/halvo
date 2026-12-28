package backups

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
)

// HTTPDoer is supplied only by the guarded CONNECT-proxy adapter in production.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// S3Backend implements the S3 REST operations needed by maintenance. It has no
// SDK dependency and never starts rclone/restic or inherits ambient credentials.
type S3Backend struct {
	Open   func(context.Context, Target) (HTTPDoer, func(), error)
	Secret func(Target) (secret.Secret, error)
	Clock  clock.Clock
}

// S3Authority is the actual authority the CONNECT proxy must pin. Virtual-host
// bucket addressing resolves the bucket host, rather than widening the proxy.
func S3Authority(s3Endpoint, bucket string, pathStyle bool) (string, error) {
	cfg, err := s3ProxyConfig(s3Endpoint, bucket, s3Lookup(pathStyle))
	if err != nil {
		return "", err
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return "", err
	}
	if cfg.S3Bucket != "" {
		u.Host = bucket + "." + u.Host
	}
	return u.Scheme + "://" + u.Host, nil
}

type s3Client struct {
	backend *S3Backend
	target  Target
	doer    HTTPDoer
	key     secret.Secret
}

func (b *S3Backend) client(ctx context.Context, t Target) (*s3Client, func(), error) {
	if b == nil || b.Open == nil || b.Secret == nil || b.Clock == nil || t.View.S3 == nil {
		return nil, nil, unavailable()
	}
	key, err := b.Secret(t)
	if err != nil {
		return nil, nil, err
	}
	doer, close, err := b.Open(ctx, t)
	if err != nil {
		return nil, nil, unavailable()
	}
	return &s3Client{backend: b, target: t, doer: doer, key: key}, close, nil
}

func mac(key []byte, value string) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = h.Write([]byte(value))
	return h.Sum(nil)
}
func sha(value []byte) string      { h := sha256.Sum256(value); return hex.EncodeToString(h[:]) }
func awsQuery(v url.Values) string { return strings.ReplaceAll(v.Encode(), "+", "%20") }
func awsPath(path string) string {
	var b strings.Builder
	const hex = "0123456789ABCDEF"
	for _, c := range []byte(path) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.~/", rune(c)) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

func (c *s3Client) request(ctx context.Context, method, key string, query url.Values, body []byte, limits ...int64) ([]byte, int, error) {
	s3 := c.target.View.S3
	authority, err := S3Authority(s3.Endpoint, s3.Bucket, s3.PathStyle)
	if err != nil {
		return nil, 0, err
	}
	u, err := url.Parse(authority)
	if err != nil {
		return nil, 0, unavailable()
	}
	u.Path = "/" + key
	cfg, err := s3ProxyConfig(s3.Endpoint, s3.Bucket, s3Lookup(s3.PathStyle))
	if err != nil {
		return nil, 0, err
	}
	if cfg.S3BucketLookup == "path" {
		u.Path = "/" + s3.Bucket
		if key != "" {
			u.Path += "/" + key
		}
	}
	u.RawPath = awsPath(u.Path)
	u.RawQuery = awsQuery(query)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, 0, unavailable()
	}
	now := c.backend.Clock.Now().UTC()
	date := now.Format("20060102")
	stamp := now.Format("20060102T150405Z")
	payloadHash := sha(body)
	req.Header.Set("X-Amz-Date", stamp)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	canonicalHeaders := "host:" + u.Host + "\nx-amz-content-sha256:" + payloadHash + "\nx-amz-date:" + stamp + "\n"
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"
	canonical := method + "\n" + u.EscapedPath() + "\n" + u.RawQuery + "\n" + canonicalHeaders + "\n" + signedHeaders + "\n" + payloadHash
	region := s3.Region
	if region == "" {
		region = "us-east-1"
	}
	scope := date + "/" + region + "/s3/aws4_request"
	signing := mac(mac(mac(mac([]byte("AWS4"+c.key.Reveal()), date), region), "s3"), "aws4_request")
	signature := hex.EncodeToString(mac(signing, "AWS4-HMAC-SHA256\n"+stamp+"\n"+scope+"\n"+sha([]byte(canonical))))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+s3.AccessKeyId+"/"+scope+", SignedHeaders="+signedHeaders+", Signature="+signature)
	res, err := c.doer.Do(req)
	if err != nil {
		return nil, 0, unavailable()
	}
	defer func() { _ = res.Body.Close() }()
	limit := int64(8 << 20)
	if len(limits) > 0 {
		limit = limits[0]
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, res.StatusCode, unavailable()
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return data, res.StatusCode, unavailable()
	}
	return data, res.StatusCode, nil
}

func parseXML(data []byte, out any) error {
	d := xml.NewDecoder(bytes.NewReader(data))
	depth := 0
	tokens := 0
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return unavailable()
		}
		tokens++
		if tokens > 1000000 {
			return unavailable()
		}
		switch token.(type) {
		case xml.StartElement:
			depth++
			if depth > 32 {
				return unavailable()
			}
		case xml.EndElement:
			depth--
		}
	}
	if err := xml.Unmarshal(data, out); err != nil {
		return unavailable()
	}
	return nil
}

type objectList struct {
	Truncated bool   `xml:"IsTruncated"`
	Next      string `xml:"NextContinuationToken"`
	Objects   []struct {
		Key  string `xml:"Key"`
		Size int64  `xml:"Size"`
	} `xml:"Contents"`
}

func (c *s3Client) objects(ctx context.Context, prefix string, fn func(string, int64) error) error {
	next := ""
	for range 10000 {
		query := url.Values{"list-type": {"2"}, "max-keys": {"1000"}, "prefix": {prefix}}
		if next != "" {
			query.Set("continuation-token", next)
		}
		data, _, err := c.request(ctx, http.MethodGet, "", query, nil)
		if err != nil {
			return err
		}
		var list objectList
		if err := parseXML(data, &list); err != nil {
			return err
		}
		if len(list.Objects) > 1000 {
			return unavailable()
		}
		for _, o := range list.Objects {
			if !strings.HasPrefix(o.Key, prefix) || len(o.Key) > 8192 || o.Size < 0 {
				return unavailable()
			}
			if err := fn(o.Key, o.Size); err != nil {
				return err
			}
		}
		if !list.Truncated {
			return nil
		}
		if list.Next == "" || list.Next == next || len(list.Next) > 8192 {
			return unavailable()
		}
		next = list.Next
	}
	return unavailable()
}

type uploadList struct {
	Truncated  bool   `xml:"IsTruncated"`
	NextKey    string `xml:"NextKeyMarker"`
	NextUpload string `xml:"NextUploadIdMarker"`
	Uploads    []struct {
		Key string    `xml:"Key"`
		ID  string    `xml:"UploadId"`
		At  time.Time `xml:"Initiated"`
	} `xml:"Upload"`
}
type partList struct {
	Truncated bool `xml:"IsTruncated"`
	Next      int  `xml:"NextPartNumberMarker"`
	Parts     []struct {
		Size int64 `xml:"Size"`
	} `xml:"Part"`
}

func (c *s3Client) multipart(ctx context.Context, prefix string, fn func(string, int64) error) error {
	return c.multipartPolicy(ctx, prefix, fn, false)
}

func (c *s3Client) multipartPolicy(ctx context.Context, prefix string, fn func(string, int64) error, abortAll bool) error {
	keyMarker, uploadMarker := "", ""
	for range 10000 {
		query := url.Values{"uploads": {""}, "max-uploads": {"1000"}, "prefix": {prefix}}
		if keyMarker != "" {
			query.Set("key-marker", keyMarker)
			query.Set("upload-id-marker", uploadMarker)
		}
		data, status, err := c.request(ctx, http.MethodGet, "", query, nil)
		if err != nil {
			// Pinned rclone/gofakes3 returns NoSuchUpload before this bucket has ever
			// had a multipart upload. Only that exact bounded XML error means empty;
			// NoSuchBucket and all other failures remain unavailable.
			if status == http.StatusNotFound {
				var failure struct {
					Code string `xml:"Code"`
				}
				if parseXML(data, &failure) == nil && failure.Code == "NoSuchUpload" {
					return nil
				}
			}
			return err
		}
		var list uploadList
		if err := parseXML(data, &list); err != nil {
			return err
		}
		if len(list.Uploads) > 1000 {
			return unavailable()
		}
		for _, u := range list.Uploads {
			if !strings.HasPrefix(u.Key, prefix) || len(u.Key) > 8192 || len(u.ID) > 8192 || u.ID == "" || u.At.IsZero() {
				return unavailable()
			}
			if abortAll || c.backend.Clock.Now().Sub(u.At) > 24*time.Hour {
				_, _, err := c.request(ctx, http.MethodDelete, u.Key, url.Values{"uploadId": {u.ID}}, nil)
				if err != nil {
					return err
				}
				continue
			}
			marker := 0
			for range 10000 {
				q := url.Values{"uploadId": {u.ID}, "max-parts": {"1000"}}
				if marker > 0 {
					q.Set("part-number-marker", strconv.Itoa(marker))
				}
				data, _, err := c.request(ctx, http.MethodGet, u.Key, q, nil)
				if err != nil {
					return err
				}
				var parts partList
				if err := parseXML(data, &parts); err != nil {
					return err
				}
				if len(parts.Parts) > 1000 {
					return unavailable()
				}
				for _, p := range parts.Parts {
					if p.Size < 0 {
						return unavailable()
					}
					if err := fn(u.Key, p.Size); err != nil {
						return err
					}
				}
				if !parts.Truncated {
					marker = -1
					break
				}
				if parts.Next <= marker {
					return unavailable()
				}
				marker = parts.Next
			}
			if marker != -1 {
				return unavailable()
			}
		}
		if !list.Truncated {
			return nil
		}
		if list.NextKey == keyMarker && list.NextUpload == uploadMarker || len(list.NextKey) > 8192 || len(list.NextUpload) > 8192 {
			return unavailable()
		}
		keyMarker, uploadMarker = list.NextKey, list.NextUpload
	}
	return unavailable()
}

func objectPrefix(t Target) string {
	if t.View.S3.Prefix == "" {
		return ""
	}
	return t.View.S3.Prefix + "/"
}

func (b *S3Backend) measure(ctx context.Context, t Target, repo *Repository) (int64, []UnknownPath, error) {
	c, close, err := b.client(ctx, t)
	if err != nil {
		return 0, nil, err
	}
	defer close()
	prefix := objectPrefix(t)
	if repo != nil {
		prefix += repo.ID + "/"
	}
	var used int64
	unknownMap := map[string]int64{}
	count := func(key string, size int64) error {
		if size < 0 || used > math.MaxInt64-size {
			return unavailable()
		}
		used += size
		if repo != nil {
			name := strings.TrimPrefix(key, prefix)
			known := gatewayproxy.StorageLayout(repo.ID, name)
			if !known {
				if len(name) > 4096 || len(unknownMap) >= 100000 {
					return unavailable()
				}
				unknownMap[name] += size
			}
		}
		return nil
	}
	if err := c.objects(ctx, prefix, count); err != nil {
		return 0, nil, err
	}
	if err := c.multipart(ctx, prefix, count); err != nil {
		return 0, nil, err
	}
	unknown := make([]UnknownPath, 0, len(unknownMap))
	for path, size := range unknownMap {
		unknown = append(unknown, UnknownPath{Path: path, Bytes: size})
	}
	return used, unknown, nil
}

// Measure includes all objects and in-progress multipart parts in this prefix.
func (b *S3Backend) Measure(ctx context.Context, t Target, r Repository) (int64, []UnknownPath, error) {
	return b.measure(ctx, t, &r)
}

// MeasureTarget also counts sidecars and operator-created repositories.
func (b *S3Backend) MeasureTarget(ctx context.Context, t Target) (int64, error) {
	n, _, err := b.measure(ctx, t, nil)
	return n, err
}

func s3Sidecar(t Target, r Repository, fingerprint string) (string, error) {
	if t.View.S3 == nil || len(fingerprint) != 32 || strings.Trim(fingerprint, "0123456789abcdef") != "" {
		return "", unavailable()
	}
	return objectPrefix(t) + ".halvo-recovery/" + r.ID + "." + fingerprint + ".json", nil
}

// WriteRecovery atomically publishes one complete, fingerprint-named S3 object.
func (b *S3Backend) WriteRecovery(ctx context.Context, t Target, r Repository, fp string, data []byte) error {
	if len(data) > 4096 {
		return unavailable()
	}
	key, err := s3Sidecar(t, r, fp)
	if err != nil {
		return err
	}
	c, close, err := b.client(ctx, t)
	if err != nil {
		return err
	}
	defer close()
	_, _, err = c.request(ctx, http.MethodPut, key, nil, data)
	return err
}

// ReadRecovery bounds the response before the shared file decoder sees it.
func (b *S3Backend) ReadRecovery(ctx context.Context, t Target, r Repository, fp string) ([]byte, error) {
	key, err := s3Sidecar(t, r, fp)
	if err != nil {
		return nil, err
	}
	c, close, err := b.client(ctx, t)
	if err != nil {
		return nil, err
	}
	defer close()
	data, _, err := c.request(ctx, http.MethodGet, key, nil, nil, 4096)
	if len(data) > 4096 {
		return nil, unavailable()
	}
	return data, err
}

// RemoveRecovery is idempotent and addresses only the old fingerprint's object.
func (b *S3Backend) RemoveRecovery(ctx context.Context, t Target, r Repository, fp string) error {
	key, err := s3Sidecar(t, r, fp)
	if err != nil {
		return err
	}
	c, close, err := b.client(ctx, t)
	if err != nil {
		return err
	}
	defer close()
	_, code, err := c.request(ctx, http.MethodDelete, key, nil, nil)
	if code == http.StatusNotFound {
		return nil
	}
	return err
}

// DeletePath removes only an explicitly reviewed object under this repository.
func (b *S3Backend) DeletePath(ctx context.Context, t Target, r Repository, path string) error {
	if len(path) < 1 || len(path) > 4096 {
		return unavailable()
	}
	c, close, err := b.client(ctx, t)
	if err != nil {
		return err
	}
	defer close()
	_, code, err := c.request(ctx, http.MethodDelete, objectPrefix(t)+r.ID+"/"+path, nil, nil)
	if code == http.StatusNotFound {
		return nil
	}
	return err
}

// SnapshotDigest hashes one snapshot object under this repository.
func (b *S3Backend) SnapshotDigest(ctx context.Context, t Target, r Repository, snapshot string) (string, error) {
	c, close, err := b.client(ctx, t)
	if err != nil {
		return "", err
	}
	defer close()
	data, _, err := c.request(ctx, http.MethodGet, objectPrefix(t)+r.ID+"/"+snapshotPath(snapshot), nil, nil)
	if err != nil {
		return "", err
	}
	return restic.SnapshotDigest(bytes.NewReader(data))
}

func s3Profile(t Target, name string) (string, error) {
	if t.View.S3 == nil {
		return "", unavailable()
	}
	if _, _, ok := recovery.ParseProfileName(name); !ok {
		return "", unavailable()
	}
	return objectPrefix(t) + recovery.ProfileDir + "/" + name, nil
}

// WriteProfile publishes one complete panel profile object with a single PUT
// (SPEC-0006 D118).
func (b *S3Backend) WriteProfile(ctx context.Context, t Target, name string, data []byte) error {
	if len(data) > recovery.MaxProfileFileBytes {
		return unavailable()
	}
	key, err := s3Profile(t, name)
	if err != nil {
		return err
	}
	c, close, err := b.client(ctx, t)
	if err != nil {
		return err
	}
	defer close()
	_, _, err = c.request(ctx, http.MethodPut, key, nil, data)
	return err
}

// RemoveProfile is idempotent and addresses exactly one recorded profile.
func (b *S3Backend) RemoveProfile(ctx context.Context, t Target, name string) error {
	key, err := s3Profile(t, name)
	if err != nil {
		return err
	}
	c, close, err := b.client(ctx, t)
	if err != nil {
		return err
	}
	defer close()
	_, code, err := c.request(ctx, http.MethodDelete, key, nil, nil)
	if code == http.StatusNotFound {
		return nil
	}
	return err
}

// TargetBackend routes storage effects without changing the repository model.
type TargetBackend struct{ S3 *S3Backend }

func (b TargetBackend) Measure(ctx context.Context, t Target, r Repository) (int64, []UnknownPath, error) {
	if t.View.Kind == "gateway_s3" {
		return b.S3.Measure(ctx, t, r)
	}
	return (DiskBackend{}).Measure(ctx, t, r)
}
func (b TargetBackend) MeasureTarget(ctx context.Context, t Target) (int64, error) {
	if t.View.Kind == "gateway_s3" {
		return b.S3.MeasureTarget(ctx, t)
	}
	return (DiskBackend{}).MeasureTarget(ctx, t)
}
func (b TargetBackend) WriteRecovery(ctx context.Context, t Target, r Repository, fp string, data []byte) error {
	if t.View.Kind == "gateway_s3" {
		return b.S3.WriteRecovery(ctx, t, r, fp, data)
	}
	return (DiskBackend{}).WriteRecovery(ctx, t, r, fp, data)
}
func (b TargetBackend) ReadRecovery(ctx context.Context, t Target, r Repository, fp string) ([]byte, error) {
	if t.View.Kind == "gateway_s3" {
		return b.S3.ReadRecovery(ctx, t, r, fp)
	}
	return (DiskBackend{}).ReadRecovery(ctx, t, r, fp)
}
func (b TargetBackend) RemoveRecovery(ctx context.Context, t Target, r Repository, fp string) error {
	if t.View.Kind == "gateway_s3" {
		return b.S3.RemoveRecovery(ctx, t, r, fp)
	}
	return (DiskBackend{}).RemoveRecovery(ctx, t, r, fp)
}
func (b TargetBackend) DeletePath(ctx context.Context, t Target, r Repository, path string) error {
	if t.View.Kind == "gateway_s3" {
		return b.S3.DeletePath(ctx, t, r, path)
	}
	return (DiskBackend{}).DeletePath(ctx, t, r, path)
}
func (b TargetBackend) SnapshotDigest(ctx context.Context, t Target, r Repository, snapshot string) (string, error) {
	if t.View.Kind == "gateway_s3" {
		return b.S3.SnapshotDigest(ctx, t, r, snapshot)
	}
	return (DiskBackend{}).SnapshotDigest(ctx, t, r, snapshot)
}
func (b TargetBackend) WriteProfile(ctx context.Context, t Target, name string, data []byte) error {
	if t.View.Kind == "gateway_s3" {
		return b.S3.WriteProfile(ctx, t, name, data)
	}
	return (DiskBackend{}).WriteProfile(ctx, t, name, data)
}
func (b TargetBackend) RemoveProfile(ctx context.Context, t Target, name string) error {
	if t.View.Kind == "gateway_s3" {
		return b.S3.RemoveProfile(ctx, t, name)
	}
	return (DiskBackend{}).RemoveProfile(ctx, t, name)
}
