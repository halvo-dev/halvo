package resources

import (
	"strings"
	"testing"
)

// Task: TASK-0561 AC-01
func TestParseIOStat(t *testing.T) {
	for name, c := range map[string]struct {
		file string
		want IOCounters
	}{
		"no io yet":  {"", IOCounters{}},
		"one device": {"8:0 rbytes=4096 wbytes=8192 rios=1 wios=2 dbytes=16 dios=1\n", IOCounters{4096, 8192}},
		"several devices": {"259:0 rbytes=1000 wbytes=20 rios=1 wios=2 dbytes=0 dios=0\n7:3 rbytes=5 wbytes=4000 rios=1 wios=2 dbytes=0 dios=0\n",
			IOCounters{1005, 4020}},
		"idle devices without a line break": {"253:1 253:0 8:0 rbytes=7 wbytes=9 rios=1 wios=1 dbytes=0 dios=0\n", IOCounters{7, 9}},
		"other controllers":                 {"8:0 rbytes=1 wbytes=2 rios=1 wios=1 dbytes=0 dios=0 cost.usage=5 cost.vrate=100.00\n", IOCounters{1, 2}},
	} {
		if got, err := ParseIOStat([]byte(c.file)); err != nil || got != c.want {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, c.want)
		}
	}
	for name, bad := range map[string]string{
		"no number": "8:0 rbytes=x wbytes=1\n",
		"no value":  "8:0 rbytes wbytes=1\n",
		"negative":  "8:0 rbytes=1 wbytes=-1\n",
		"overflow":  "8:0 rbytes=18446744073709551615 wbytes=1\n8:1 rbytes=1 wbytes=1\n",
		"oversized": strings.Repeat("8:0 rbytes=1 wbytes=1\n", MaxFileBytes/20),
	} {
		if got, err := ParseIOStat([]byte(bad)); err == nil {
			t.Errorf("%s accepted: %+v", name, got)
		}
	}
}
