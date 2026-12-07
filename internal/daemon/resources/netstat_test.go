package resources

import (
	"strings"
	"testing"
)

const netDev = `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo:  999999     100    0    0    0     0          0         0   999999     100    0    0    0     0       0          0
  eth0:    1500      10    0    0    0     0          0         0     2500      20    0    0    0     0       0          0
  eth1:     500       5    0    0    0     0          0         0      100       1    0    0    0     0       0          0
`

// SPEC-0014 D22, D57: the counters of every interface but lo are summed;
// malformed or oversized files are refused (S-07).
func TestParseNetDev(t *testing.T) {
	c, err := ParseNetDev([]byte(netDev))
	if err != nil || c.RxBytes != 2000 || c.TxBytes != 2600 {
		t.Fatalf("%+v %v", c, err)
	}
	for name, bad := range map[string]string{
		"no header":  "eth0: 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16\n",
		"short":      strings.Join(strings.Split(netDev, "\n")[:2], "\n") + "\n eth0: 1 2 3\n",
		"not number": strings.Join(strings.Split(netDev, "\n")[:2], "\n") + "\n eth0: x 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16\n",
		"no colon":   strings.Join(strings.Split(netDev, "\n")[:2], "\n") + "\n eth0 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16\n",
		"oversized":  strings.Repeat("x", MaxFileBytes+1),
	} {
		if _, err := ParseNetDev([]byte(bad)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	many := strings.Join(strings.Split(netDev, "\n")[:2], "\n") + "\n" + strings.Repeat(" eth9: 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16\n", MaxNetInterfaces+1)
	if _, err := ParseNetDev([]byte(many)); err == nil {
		t.Error("unbounded interfaces accepted")
	}
}

// D57: node CPU usage per core from two /proc/stat readings.
func TestNodeCPU(t *testing.T) {
	a, err := ParseProcStat([]byte("cpu  100 0 100 700 100 0 0 0 0 0\ncpu0 50 0 50 350 50 0 0 0 0 0\ncpu1 50 0 50 350 50 0 0 0 0 0\nintr 1\n"))
	if err != nil || a.CPUs != 2 || a.Total != 1000 || a.Busy != 200 {
		t.Fatalf("%+v %v", a, err)
	}
	b, err := ParseProcStat([]byte("cpu  400 0 400 800 400 0 0 0 0 0\ncpu0 1 0 0 0 0\ncpu1 1 0 0 0 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	// 600 of 1000 jiffies busy on 2 CPUs = 1.2 cores.
	if got := NodeCPUPermille(a, b); got != 1200 {
		t.Fatalf("permille %d", got)
	}
	if NodeCPUPermille(b, a) != 0 || NodeCPUPermille(a, a) != 0 {
		t.Fatal("backwards or equal readings")
	}
	for _, bad := range []string{"", "cpu 1 2\ncpu0 1\n", "cpu x 1 1 1 1\ncpu0 1\n", "cpu 1 1 1 1 1\n", "cpu 1 1 1 1 1\ncpu 1 1 1 1 1\ncpu0 1\n"} {
		if _, err := ParseProcStat([]byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
