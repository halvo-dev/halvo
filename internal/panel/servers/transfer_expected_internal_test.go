package servers

import (
	"encoding/json"
	"testing"
)

// SPEC-0011 D3, D30: the claim's expected_bytes is never 0 for a server
// with data on the first attempt (bytes_total is still 0 there): the last
// measured disk usage, else the disk limit, capped at a finite limit.
func TestTransferExpectedBytes(t *testing.T) {
	sample := func(used *uint64) json.RawMessage {
		b, err := json.Marshal(SampleJSON{DiskUsedBytes: used})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	u := func(v uint64) *uint64 { return &v }
	limited := Limits{DiskMiB: 1024}
	unlimited := Limits{DiskMiB: 2048, UnlimitedDisk: true}
	for _, c := range []struct {
		name     string
		measured int64
		sample   json.RawMessage
		limits   Limits
		want     uint64
	}{
		{"first attempt, measured usage", 0, sample(u(300 << 20)), limited, 300 << 20},
		{"first attempt, no sample: the disk limit", 0, nil, limited, 1024 << 20},
		{"first attempt, sample without disk usage: the disk limit", 0, sample(nil), limited, 1024 << 20},
		{"unreadable sample: the disk limit", 0, json.RawMessage(`{"disk_used_bytes":"x"}`), limited, 1024 << 20},
		{"an empty server", 0, sample(u(0)), limited, 0},
		{"a usage above the limit is capped", 0, sample(u(2 << 30)), limited, 1024 << 20},
		{"retry: the exact size of the earlier attempt", 5 << 20, sample(u(300 << 20)), limited, 5 << 20},
		{"unlimited, measured usage above the stored number", 0, sample(u(4 << 30)), unlimited, 4 << 30},
		{"unlimited, no sample: the stored number", 0, nil, unlimited, 2048 << 20},
	} {
		if got := expectedBytes(c.measured, c.sample, c.limits); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}
