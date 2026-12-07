package docker

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/runtime"
)

const (
	kmsgID    = "0aa04dff1b2034f928e8ed86647e46086de9600eaa75cc469a19f3a9da8cfca7"
	kmsgOther = "1bb04dff1b2034f928e8ed86647e46086de9600eaa75cc469a19f3a9da8cfca7"
)

// oomKillRecord is a kernel 7.0 record (VPS, TASK-0227) for memcg.
func oomKillRecord(usec, memcg, task string) string {
	return "6,1234," + usec + ",-;oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=docker-" + kmsgID +
		".scope,mems_allowed=0,oom_memcg=" + memcg + ",task_memcg=" + memcg + ",task=" + task + ",pid=27503,uid=0\n" +
		" SUBSYSTEM=memory\n"
}

// AC: SPEC-0004 AC-19
func TestParseOOMRecordLayouts(t *testing.T) {
	for name, tc := range map[string]struct {
		rec string
		id  string
		ok  bool
	}{
		"systemd driver":      {oomKillRecord("9911316673", "/system.slice/docker-"+kmsgID+".scope", "halvo-test-serv"), kmsgID, true},
		"systemd, own parent": {oomKillRecord("9911316673", "/halvo.slice/docker-"+kmsgID+".scope", "java"), kmsgID, true},
		"cgroupfs driver":     {oomKillRecord("9911316673", "/docker/"+kmsgID, "java"), kmsgID, true},
		"nested cgroupfs":     {oomKillRecord("9911316673", "/docker/"+kmsgOther+"/docker/"+kmsgID, "java"), kmsgID, true},
		"not a container":     {oomKillRecord("9911316673", "/user.slice/user-1000.slice/session-3.scope", "java"), "", false},
		"short ID":            {oomKillRecord("9911316673", "/system.slice/docker-"+kmsgID[:12]+".scope", "java"), "", false},
		"upper-case ID":       {oomKillRecord("9911316673", "/system.slice/docker-"+strings.ToUpper(kmsgID)+".scope", "java"), "", false},
		"relative path":       {oomKillRecord("9911316673", "docker/"+kmsgID, "java"), "", false},
		"cgroupfs other dir":  {oomKillRecord("9911316673", "/podman/"+kmsgID, "java"), "", false},
		"summary line":        {"3,1235,9911316710,-;Memory cgroup out of memory: Killed process 27503 (halvo-test-serv) total-vm:1524672kB\n", "", false},
		"bad timestamp":       {oomKillRecord("x", "/system.slice/docker-"+kmsgID+".scope", "java"), "", false},
		"no header":           {"oom-kill:task_memcg=/docker/" + kmsgID + "\n", "", false},
		"short header":        {"6,1,2;oom-kill:task_memcg=/docker/" + kmsgID + "\n", "", false},
		"empty":               {"", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			r, ok := parseOOMRecord([]byte(tc.rec))
			if ok != tc.ok || r.container != tc.id {
				t.Fatalf("got %+v %v, want %q %v", r, ok, tc.id, tc.ok)
			}
			if ok && r.at != 9911316673*time.Microsecond {
				t.Fatalf("timestamp %v", r.at)
			}
		})
	}
}

// AC: SPEC-0004 AC-24
// Task: TASK-0348 AC-01
// Task: TASK-0348 AC-02
func TestParseKmsgRejectsHeaderNewline(t *testing.T) {
	for name, header := range map[string]string{
		"fuzz b47e57707ab3189f": ",0,0,\n",
		"after flags":           "6,1,2,-\n",
		"in optional field":     "6,1,2,-,caller=\nT1",
	} {
		t.Run(name, func(t *testing.T) {
			rec := []byte(header + ";oom-kill:task_memcg=/docker/" + strings.Repeat("0", 64))
			if r, ok := parseKmsg(rec); ok {
				t.Fatalf("accepted a newline in the header: %+v", r)
			}
			if r, ok := parseOOMRecord(rec); ok {
				t.Fatalf("found an OOM through a malformed header: %+v", r)
			}
		})
	}
}

