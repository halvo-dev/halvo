package safehttp

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"
	"time"
)

func TestS3ProxyExactHostSets(t *testing.T) {
	for _, lookup := range []string{"path", "dns", "auto", ""} {
		t.Run(lookup, func(t *testing.T) {
			cfg := ProxyConfig{Endpoint: "https://s3.eu-central-1.amazonaws.com", S3Bucket: "my-bucket", S3BucketLookup: lookup, Resolver: newResolver(), Dialer: newDialer()}
			endpoints, e := ProxyEndpoints(cfg)
			if e != nil {
				t.Fatal(e)
			}
			want := []string{"https://s3.eu-central-1.amazonaws.com:443"}
			if lookup != "path" {
				want = append(want, "https://my-bucket.s3.eu-central-1.amazonaws.com:443")
				slices.Sort(want)
			}
			if !slices.Equal(endpoints, want) {
				t.Fatal(endpoints, want)
			}
			resolver := cfg.Resolver.(*fakeResolver)
			resolver.set("s3.eu-central-1.amazonaws.com", "8.8.8.8")
			resolver.set("my-bucket.s3.eu-central-1.amazonaws.com", "8.8.4.4")
			server, _ := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
			dialer := cfg.Dialer.(*fakeDialer)
			dialer.route("8.8.8.8:443", server.Listener.Addr().String())
			dialer.route("8.8.4.4:443", server.Listener.Addr().String())
			p, e := StartProxy(context.Background(), cfg)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = p.Close() }()
			for _, host := range []string{"s3.eu-central-1.amazonaws.com", "my-bucket.s3.eu-central-1.amazonaws.com"} {
				want := 200
				if lookup == "path" && host != "s3.eu-central-1.amazonaws.com" {
					want = 403
				}
				if got := connectStatus(t, p, host+":443", proxyCredential(p)); got != want {
					t.Fatal(host, got, want)
				}
			}
			for _, host := range []string{"other.s3.eu-central-1.amazonaws.com", "my-bucket.s3.us-west-2.amazonaws.com", "s3.amazonaws.com"} {
				if got := connectStatus(t, p, host+":443", proxyCredential(p)); got != 403 {
					t.Fatal(host, got)
				}
			}
		})
	}
}

func TestAttackS3ProxyBucketAndMetadata(t *testing.T) {
	for _, bucket := range []string{"../other", "*.amazonaws.com", "bucket:443", "bucket..other", "-bad", "bad-", "UPPER", "bucket/other"} {
		if _, e := ProxyEndpoints(ProxyConfig{Endpoint: "https://s3.example.test", S3Bucket: bucket}); e == nil {
			t.Fatal(bucket)
		}
	}
	r := newResolver()
	r.set("s3.example.test", "8.8.8.8")
	r.set("bucket.s3.example.test", "8.8.4.4", "fd00:ec2::254")
	p, e := StartProxy(context.Background(), ProxyConfig{Endpoint: "https://s3.example.test", S3Bucket: "bucket", Resolver: r, AllowPrivateNetwork: true, SavedAddresses: []netip.Addr{netip.MustParseAddr("fd00:ec2::254")}})
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = p.Close() }()
	if got := connectStatus(t, p, "bucket.s3.example.test:443", proxyCredential(p)); got != 403 {
		t.Fatal(got)
	}
	r = newResolver()
	r.set("metadata.example.test", "fd00:ec2::254")
	if p, e := StartProxy(context.Background(), ProxyConfig{Endpoint: "https://metadata.example.test", Resolver: r, AllowPrivateNetwork: true, SavedAddresses: []netip.Addr{netip.MustParseAddr("fd00:ec2::254")}}); e == nil {
		_ = p.Close()
		t.Fatal("IPv6 metadata allowed")
	}
}

type deadlineConn struct {
	net.Conn
	deadline time.Time
}

func (c *deadlineConn) SetDeadline(d time.Time) error { c.deadline = d; return nil }
func TestTunnelIdleDeadlineTracksBothDirections(t *testing.T) {
	a, b := &deadlineConn{}, &deadlineConn{}
	now := time.Unix(1000, 0)
	deadline := now.Add(10 * time.Second)
	tunnel := &idleTunnel{connections: []net.Conn{a, b}, idle: 5 * time.Second, expires: deadline, now: func() time.Time { return now }}
	if e := tunnel.touch(); e != nil || a.deadline != now.Add(5*time.Second) || b.deadline != a.deadline {
		t.Fatal(a.deadline, b.deadline, e)
	}
	now = now.Add(4 * time.Second)
	if e := tunnel.touch(); e != nil || b.deadline != now.Add(5*time.Second) {
		t.Fatal(b.deadline, e)
	}
	now = now.Add(4 * time.Second)
	if e := tunnel.touch(); e != nil || a.deadline != deadline || b.deadline != deadline {
		t.Fatal(a.deadline, b.deadline, e)
	}
	left, right := net.Pipe()
	defer func() { _ = left.Close(); _ = right.Close() }()
	expired := &idleTunnel{connections: []net.Conn{left, right}, idle: time.Second, expires: time.Unix(0, 0), now: time.Now}
	conn := &idleConnection{Conn: left, tunnel: expired}
	if _, e := conn.Read(make([]byte, 1)); e == nil {
		t.Fatal("stalled tunnel did not expire")
	}
}

func TestLocalUpstreamPreservesCompressedResponse(t *testing.T) {
	var encoded bytes.Buffer
	zip := gzip.NewWriter(&encoded)
	if _, e := zip.Write([]byte("response")); e != nil {
		t.Fatal(e)
	}
	if e := zip.Close(); e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "" {
			t.Error("transport added compression negotiation")
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("ETag", `"original"`)
		_, _ = w.Write(encoded.Bytes())
	}))
	defer server.Close()
	resp := localRequest(t, localTransport(t, LocalUpstream{Network: "tcp", Address: server.Listener.Addr().String()}), "http://ignored.invalid")
	defer func() { _ = resp.Body.Close() }()
	data, e := io.ReadAll(resp.Body)
	if e != nil || resp.Uncompressed || !bytes.Equal(data, encoded.Bytes()) || resp.ContentLength != int64(encoded.Len()) || resp.Header.Get("ETag") != `"original"` {
		t.Fatal(resp, e)
	}
}
