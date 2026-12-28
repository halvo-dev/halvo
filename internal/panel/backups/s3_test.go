package backups

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

type s3Doer func(*http.Request) (*http.Response, error)

func (f s3Doer) Do(r *http.Request) (*http.Response, error) { return f(r) }
func s3Response(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestS3UsageIncludesMultipartAndKeepsUnknowns(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	repo := Repository{ID: ids.New(ids.BackupRepository)}
	target := Target{View: openapi.BackupTarget{Kind: openapi.GatewayS3, S3: &openapi.BackupTargetS3{Endpoint: "https://s3.example.test", Bucket: "bucket", Region: "eu-test-1", Prefix: "prefix", PathStyle: true, AccessKeyId: "fixture-id"}}}
	prefix := "prefix/" + repo.ID + "/"
	aborted := false
	deletedUnknown := false
	pages := 0
	doer := s3Doer(func(r *http.Request) (*http.Response, error) {
		if r.Host != "s3.example.test" || r.URL.Path != "/bucket" && !strings.HasPrefix(r.URL.Path, "/bucket/") {
			t.Fatal("wrong signed authority/path")
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=fixture-id/20261124/eu-test-1/s3/aws4_request,") {
			t.Fatal("missing SigV4 scope")
		}
		if strings.Contains(r.Header.Get("Authorization"), "fixture-secret") {
			t.Fatal("plaintext signing secret in header")
		}
		q := r.URL.Query()
		switch {
		case q.Get("list-type") == "2":
			pages++
			if q.Get("continuation-token") == "" {
				return s3Response(fmt.Sprintf(`<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>next +/</NextContinuationToken><Contents><Key>%sconfig</Key><Size>5</Size></Contents></ListBucketResult>`, prefix)), nil
			}
			if !strings.Contains(r.URL.RawQuery, "next%20%2B%2F") {
				t.Fatal("noncanonical query escaping")
			}
			return s3Response(fmt.Sprintf(`<ListBucketResult><Contents><Key>%splanted/data</Key><Size>7</Size></Contents></ListBucketResult>`, prefix)), nil
		case q.Has("uploads"):
			return s3Response(fmt.Sprintf(`<ListMultipartUploadsResult><Upload><Key>%sdata/aa/%s</Key><UploadId>active</UploadId><Initiated>%s</Initiated></Upload><Upload><Key>%splanted/stale</Key><UploadId>stale</UploadId><Initiated>%s</Initiated></Upload></ListMultipartUploadsResult>`, prefix, strings.Repeat("a", 64), now.Format(time.RFC3339), prefix, now.Add(-25*time.Hour).Format(time.RFC3339))), nil
		case q.Get("uploadId") == "active":
			return s3Response(`<ListPartsResult><Part><Size>11</Size></Part><Part><Size>13</Size></Part></ListPartsResult>`), nil
		case r.Method == http.MethodDelete && q.Get("uploadId") == "stale":
			aborted = true
			return s3Response(""), nil
		case r.Method == http.MethodDelete:
			deletedUnknown = true
			return s3Response(""), nil
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
			return nil, nil
		}
	})
	b := &S3Backend{Clock: clock.NewManual(now), Secret: func(Target) (secret.Secret, error) { return secret.New("fixture-secret"), nil }, Open: func(context.Context, Target) (HTTPDoer, func(), error) { return doer, func() {}, nil }}
	used, unknown, err := b.Measure(t.Context(), target, repo)
	if err != nil || used != 36 || pages != 2 || !aborted || deletedUnknown {
		t.Fatalf("measurement used=%d pages=%d aborted=%v unknown-deleted=%v err=%v", used, pages, aborted, deletedUnknown, err)
	}
	if len(unknown) != 1 || unknown[0].Path != "planted/data" || unknown[0].Bytes != 7 {
		t.Fatalf("unknown evidence %+v", unknown)
	}
}

type endlessReadCloser struct{ read int }

func (r *endlessReadCloser) Read(p []byte) (int, error) {
	r.read += len(p)
	clear(p)
	return len(p), nil
}
func (*endlessReadCloser) Close() error { return nil }

func TestS3RecoveryReadBoundsBeforeDecode(t *testing.T) {
	body := &endlessReadCloser{}
	doer := s3Doer(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: body}, nil
	})
	b := &S3Backend{Clock: clock.System{}, Secret: func(Target) (secret.Secret, error) { return secret.New("fixture"), nil }, Open: func(context.Context, Target) (HTTPDoer, func(), error) { return doer, func() {}, nil }}
	target := Target{View: openapi.BackupTarget{S3: &openapi.BackupTargetS3{Endpoint: "https://s3.example.test", Region: "test", Bucket: "bucket", PathStyle: true}}}
	if _, err := b.ReadRecovery(t.Context(), target, Repository{ID: ids.New(ids.BackupRepository)}, strings.Repeat("a", 32)); err == nil {
		t.Fatal("oversized sidecar accepted")
	}
	if body.read != 4097 {
		t.Fatalf("read %d bytes before refusal, wanted 4097", body.read)
	}
}

func TestS3XMLDepthBound(t *testing.T) {
	data := []byte(strings.Repeat("<x>", 33) + strings.Repeat("</x>", 33))
	var out objectList
	if parseXML(data, &out) == nil {
		t.Fatal("nested XML accepted")
	}
}