// The killed task's name is the tenant's: only the fields before task= count.
func TestParseOOMRecordIgnoresTheTaskName(t *testing.T) {
	victim := "/system.slice/docker-" + kmsgOther + ".scope"
	for _, task := range []string{
		"x,task_memcg=/docker/" + kmsgID,
		"task_memcg=/system.slice/docker-" + kmsgID + ".scope",
		"a\n6,1,2,-;oom-kill:task_memcg=/docker/" + kmsgID,
	} {
		r, ok := parseOOMRecord([]byte(oomKillRecord("1", victim, task)))
		if !ok || r.container != kmsgOther {
			t.Fatalf("task %q: got %+v %v, want the victim %s", task, r, ok, kmsgOther)
		}
	}
	// task_memcg after task= (a record the kernel never writes) is not read.
	rec := "6,1,2,-;oom-kill:constraint=CONSTRAINT_MEMCG,task=x,task_memcg=/docker/" + kmsgID + "\n"
	if r, ok := parseOOMRecord([]byte(rec)); ok {
		t.Fatalf("matched %+v", r)
	}
	if _, ok := parseOOMRecord([]byte(oomKillRecord("1", victim, strings.Repeat("a", kmsgRecordMax)))); ok {
		t.Fatal("an oversized record was parsed")
	}
}

func records(recs ...string) func() ([]byte, bool) {
	return func() ([]byte, bool) {
		if len(recs) == 0 {
			return nil, false
		}
		r := recs[0]
		recs = recs[1:]
		return []byte(r), true
	}
}

func strconvUsec(d time.Duration) string {
	return strconv.FormatInt(int64(d/time.Microsecond), 10)
}

