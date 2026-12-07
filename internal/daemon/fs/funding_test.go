//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"
	"testing"
)

// materializingFree makes dir's statfs free space base minus the bytes
// written below dir, as a real filesystem reports while a copy streams.
func materializingFree(t *testing.T, l *Ledger, dir string, base int64) {
	t.Helper()
	acct := l.account(deviceOf(t, dir))
	acct.Lock()
	acct.space = func(int) (int64, int64, error) {
		var used int64
		_ = filepath.WalkDir(dir, func(_ string, d iofs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if i, e := d.Info(); e == nil {
					used += i.Size()
				}
			}
			return nil
		})
		return base - used, fakeBlock, nil
	}
	acct.Unlock()
}

// Final review X4 (TASK-0032 audit follow-up F06): a measured-mode copy of
// one large file admitted near the reserve (free = reserve + source +
// 1 MiB) needs its content windows funded by the copy reservation: unfunded
// they are admitted on top of it and the copy fails before the file is
// published; funded the reservation shrinks while the file streams and the
// copy completes.
func TestFundedCopyNearReserve(t *testing.T) {
	ctx := context.Background()
	const reserve = 1 << 20
	const size = 64 << 20
	l := NewLedger()
	src, srcDir := fixture(t, Config{Ledger: l})
	must(t, os.WriteFile(filepath.Join(srcDir, "world.mca"), make([]byte, size), 0o600))
	for _, funded := range []bool{false, true} {
		dst, dstDir := copyFixture(t, Config{Ledger: l, HostAccount: true, QuotaBytes: 1 << 40, HostReserveBytes: reserve})
		materializingFree(t, l, dstDir, reserve+size+1<<20)
		funding, err := l.Reserve(ctx, dstDir, reserve, size)
		must(t, err)
		opts := CopyOptions{}
		if funded {
			opts.Funding = funding
		}
		_, err = CopyTree(ctx, src, dst, opts)
		switch {
		case !funded && !errors.Is(err, ErrNoSpace):
			t.Fatal("fixture: the unfunded copy did not hit the double count", err)
		case funded && err != nil:
			t.Fatal("the funded copy failed near the reserve", err)
		case funded && funding.Bytes() != 0:
			t.Fatal("the reservation did not shrink while the file streamed", funding.Bytes())
		}
		funding.Release()
		acct := l.account(deviceOf(t, dstDir))
		acct.Lock()
		leaked := acct.reserved
		acct.Unlock()
		if leaked != 0 {
			t.Fatal("reservations left on the account", leaked, funded)
		}
	}
}

// X4: a funded copy that fails in the middle of a large file (the funding
// covers half of it and the host has no room for the rest) leaves the
// accounting consistent: the windows drawn from the reservation are gone
// from it, nothing else stays reserved, and no partial file is published.
func TestFundedCopyFailsMidFile(t *testing.T) {
	ctx := context.Background()
	const reserve = 1 << 20
	const size = 64 << 20
	l := NewLedger()
	src, srcDir := fixture(t, Config{Ledger: l})
	must(t, os.WriteFile(filepath.Join(srcDir, "big"), make([]byte, size), 0o600))
	dst, dstDir := copyFixture(t, Config{Ledger: l, HostAccount: true, QuotaBytes: 1 << 40, HostReserveBytes: reserve})
	materializingFree(t, l, dstDir, reserve+size/2+16<<10) // room for the funded half and the metadata
	funding, err := l.Reserve(ctx, dstDir, reserve, size/2)
	must(t, err)
	defer funding.Release()
	_, err = CopyTree(ctx, src, dst, CopyOptions{Funding: funding})
	if !errors.Is(err, ErrNoSpace) {
		t.Fatal("the copy past its funding succeeded or failed otherwise", err)
	}
	if _, e := os.Lstat(filepath.Join(dstDir, "big")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("a partial file was published", e)
	}
	acct := l.account(deviceOf(t, dstDir))
	acct.Lock()
	reserved := acct.reserved
	acct.Unlock()
	if funding.Bytes() != 0 || reserved != 0 {
		t.Fatal("accounting after the mid-file failure", reserved, funding.Bytes())
	}
}

