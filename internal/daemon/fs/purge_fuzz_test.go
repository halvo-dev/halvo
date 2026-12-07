//go:build linux || darwin

package fs

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// FuzzPurgeCursor (SPEC-0005 D64, D71): arbitrary bytes never panic, never
// exceed the size bound and either decode to a cursor that re-encodes to
// the same bytes or are refused with ErrPurgeCursor. Every decoded cursor,
// also re-bound to a fresh parent with arbitrary root identity, flags and
// flat counter, never touches anything outside the purge root.
func FuzzPurgeCursor(f *testing.F) {
	seedEnv := newPurgeEnv(f)
	mkTree(f, seedEnv.root, map[string]string{"a/b": "x", "c": "y"})
	f.Add([]byte{})
	f.Add([]byte("HPC\x01"))
	c := PurgeCursor{}
	for {
		next, done, err := Purge(context.Background(), seedEnv.parent, purgeRootName, c, PurgeBudget{Entries: 1}, PurgeOptions{KeepRoot: true})
		must(f, err)
		b, err := next.MarshalBinary()
		must(f, err)
		f.Add(b)
		c = next
		if done {
			break
		}
	}
	flags := c
	flags.keepRoot, flags.rootRemoved, flags.flatNext = false, true, 1<<63
	b, err := flags.MarshalBinary()
	must(f, err)
	f.Add(b)
	f.Fuzz(func(t *testing.T, data []byte) {
		var c PurgeCursor
		decodeErr := c.UnmarshalBinary(data)
		if decodeErr != nil && !errors.Is(decodeErr, ErrPurgeCursor) {
			t.Fatal("unexpected error", decodeErr)
		}
		if decodeErr == nil {
			if len(data) > PurgeCursorMaxBytes {
				t.Fatal("oversized cursor accepted")
			}
			again, err := c.MarshalBinary()
			must(t, err)
			if string(again) != string(data) {
				t.Fatal("cursor does not round-trip")
			}
		}
		if decodeErr != nil && len(data) < 17 {
			return
		}
		e := newPurgeEnv(t)
		mkTree(t, e.root, map[string]string{"a/b": "x", ".halvo-purge-1/c": "y"})
		must(t, os.Symlink(filepath.Join(e.outside, "target"), filepath.Join(e.root, "link")))
		if decodeErr == nil && !c.IsZero() {
			// As decoded: bound to another parent, so refused without effect.
			before := snapshotTree(t, e.root)
			_, _, err := Purge(context.Background(), e.parent, purgeRootName, c, PurgeBudget{}, PurgeOptions{KeepRoot: c.keepRoot})
			if !errors.Is(err, ErrPurgeCursor) || snapshotTree(t, e.root) != before {
				t.Fatal("foreign cursor accepted", err)
			}
		}
		if decodeErr != nil {
			// Forge an arbitrary state from the bytes: flags, flat counter
			// and a root identity that is real (0x40) or arbitrary.
			c = PurgeCursor{
				bound: true, keepRoot: data[0]&flagKeepRoot != 0, rootBound: data[0]&flagRootBound != 0,
				contentsDone: data[0]&flagContentsDone != 0, rootRemoved: data[0]&flagRootRemoved != 0,
				flatNext: binary.BigEndian.Uint64(data[1:9]), rootIno: binary.BigEndian.Uint64(data[9:17]),
			}
			if c.rootBound {
				c.rootDev = 1
			}
		}
		// Bind to this parent and name, keeping every other field.
		probe, _, err := Purge(context.Background(), e.parent, "absent", PurgeCursor{}, PurgeBudget{}, PurgeOptions{})
		must(t, err)
		c.parentDev, c.parentIno, c.name = probe.parentDev, probe.parentIno, purgeRootName
		if decodeErr != nil && data[0]&0x40 != 0 && c.rootBound {
			var st unix.Stat_t
			must(t, unix.Lstat(e.root, &st))
			c.rootDev, c.rootIno = idBits(st.Dev), idBits(st.Ino)
		}
		if enc, err := c.MarshalBinary(); err != nil || c.UnmarshalBinary(enc) != nil {
			return // an inconsistent state is never accepted from storage
		}
		for range 30 {
			next, done, err := Purge(context.Background(), e.parent, purgeRootName, c, PurgeBudget{Entries: 3}, PurgeOptions{KeepRoot: c.keepRoot})
			if err != nil || done {
				break
			}
			c = next
		}
		e.checkOutside(t)
	})
}