// The kernel's clock runs at its own offset from every userspace clock (0.9
// s from CLOCK_MONOTONIC after 3.4 h on the VPS), so a record is dated by
// its age before the probe record the lookup wrote. A missing record, or a
// missing probe, is unknown, never "not OOM".
// AC: SPEC-0004 AC-19
func TestMatchOOMDatesRecordsByTheProbe(t *testing.T) {
	wrote := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	probeAt := 30*24*time.Hour + 123*time.Millisecond // the kernel's clock, any offset
	const nonce = "0123456789abcdef"
	probe := func(seq int) string {
		return "6," + strconv.Itoa(seq) + "," + strconvUsec(probeAt) + ",-;" + probeMessage + nonce + "\n"
	}
	oom := func(seq int, age time.Duration, memcg string) string {
		return strings.Replace(oomKillRecord(strconvUsec(probeAt-age), memcg, "java"), "6,1234,", "6,"+strconv.Itoa(seq)+",", 1)
	}
	scope := "/system.slice/docker-" + kmsgID + ".scope"
	started := wrote.Add(-time.Minute)
	for name, tc := range map[string]struct {
		next    func() ([]byte, bool)
		started time.Time
		want    oomVerdict
	}{
		"killed after start":       {records(oom(1, 30*time.Second, scope), probe(2)), started, oomFound},
		"killed at start (slack)":  {records(oom(1, time.Minute+500*time.Millisecond, scope), probe(2)), started, oomFound},
		"killed in an earlier run": {records(oom(1, 2*time.Minute, scope), probe(2)), started, oomUnknown},
		"other container":          {records(oom(1, time.Second, "/system.slice/docker-"+kmsgOther+".scope"), probe(2)), started, oomUnknown},
		"no record":                {records("6,1,1,-;eth0: link up\n", probe(2)), started, oomUnknown},
		"no probe":                 {records(oom(1, time.Second, scope)), started, oomUnknown},
		"another lookup's probe":   {records(oom(1, time.Second, scope), "6,2,1,-;"+probeMessage+"fedcba9876543210\n"), started, oomUnknown},
		"record after the probe":   {records(probe(2), oom(3, 0, scope)), started, oomUnknown},
		"later seq, earlier clock": {records(oom(3, time.Second, scope), probe(2)), started, oomUnknown},
		"among other records":      {records("6,1,1,-;eth0: link up\n", oom(2, 2*time.Minute, scope), oom(3, 10*time.Second, scope), probe(4)), started, oomFound},
		"garbage is skipped":       {records("", ";", "6,1,1;", oom(4, 10*time.Second, scope), probe(5)), started, oomFound},
		"day-old, within 200 ppm":  {records(oom(1, 24*time.Hour+15*time.Second, scope), probe(2)), wrote.Add(-24 * time.Hour), oomFound},
		"day-old, before start":    {records(oom(1, 24*time.Hour+time.Minute, scope), probe(2)), wrote.Add(-24 * time.Hour), oomUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			if got := matchOOM(tc.next, kmsgID, nonce, tc.started, wrote); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Docker's flag stays the answer unless the kernel found the record, and
// only a SIGKILL exit of a stopped container is looked up.
// AC: SPEC-0004 AC-19
func TestKilledByKernelOOM(t *testing.T) {
	started := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	var asked []string
	r := &Runtime{kernelOOM: func(id string, s time.Time) oomVerdict {
		asked = append(asked, id)
		if !s.Equal(started) {
			t.Fatalf("started %v", s)
		}
		if id == kmsgID {
			return oomFound
		}
		return oomUnknown
	}}
	for _, tc := range []struct {
		c    runtime.Container
		want bool
	}{
		{runtime.Container{ID: kmsgID, ExitCode: 137, StartedAt: started}, true},
		{runtime.Container{ID: kmsgOther, ExitCode: 137, StartedAt: started}, false},
		{runtime.Container{ID: kmsgID, ExitCode: 1, StartedAt: started}, false},
		{runtime.Container{ID: kmsgID, ExitCode: 137, StartedAt: started, Running: true}, false},
		{runtime.Container{ID: kmsgID, ExitCode: 137}, false},
	} {
		if got := r.killedByKernelOOM(&tc.c); got != tc.want {
			t.Errorf("%+v: got %v, want %v", tc.c, got, tc.want)
		}
	}
	if len(asked) != 2 {
		t.Errorf("kernel log consulted for %v", asked)
	}
	if (&Runtime{}).killedByKernelOOM(&runtime.Container{ID: kmsgID, ExitCode: 137, StartedAt: started}) {
		t.Error("a runtime without a kernel log reader found an OOM")
	}
}

// AC: SPEC-0004 AC-24
func FuzzKernelOOMRecord(f *testing.F) {
	f.Add([]byte(oomKillRecord("9911316673", "/system.slice/docker-"+kmsgID+".scope", "halvo-test-serv")))
	f.Add([]byte(oomKillRecord("1", "/docker/"+kmsgID, "x,task_memcg=/docker/"+kmsgOther)))
	f.Add([]byte("3,1235,9911316710,-;Memory cgroup out of memory: Killed process 27503 (java)\n"))
	f.Add([]byte("6,1,18446744073709551615,-;oom-kill:task_memcg=/docker/" + kmsgID))
	f.Fuzz(func(t *testing.T, rec []byte) {
		r, ok := parseOOMRecord(rec)
		if !ok {
			return
		}
		if !validContainerID(r.container) || r.at < 0 {
			t.Fatalf("accepted %+v", r)
		}
		// The ID comes from the message's first line, before the
		// tenant's task= field.
		line, _, _ := strings.Cut(string(rec), "\n")
		end := len(line)
		for _, k := range []string{",task=", ":task="} {
			if i := strings.Index(line, k); i >= 0 && i < end {
				end = i
			}
		}
		if !strings.Contains(line[:end], "task_memcg=") || !strings.Contains(line[:end], r.container) {
			t.Fatalf("ID %s not from task_memcg in %q", r.container, line)
		}
	})
}