// Re-review Y1: partial funding that is not window-aligned is counted once.
// The reviewer's example: reserve 4 MiB, a 16 MiB file, 12 MiB funding,
// 18 MiB free. After the first window 10 MiB are free and 4 MiB funding is
// left; the second 8 MiB window must be checked in full and refused (it
// would leave 2 MiB, below the reserve), not as 8 − 4 MiB.
func TestPartialFundingCountsOnce(t *testing.T) {
	ctx := context.Background()
	const mib = 1 << 20
	const reserve = 4 * mib
	l := NewLedger()
	src, srcDir := fixture(t, Config{Ledger: l})
	must(t, os.WriteFile(filepath.Join(srcDir, "big"), make([]byte, 16*mib), 0o600))
	dst, dstDir := copyFixture(t, Config{Ledger: l, HostAccount: true, QuotaBytes: 1 << 40, HostReserveBytes: reserve, ReservationChunkBytes: 8 * mib})
	materializingFree(t, l, dstDir, 18*mib)
	funding, err := l.Reserve(ctx, dstDir, reserve, 12*mib)
	must(t, err)
	defer funding.Release()
	_, err = CopyTree(ctx, src, dst, CopyOptions{Funding: funding})
	if !errors.Is(err, ErrNoSpace) {
		t.Fatal("a window that leaves free space below the reserve was admitted", err)
	}
	funding.Release()
	// Non-aligned: a funding of 5 MiB + 3 bytes for a 6 MiB file with
	// exactly the reserve plus the file free succeeds and ends at 0.
	dst2, dst2Dir := copyFixture(t, Config{Ledger: l, HostAccount: true, QuotaBytes: 1 << 40, HostReserveBytes: reserve, ReservationChunkBytes: 8 * mib})
	src2, src2Dir := fixture(t, Config{Ledger: l})
	must(t, os.WriteFile(filepath.Join(src2Dir, "six"), make([]byte, 6*mib), 0o600))
	materializingFree(t, l, dst2Dir, reserve+6*mib+64<<10)
	f2, err := l.Reserve(ctx, dst2Dir, reserve, 5*mib+3)
	must(t, err)
	defer f2.Release()
	if _, err = CopyTree(ctx, src2, dst2, CopyOptions{Funding: f2}); err != nil {
		t.Fatal("non-aligned partial funding refused a copy that fits", err)
	}
	if f2.Bytes() != 0 {
		t.Fatal("funding left", f2.Bytes())
	}
}

// Y1: free space that dropped after the funding was reserved (another host
// writer) fails a fully funded window: its check is never skipped.
func TestFullyFundedWindowStillChecksFreeSpace(t *testing.T) {
	ctx := context.Background()
	const mib = 1 << 20
	const reserve = 4 * mib
	l := NewLedger()
	src, srcDir := fixture(t, Config{Ledger: l})
	must(t, os.WriteFile(filepath.Join(srcDir, "big"), make([]byte, 16*mib), 0o600))
	dst, dstDir := copyFixture(t, Config{Ledger: l, HostAccount: true, QuotaBytes: 1 << 40, HostReserveBytes: reserve, ReservationChunkBytes: 8 * mib})
	funding, err := l.Reserve(ctx, dstDir, reserve, 16*mib)
	must(t, err)
	defer funding.Release()
	// The host fills up after the reservation and the file's metadata
	// admission: every later statfs sees only 1 MiB above the reserve.
	acct := l.account(deviceOf(t, dstDir))
	acct.Lock()
	calls := 0
	acct.space = func(int) (int64, int64, error) {
		calls++
		if calls == 1 {
			return 1 << 40, fakeBlock, nil
		}
		return reserve + 1*mib, fakeBlock, nil
	}
	acct.Unlock()
	_, err = CopyTree(ctx, src, dst, CopyOptions{Funding: funding})
	if !errors.Is(err, ErrNoSpace) {
		t.Fatal("a fully funded window skipped the free-space check", err)
	}
	if funding.Bytes() != 16*mib {
		t.Fatal("the refused window kept the funding it took", funding.Bytes())
	}
}

// Re-review Y2: a crash in the middle of a large file (here at 40 MiB of
// 64 MiB) has already reported the materialized bytes of that file, and
// every reported value is materialized on disk (the private temporary file
// is at least that large when the report arrives).
func TestProgressWithinAFile(t *testing.T) {
	ctx := context.Background()
	const mib = 1 << 20
	l := NewLedger()
	src, srcDir := fixture(t, Config{Ledger: l})
	must(t, os.WriteFile(filepath.Join(srcDir, "big"), make([]byte, 64*mib), 0o600))
	dst, dstDir := copyFixture(t, Config{Ledger: l, HostAccount: true, QuotaBytes: 1 << 40, HostReserveBytes: 1, ReservationChunkBytes: 8 * mib})
	crash := errors.New("crash")
	var last int64
	_, err := CopyTree(ctx, src, dst, CopyOptions{Progress: func(b int64) error {
		var written int64
		_ = filepath.WalkDir(dstDir, func(_ string, d iofs.DirEntry, e error) error {
			if e == nil && !d.IsDir() {
				if i, e := d.Info(); e == nil {
					written += i.Size()
				}
			}
			return nil
		})
		if written < b {
			t.Errorf("reported %d bytes, only %d written", b, written)
		}
		last = b
		if b >= 40*mib {
			return crash
		}
		return nil
	}})
	if err == nil {
		t.Fatal("the crash did not end the copy")
	}
	if last < 40*mib || last >= 64*mib {
		t.Fatal("no progress reported within the file", last)
	}
}
