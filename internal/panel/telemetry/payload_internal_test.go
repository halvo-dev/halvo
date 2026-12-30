package telemetry

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
)

// A large fleet is cut to the first 200 nodes, and further until the sent
// payload has at most 64 KiB.
//
// Task: TASK-0543 AC-03
func TestFittingBounds(t *testing.T) {
	fleet := func(n int, version string) [][]byte {
		out := make([][]byte, n)
		for i := range out {
			raw, err := canonical(openapi.TelemetryNode{DaemonVersion: fmt.Sprintf("%05d%s", i, version), CpuCount: i})
			if err != nil {
				t.Fatal(err)
			}
			out[i] = raw
		}
		return out
	}
	size := func(p openapi.TelemetryPayloadV1) int {
		p.InstanceId, p.SentAt = "00000000-0000-4000-8000-000000000000", "2006-01-02T15:00:00Z"
		raw, err := canonical(p)
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}
	for _, c := range []struct {
		name string
		all  [][]byte
		full bool // every one of at most 200 fits
	}{
		{"none", nil, true}, {"some", fleet(3, ""), true}, {"many", fleet(MaxNodes+50, ""), true}, {"many with long versions", fleet(MaxNodes, string(bytes.Repeat([]byte("v"), 200))), false},
	} {
		p := openapi.TelemetryPayloadV1{Schema: openapi.TelemetrySchemaV1}
		nodes, err := fitting(p, c.all)
		if err != nil || nodes == nil {
			t.Fatalf("%s: %v %v", c.name, nodes, err)
		}
		p.Nodes = nodes
		if full := len(nodes) == min(len(c.all), MaxNodes); full != c.full || size(p) > MaxPayloadBytes {
			t.Errorf("%s: %d nodes in %d bytes", c.name, len(nodes), size(p))
		}
		for i, n := range nodes {
			if n.CpuCount != i {
				t.Fatalf("%s: node %d is %+v", c.name, i, n)
			}
		}
		if !c.full {
			var next openapi.TelemetryNode
			if err := json.Unmarshal(c.all[len(nodes)], &next); err != nil {
				t.Fatal(err)
			}
			if p.Nodes = append(p.Nodes, next); size(p) <= MaxPayloadBytes {
				t.Errorf("%s: another node fits", c.name)
			}
		}
	}
}

// Task: TASK-0543 AC-03
func TestBuckets(t *testing.T) {
	const gib = 1 << 30
	for n, want := range map[int64]int{-1: 0, 0: 0, 1: 1, gib: 1, gib + 1: 2, 2 * gib: 2, 3 * gib: 4, 5 * gib: 8, 1024 * gib: 1024, 1024*gib + 1: 2048} {
		if got := gibBucket(n); got != want {
			t.Errorf("%d bytes: %d, want %d", n, got, want)
		}
	}
}

// Task: TASK-0543 AC-03
func TestLastOccurrence(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 30, 15, 0, time.FixedZone("", 3600)) // 11:30:15 UTC
	for minute, want := range map[int]time.Time{
		0: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), 11*60 + 30: time.Date(2026, 3, 1, 11, 30, 0, 0, time.UTC),
		11*60 + 31: time.Date(2026, 2, 28, 11, 31, 0, 0, time.UTC), 1439: time.Date(2026, 2, 28, 23, 59, 0, 0, time.UTC),
	} {
		if got := lastOccurrence(now, minute); !got.Equal(want) {
			t.Errorf("minute %d: %s, want %s", minute, got, want)
		}
	}
}

// Task: TASK-0543 AC-03
func TestOSFamily(t *testing.T) {
	path := filepath.Join(t.TempDir(), "os-release")
	for content, want := range map[string]string{
		"NAME=\"Ubuntu\"\nID=ubuntu\nID_LIKE=debian\n": "debian", "ID=debian\n": "debian", "ID_LIKE=\"rhel centos fedora\"\nID=\"rocky\"\n": "rhel",
		"ID=myhost\n": "", "ID='a/b'\n": "", "": "",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := OSFamily(path); got != want {
			t.Errorf("%q: %q, want %q", content, got, want)
		}
	}
	if got := OSFamily(path + ".missing"); got != "" {
		t.Errorf("no file: %q", got)
	}
}

// What a node reports is a version, a known system and a known architecture, or
// nothing: no host name, address or token gets into the payload that way.
//
// Task: TASK-0543 AC-03
func TestNodeTexts(t *testing.T) {
	bad := []string{"", "db1.customer.example", "customer", "192.0.2.77", "10.0.0.1", "2001:db8::7", "1.2.3-db1.customer.example", "1.2.3+customer", "1.2.3-rc1.customer", "1.2.3 customer", "1.2.3\n",
		"halvo_AbCdEfGhIjKlMnOpQrStUvWxYz012345", "eyJhbGciOiJIUzI1NiJ9", "0a1b2c3d4e5f", "12345678901234567890", "12345.1.1", "alice", "linux-db1", "amd64.customer.example"}
	for name, c := range map[string]struct {
		of   func(string) string
		good map[string]string
	}{
		"version": {versionOf, map[string]string{"1.0.0": "1.0.0", "v0.1.0": "v0.1.0", "1.0.0-beta.2": "1.0.0-beta.2", "dev": "dev", "29.1.0": "29.1.0", "20.10.24+dfsg1": "20.10.24+dfsg1", "1.1.5+ds1": "1.1.5+ds1",
			"24.0.7-ce": "24.0.7-ce", "1.0.0-rc93": "1.0.0-rc93", "24.0.7-0ubuntu4": "24.0.7-0ubuntu4", "1.1.12-0ubuntu2~22.04.1": "1.1.12-0ubuntu2~22.04.1", "26.1.3+azure-1": "26.1.3+azure-1"}},
		"contract": {contractOf, map[string]string{"v1.13": "v1.13"}},
		"kernel":   {kernelOf, map[string]string{"6.8.0-51-generic": "6.8", "6.1": "6.1", "5.14.0-427.el9.x86_64": "5.14", "6.12.10+deb13-amd64": "6.12", "6.8.0-db1.customer.example": "6.8"}},
		"system":   {func(s string) string { return oneOf(osFamilies, s) }, map[string]string{"linux": "linux", "debian": "debian"}},
		"arch":     {func(s string) string { return oneOf(architectures, s) }, map[string]string{"amd64": "amd64", "arm64": "arm64"}},
	} {
		for s, want := range c.good {
			if got := c.of(s); got != want {
				t.Errorf("%s %q: %q, want %q", name, s, got, want)
			}
		}
		for _, s := range bad {
			if got := c.of(s); got != "" && (name != "kernel" || got != "1.2") {
				t.Errorf("%s %q: %q, want nothing", name, s, got)
			}
		}
	}
}