func TestS3ProxyAutoUsesPathStyleForCustomEndpoints(t *testing.T) {
	for _, tt := range []struct {
		endpoint, lookup string
		want             []string
	}{
		{"https://minio.example.test:9443", "auto", []string{"https://minio.example.test:9443"}},
		{"https://minio.example.test:9443", "dns", []string{"https://bucket.minio.example.test:9443", "https://minio.example.test:9443"}},
		{"https://s3.eu-west-1.amazonaws.com", "auto", []string{"https://bucket.s3.eu-west-1.amazonaws.com:443", "https://s3.eu-west-1.amazonaws.com:443"}},
		{"https://s3.eu-west-1.amazonaws.com", "path", []string{"https://s3.eu-west-1.amazonaws.com:443"}},
	} {
		t.Run(tt.endpoint+"/"+tt.lookup, func(t *testing.T) {
			cfg, err := s3ProxyConfig(tt.endpoint, "bucket", tt.lookup)
			if err != nil {
				t.Fatal(err)
			}
			endpoints, err := safehttp.ProxyEndpoints(cfg)
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(endpoints)
			slices.Sort(tt.want)
			if !slices.Equal(endpoints, tt.want) {
				t.Fatalf("authorities=%v want=%v", endpoints, tt.want)
			}
		})
	}
	// Custom auto succeeds when no bucket subdomain resolves at all.
	resolver := &s3EndpointResolver{allowed: map[string]bool{"minio.example.test": true}}
	service := &Service{runtime: RuntimeOptions{Resolver: resolver}}
	target := Target{View: openapi.BackupTarget{Kind: openapi.GatewayS3, S3: &openapi.BackupTargetS3{Endpoint: "https://minio.example.test:9443", Bucket: "bucket", PathStyle: false}}}
	proxy, err := service.startS3Proxy(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	if proxy.Close() != nil {
		t.Fatal("close")
	}
	if len(resolver.seen) != 1 || resolver.seen[0] != "minio.example.test" {
		t.Fatal("custom auto required wildcard DNS")
	}
	for _, endpoint := range []string{"https://127.0.0.1", "https://10.0.0.2", "https://localhost", "https://[fd00:ec2::254]"} {
		if _, err := s3ProxyConfig(endpoint, "bucket", "path"); err == nil {
			t.Fatal("unsafe literal S3 endpoint accepted")
		}
	}
}

type s3EndpointResolver struct {
	allowed map[string]bool
	seen    []string
}

func (r *s3EndpointResolver) LookupNetIP(_ context.Context, _ string, host string) ([]netip.Addr, error) {
	r.seen = append(r.seen, host)
	if !r.allowed[host] {
		return nil, fmt.Errorf("unconfigured test authority")
	}
	return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
}

// The digest of a snapshot comes from exactly its object, and only from a whole
// body: a short one, a refusal and a missing object are errors, so that nothing
// is taken for damaged because of them.
//
// Task: TASK-0663 AC-01
func TestS3SnapshotDigestNeedsTheWholeObject(t *testing.T) {
	repo, snapshot := Repository{ID: ids.New(ids.BackupRepository)}, strings.Repeat("a", 64)
	want := "/bucket/prefix/" + repo.ID + "/snapshots/" + snapshot
	const content, digest = "content", "ed7002b439e9ac845f22357d822bac1444730fbdb6016d3ec9432297b9ec9f73"
	for _, tc := range []struct {
		name   string
		status int
		length int // announced length of the body
		body   string
		digest string
	}{
		{"whole", http.StatusOK, len(content), content, digest},
		{"short", http.StatusOK, len(content) + 1, content, ""},
		{"forbidden", http.StatusForbidden, len(content), content, ""},
		{"missing", http.StatusNotFound, len(content), content, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A real connection, since the client of net/http finds a short body.
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != want || r.URL.RawQuery != "" {
					t.Errorf("%s %s", r.Method, r.URL)
				}
				rw.Header().Set("Content-Length", strconv.Itoa(tc.length))
				rw.WriteHeader(tc.status)
				_, _ = io.WriteString(rw, tc.body)
			}))
			defer srv.Close()
			doer := s3Doer(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "s3.example.test" {
					t.Errorf("host %s", r.URL.Host)
				}
				r = r.Clone(r.Context())
				r.URL.Scheme, r.URL.Host = "http", srv.Listener.Addr().String()
				return srv.Client().Do(r)
			})
			b := &S3Backend{Clock: clock.System{}, Secret: func(Target) (secret.Secret, error) { return secret.New("fixture"), nil }, Open: func(context.Context, Target) (HTTPDoer, func(), error) { return doer, func() {}, nil }}
			target := Target{View: openapi.BackupTarget{Kind: openapi.GatewayS3, S3: &openapi.BackupTargetS3{Endpoint: "https://s3.example.test", Region: "test", Bucket: "bucket", Prefix: "prefix", PathStyle: true}}}
			got, err := TargetBackend{S3: b}.SnapshotDigest(t.Context(), target, repo, snapshot)
			if got != tc.digest || (err == nil) != (tc.digest != "") {
				t.Fatalf("%q %v", got, err)
			}
		})
	}
}
