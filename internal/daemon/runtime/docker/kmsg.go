package docker

import (
	"bytes"
	"strconv"
	"strings"
	"time"
)

// Kernel OOM records (SPEC-0004 D19, TASK-0227). Docker's OOMKilled comes
// from containerd's memory.events watch, which misses some OOM kills on
// cgroup v2: the kernel defers a notification that follows another within
// 10 ms and drops it when systemd removes the emptied scope. The kernel's
// "oom-kill:" record in /dev/kmsg names the killed task's memory cgroup:
//
//	6,1234,9911316673,-;oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=docker-<id>.scope,mems_allowed=0,oom_memcg=/system.slice/docker-<id>.scope,task_memcg=/system.slice/docker-<id>.scope,task=<comm>,pid=27503,uid=0
//
// The comm after task= is the tenant's process name, so the parser reads
// only the fields before it and matches only task_memcg. The record's
// timestamp is on the kernel's own clock; the lookup dates it against a
// probe record it writes itself (matchOOM).

// kmsgRecordMax bounds one record (the kernel's own is 1 KiB of text plus
// its dictionary).
const kmsgRecordMax = 8 << 10

// kmsgRecord is the part of a /dev/kmsg record the lookup reads: the
// sequence number, the kernel's timestamp (its own clock since boot, which
// drifts from CLOCK_MONOTONIC and CLOCK_MONOTONIC_RAW: 0.9 s and 1.2 s after
// 3.4 h on the KVM test VPS) and the first line of the message.
type kmsgRecord struct {
	seq uint64
	at  time.Duration
	msg string
}

// parseKmsg parses one record: "pri,seq,ts_usec,flags[,...];message\n"
// followed by continuation lines.
func parseKmsg(rec []byte) (kmsgRecord, bool) {
	if len(rec) == 0 || len(rec) > kmsgRecordMax {
		return kmsgRecord{}, false
	}
	header, rest, found := bytes.Cut(rec, []byte{';'})
	if !found || bytes.ContainsRune(header, '\n') {
		return kmsgRecord{}, false
	}
	fields := strings.Split(string(header), ",")
	if len(fields) < 4 {
		return kmsgRecord{}, false
	}
	seq, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return kmsgRecord{}, false
	}
	usec, err := strconv.ParseUint(fields[2], 10, 63)
	if err != nil || usec > uint64(1<<63-1)/1000 {
		return kmsgRecord{}, false
	}
	msg, _, _ := bytes.Cut(rest, []byte{'\n'})
	return kmsgRecord{seq: seq, at: time.Duration(usec) * time.Microsecond, msg: string(msg)}, true
}

// oomContainer returns the container ID of an "oom-kill:" message's
// task_memcg. Fields after task= (the tenant's process name) are never read.
func oomContainer(msg string) (string, bool) {
	text, found := strings.CutPrefix(msg, "oom-kill:")
	if !found {
		return "", false
	}
	for field := range strings.SplitSeq(text, ",") {
		key, value, found := strings.Cut(field, "=")
		if !found || key == "task" {
			return "", false
		}
		if key == "task_memcg" {
			return memcgContainer(value)
		}
	}
	return "", false
}

// oomRecord is a parsed "oom-kill:" record of a Docker container cgroup.
type oomRecord struct {
	seq       uint64
	at        time.Duration
	container string
}

// parseOOMRecord parses one /dev/kmsg record. ok is false for every record
// that is not a well-formed oom-kill record of a Docker container cgroup.
func parseOOMRecord(rec []byte) (oomRecord, bool) {
	r, ok := parseKmsg(rec)
	if !ok {
		return oomRecord{}, false
	}
	id, ok := oomContainer(r.msg)
	if !ok {
		return oomRecord{}, false
	}
	return oomRecord{seq: r.seq, at: r.at, container: id}, true
}

// memcgContainer returns the container ID of a Docker container cgroup
// path: ".../docker-<id>.scope" (systemd driver) or ".../docker/<id>"
// (cgroupfs driver).
func memcgContainer(path string) (string, bool) {
	if !strings.HasPrefix(path, "/") {
		return "", false
	}
	i := strings.LastIndexByte(path, '/')
	parent, last := path[:i], path[i+1:]
	if id, found := strings.CutPrefix(last, "docker-"); found {
		if id, found = strings.CutSuffix(id, ".scope"); found && validContainerID(id) {
			return id, true
		}
		return "", false
	}
	if (parent == "/docker" || strings.HasSuffix(parent, "/docker")) && validContainerID(last) {
		return last, true
	}
	return "", false
}

// oomVerdict is the result of a kernel-log lookup.
type oomVerdict int

const (
	// oomUnknown: no record found or the log is unreadable. The ring
	// buffer may have wrapped, so it never means "not OOM-killed".
	oomUnknown oomVerdict = iota
	oomFound
)

// probeMessage is the record the lookup writes to read the kernel's clock
// at a known wall-clock time, followed by a random nonce.
const probeMessage = "halvod: kernel clock probe for an OOM lookup "

// clockSlack is the tolerance between the kernel's clock and the wall
// clock over the age of a record: one second plus 200 ppm (neither clock
// is assumed to run at the other's rate).
func clockSlack(age time.Duration) time.Duration {
	return time.Second + age/5000
}

// kmsgCandidatesMax bounds the OOM records of the container kept while
// the scan looks for the probe.
const kmsgCandidatesMax = 1024

// matchOOM scans records for an OOM kill of container id at or after
// started. The probe record with nonce was written at wrote: a record's
// wall-clock time is wrote minus its age on the kernel's clock. Without the
// probe nothing can be dated, so the answer is oomUnknown.
func matchOOM(next func() ([]byte, bool), id, nonce string, started, wrote time.Time) oomVerdict {
	var candidates []oomRecord
	for {
		rec, ok := next()
		if !ok {
			return oomUnknown
		}
		k, ok := parseKmsg(rec)
		if !ok {
			continue
		}
		if k.msg == probeMessage+nonce {
			for _, c := range candidates {
				if c.seq >= k.seq || c.at > k.at {
					continue
				}
				age := k.at - c.at
				if wrote.Add(-age).After(started.Add(-clockSlack(age))) {
					return oomFound
				}
			}
			return oomUnknown
		}
		if container, ok := oomContainer(k.msg); ok && container == id {
			if len(candidates) == kmsgCandidatesMax {
				candidates = candidates[1:]
			}
			candidates = append(candidates, oomRecord{seq: k.seq, at: k.at, container: container})
		}
	}
}
