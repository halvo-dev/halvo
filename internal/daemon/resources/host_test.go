package resources

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestParseTHP(t *testing.T) {
	for in, want := range map[string]THP{"always [madvise] never\n": THPMadvise, "[always] madvise never": THPAlways, "always madvise [never]": THPNever, "always madvise never": THPUnknown, "[a] [b]": THPUnknown, "": THPUnknown} {
		if got := ParseTHP([]byte(in)); got != want {
			t.Errorf("%q = %v, want %v", in, got, want)
		}
	}
}

func topologyFS(cpus map[int][2]int, online string) fstest.MapFS {
	m := fstest.MapFS{"devices/system/cpu/online": {Data: []byte(online + "\n")}}
	for cpu, pc := range cpus {
		d := "devices/system/cpu/cpu" + strconv.Itoa(cpu) + "/topology/"
		m[d+"physical_package_id"] = &fstest.MapFile{Data: []byte(strconv.Itoa(pc[0]) + "\n")}
		m[d+"core_id"] = &fstest.MapFile{Data: []byte(strconv.Itoa(pc[1]) + "\n")}
	}
	return m
}

// § 8: SMT siblings form one core, ordered by (package, core ID).
func TestReadTopology(t *testing.T) {
	smt := topologyFS(map[int][2]int{0: {0, 0}, 1: {0, 1}, 2: {0, 0}, 3: {0, 1}, 4: {1, 0}, 5: {1, 0}}, "0-5")
	cores, err := ReadTopology(smt)
	if err != nil || len(cores) != 3 || !slices.Equal(cores[0].Logical, []uint32{0, 2}) || !slices.Equal(cores[1].Logical, []uint32{1, 3}) || !slices.Equal(cores[2].Logical, []uint32{4, 5}) || cores[2].Index != 2 {
		t.Fatal(cores, err)
	}
	noSMT := topologyFS(map[int][2]int{0: {0, 0}, 1: {0, 1}}, "0-1")
	if cores, err = ReadTopology(noSMT); err != nil || len(cores) != 2 || len(cores[1].Logical) != 1 {
		t.Fatal(cores, err)
	}
	broken := topologyFS(map[int][2]int{0: {0, 0}}, "0-1")
	if _, err = ReadTopology(broken); !errors.Is(err, ErrMalformed) {
		t.Fatal("missing CPU accepted")
	}
}

func TestCPUList(t *testing.T) {
	got, err := ParseCPUList("0-3,8,10-11\n")
	if err != nil || !slices.Equal(got, []uint32{0, 1, 2, 3, 8, 10, 11}) || FormatCPUList(got) != "0-3,8,10-11" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"3-1", "a", "0-", "-1", "4096", "0,,1"} {
		if _, err = ParseCPUList(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if FormatCPUList(nil) != "" || FormatCPUList([]uint32{5, 4, 4}) != "4-5" {
		t.Fatal(FormatCPUList([]uint32{5, 4, 4}))
	}
}

func TestCgroupParsers(t *testing.T) {
	s, err := ParseCPUStat([]byte("usage_usec 100\nuser_usec 60\nsystem_usec 40\nnr_periods 10\nnr_throttled 2\nthrottled_usec 500\nnr_bursts 1\nburst_usec 20\n"))
	if err != nil || s.UsageUsec != 100 || s.NrPeriods != 10 || s.NrThrottled != 2 || s.ThrottledUsec != 500 || s.NrBursts != 1 || s.BurstUsec != 20 {
		t.Fatal(s, err)
	}
	if _, err = ParseCPUStat([]byte("nr_periods 1\n")); err == nil {
		t.Fatal("cpu.stat without usage accepted")
	}
	e, err := ParseMemoryEvents([]byte("low 0\nhigh 0\nmax 3\noom 2\noom_kill 1\noom_group_kill 0\n"))
	if err != nil || e.OOMKill != 1 || e.OOM != 2 {
		t.Fatal(e, err)
	}
	cache, err := ParseMemoryStat([]byte("anon 4096\nfile 8192\nactive_file 2048\ninactive_file 6144\nworkingset_refault_file 0\n"))
	if err != nil || cache != 6144 {
		t.Fatal(cache, err)
	}
	for _, bad := range []string{"", "anon 4096\nactive_file 2048\n", "inactive_file\n", "inactive_file -1\n", "inactive_file 6144\nanon x\n", "inactive_file 1\n" + strings.Repeat("a 1\n", MaxFileBytes/4)} {
		if cache, err = ParseMemoryStat([]byte(bad)); !errors.Is(err, ErrMalformed) || cache != 0 {
			t.Errorf("memory.stat %.40q = %d, %v", bad, cache, err)
		}
	}
	p, err := ParsePSI([]byte("some avg10=1.25 avg60=0.50 avg300=0.10 total=1234\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n"))
	if err != nil || p.Avg10 != 13 || p.Avg60 != 5 {
		t.Fatal(p, err)
	}
	if _, err = ParsePSI([]byte("some avg10=101 avg60=0\n")); err == nil {
		t.Fatal("PSI above 100 accepted")
	}
	m, err := ParseCPUMax([]byte("400000 100000\n"))
	if err != nil || m.Quota != 400000 || m.Period != 100000 {
		t.Fatal(m, err)
	}
	if m, err = ParseCPUMax([]byte("max 100000")); err != nil || m.Quota != -1 {
		t.Fatal(m, err)
	}
	if v, ok, err := ParseUintValue([]byte("400\n")); err != nil || !ok || v != 400 {
		t.Fatal(v, ok, err)
	}
	total, avail, err := ParseMeminfo([]byte("MemTotal:       16384000 kB\nMemFree:  1 kB\nMemAvailable:    8192000 kB\n"))
	if err != nil || total != 16384000<<10 || avail != 8192000<<10 {
		t.Fatal(total, avail, err)
	}
}

// S-12: the cgroup path stays under /sys/fs/cgroup and names the container.
func TestContainerCgroup(t *testing.T) {
	id := strings.Repeat("ab", 32)
	got, err := ContainerCgroup([]byte("0::/system.slice/docker-"+id+".scope\n"), id)
	if err != nil || got != "/sys/fs/cgroup/system.slice/docker-"+id+".scope" {
		t.Fatal(got, err)
	}
	for name, in := range map[string]string{
		"escape":       "0::/../../etc/docker-" + id + ".scope",
		"other id":     "0::/system.slice/docker-" + strings.Repeat("cd", 32) + ".scope",
		"root":         "0::/",
		"v1 only":      "12:cpu:/docker/" + id,
		"relative":     "0::system.slice/docker-" + id,
		"parent named": "0::/docker-" + id + ".scope/../x",
	} {
		if _, err := ContainerCgroup([]byte(in), id); !errors.Is(err, ErrCgroupPath) {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := ContainerCgroup([]byte("0::/x"), "../../x"); err == nil {
		t.Fatal("invalid container ID accepted")
	}
}

// AC-14: the effective userland-proxy per § 5.
// AC: SPEC-0004 AC-14
func TestEffectiveUserlandProxy(t *testing.T) {
	plain := []byte("/usr/bin/dockerd\x00-H\x00fd://\x00")
	for name, c := range map[string]struct {
		cmdline []byte
		json    []byte
		err     error
		want    Userland
	}{
		"absent file":         {plain, nil, os.ErrNotExist, UserlandEnabled},
		"empty object":        {plain, []byte("{}"), nil, UserlandEnabled},
		"true":                {plain, []byte(`{"userland-proxy": true}`), nil, UserlandEnabled},
		"false":               {plain, []byte(`{"userland-proxy": false}`), nil, UserlandDisabled},
		"invalid json":        {plain, []byte(`{"userland-proxy": fal`), nil, UserlandUnknown},
		"duplicate keys":      {plain, []byte(`{"userland-proxy": false, "userland-proxy": true}`), nil, UserlandUnknown},
		"non-bool":            {plain, []byte(`{"userland-proxy": "no"}`), nil, UserlandUnknown},
		"cmdline wins false":  {[]byte("dockerd\x00--userland-proxy=false\x00"), []byte(`{"userland-proxy": true}`), nil, UserlandDisabled},
		"cmdline wins true":   {[]byte("dockerd\x00--userland-proxy=true\x00"), []byte(`{"userland-proxy": false}`), nil, UserlandEnabled},
		"cmdline separate":    {[]byte("dockerd\x00--userland-proxy\x00false\x00"), nil, os.ErrNotExist, UserlandDisabled},
		"no dockerd":          {nil, []byte(`{"userland-proxy": false}`), nil, UserlandUnknown},
		"unreadable file":     {plain, nil, os.ErrPermission, UserlandUnknown},
		"oversized cmdline":   {bytes.Repeat([]byte("a"), MaxCmdline+1), nil, os.ErrNotExist, UserlandUnknown},
		"cmdline weird value": {[]byte("dockerd\x00--userland-proxy=maybe\x00"), nil, os.ErrNotExist, UserlandUnknown},
	} {
		if got := EffectiveUserlandProxy(c.cmdline, c.json, c.err); got != c.want {
			t.Errorf("%s = %v, want %v", name, got, c.want)
		}
	}
}

func TestParseMountinfo(t *testing.T) {
	in := "22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n" +
		"40 22 7:0 / /var/lib/halvo/servers/srv\\040x rw,nosuid,nodev - ext4 /dev/loop0 rw\n" +
		"41 22 8:1 /var/lib/halvo/servers/srv_a /var/lib/halvo/servers/srv_a rw,nosuid,nodev,relatime shared:1 master:2 - xfs /dev/sdb rw,prjquota\n"
	m, err := ParseMountinfo(strings.NewReader(in))
	if err != nil || len(m) != 3 || m[1].MountPoint != "/var/lib/halvo/servers/srv x" || m[1].Source != "/dev/loop0" || m[2].FSType != "xfs" || !HasOption(m[2].Options, "nosuid") || m[2].Super != "rw,prjquota" {
		t.Fatal(m, err)
	}
	if m[1].Major != 7 || m[1].Minor != 0 || m[2].Major != 8 || m[2].Minor != 1 {
		t.Fatal("device number", m)
	}
	if m[0].Root != "/" || m[1].Root != "/" || m[2].Root != "/var/lib/halvo/servers/srv_a" {
		t.Fatal("root field", m)
	}
	if esc, err := ParseMountinfo(strings.NewReader("43 22 7:0 /srv\\040y /mnt/y rw - xfs /dev/loop0 rw\n")); err != nil || esc[0].Root != "/srv y" {
		t.Fatal("escaped root", esc, err)
	}
	if top, ok := Top(m, "/var/lib/halvo/servers/srv_a"); !ok || top.FSType != "xfs" {
		t.Fatal(top)
	}
	for _, bad := range []string{"1 2 3\n", "22 1 8:1 / / rw - ext4\n", "22 1 8:1 / rel rw - ext4 /dev/x rw\n", "22 1 8 / / rw - ext4 /dev/x rw\n", "22 1 x:1 / / rw - ext4 /dev/x rw\n", "22 1 8:99999999999 / / rw - ext4 /dev/x rw\n"} {
		if _, err = ParseMountinfo(strings.NewReader(bad)); !errors.Is(err, ErrMalformed) {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err = ParseMountinfo(strings.NewReader(strings.Repeat("x", MaxMountinfoBytes+1))); !errors.Is(err, ErrMalformed) {
		t.Fatal("oversized mountinfo accepted")
	}
}

// bounded checks that a parser returns within a generous bound.
func bounded(t *testing.T, fn func()) {
	start := time.Now()
	fn()
	if time.Since(start) > 2*time.Second {
		t.Fatal("parser exceeded its time bound")
	}
}

// AC-24 (F): FuzzDaemonJSON — no panic, bounded, unknown on malformed input.
// AC: SPEC-0004 AC-24
func FuzzDaemonJSON(f *testing.F) {
	for _, seed := range []string{"{}", `{"userland-proxy": false}`, `{"a":1,"a":2}`, `{"userland-proxy": [1,2]}`, "[]", "", "{", `{"userns-remap":"default"} x`} {
		f.Add([]byte(seed), []byte("dockerd\x00--userland-proxy=false\x00"))
	}
	f.Fuzz(func(t *testing.T, b, cmdline []byte) {
		bounded(t, func() {
			keys, err := ParseDaemonJSON(b)
			if err == nil && keys == nil {
				t.Fatal("nil map without error")
			}
			got := EffectiveUserlandProxy(cmdline, b, nil)
			if got < UserlandUnknown || got > UserlandDisabled {
				t.Fatal("out-of-range value")
			}
		})
	})
}

// AC-24 (F): FuzzCgroupStat — cpu.stat, memory.events, memory.stat and PSI.
// AC: SPEC-0004 AC-24
func FuzzCgroupStat(f *testing.F) {
	for _, seed := range []string{"usage_usec 1\nnr_periods 2\n", "oom_kill 3\n", "anon 1\ninactive_file 2\n", "some avg10=1.00 avg60=2.00 avg300=0 total=1\n", "usage_usec 18446744073709551615\n", "a b c\n", "max 100000"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		bounded(t, func() {
			_, _ = ParseCPUStat(b)
			_, _ = ParseMemoryEvents(b)
			_, _ = ParseMemoryStat(b)
			if p, err := ParsePSI(b); err == nil && (p.Avg10 > 1000 || p.Avg60 > 1000) {
				t.Fatal("PSI out of range", p)
			}
			_, _ = ParseCPUMax(b)
			_, _, _ = ParseUintValue(b)
			_, _, _ = ParseMeminfo(b)
			_ = ParseTHP(b)
			if p, err := ContainerCgroup(b, strings.Repeat("a", 64)); err == nil && !strings.HasPrefix(p, CgroupRoot+"/") {
				t.Fatal("cgroup path escaped", p)
			}
		})
	})
}

// AC-24 (F): FuzzMountinfo.
// AC: SPEC-0004 AC-24
func FuzzMountinfo(f *testing.F) {
	f.Add([]byte("22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n"))
	f.Add([]byte("40 22 7:0 / /a\\040b rw - ext4 /dev/loop0 rw\n"))
	f.Add([]byte("x"))
	f.Fuzz(func(t *testing.T, b []byte) {
		bounded(t, func() {
			mounts, err := ParseMountinfo(bytes.NewReader(b))
			if err != nil {
				return
			}
			for _, m := range mounts {
				if !strings.HasPrefix(m.MountPoint, "/") {
					t.Fatal("relative mount point", m)
				}
			}
		})
	})
}

// AC-24 (F): FuzzCPUTopology — the CPU list and per-CPU topology files.
// AC: SPEC-0004 AC-24
func FuzzCPUTopology(f *testing.F) {
	f.Add("0-3", "0", "1")
	f.Add("0,2-3", "1", "0")
	f.Add("4095", "x", "")
	f.Fuzz(func(t *testing.T, online, pkg, core string) {
		bounded(t, func() {
			cpus, err := ParseCPUList(online)
			if err == nil && FormatCPUList(cpus) != "" {
				again, err := ParseCPUList(FormatCPUList(cpus))
				if err != nil || !slices.Equal(again, cpus) {
					t.Fatal("format does not round-trip", cpus)
				}
			}
			m := fstest.MapFS{"devices/system/cpu/online": {Data: []byte(online)}}
			for _, c := range cpus {
				if c > 64 {
					break
				}
				d := "devices/system/cpu/cpu" + strconv.FormatUint(uint64(c), 10) + "/topology/"
				m[d+"physical_package_id"] = &fstest.MapFile{Data: []byte(pkg)}
				m[d+"core_id"] = &fstest.MapFile{Data: []byte(core)}
			}
			cores, err := ReadTopology(m)
			if err != nil {
				return
			}
			seen := map[uint32]bool{}
			for i, c := range cores {
				if int(c.Index) != i || len(c.Logical) == 0 || len(c.Logical) > MaxThreads {
					t.Fatal("bad core", c)
				}
				for _, l := range c.Logical {
					if seen[l] {
						t.Fatal("logical CPU in two cores")
					}
					seen[l] = true
				}
			}
		})
	})
}

// GA-02 (TASK-0231): daemon.json shares strictjson's verdicts: a duplicate
// key inside a nested object, a lone surrogate escape, invalid UTF-8 and
// excess nesting are malformed (the setting is then unknown).
func TestParseDaemonJSONStrict(t *testing.T) {
	for _, in := range []string{
		`{"log-opts":{"max-size":"1m","max-size":"2m"}}`,
		`{"a":"\ud800"}`,
		"{\"a\":\"\xff\"}",
		`{"a":` + strings.Repeat("[", MaxDaemonJSONDepth) + strings.Repeat("]", MaxDaemonJSONDepth) + `}`,
	} {
		if _, err := ParseDaemonJSON([]byte(in)); !errors.Is(err, ErrMalformed) {
			t.Errorf("ParseDaemonJSON(%q) = %v, want ErrMalformed", in, err)
		}
		if got := EffectiveUserlandProxy([]byte("dockerd\x00"), []byte(in), nil); got != UserlandUnknown {
			t.Errorf("EffectiveUserlandProxy(%q) = %v, want unknown", in, got)
		}
	}
	keys, err := ParseDaemonJSON([]byte(`{"userland-proxy": false, "log-opts": {"max-size": "1m"}}`))
	if err != nil || string(keys["log-opts"]) != `{"max-size": "1m"}` || string(keys["userland-proxy"]) != "false" {
		t.Fatalf("ParseDaemonJSON = %q, %v", keys, err)
	}
}
