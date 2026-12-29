//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// sizedSource names its final size with an empty read after the first byte.
type sizedSource struct {
	final int64
	named bool
	reads []func() (string, error)
}

func (s *sizedSource) FinalSize() int64 {
	if !s.named {
		return 0
	}
	return s.final
}

func (s *sizedSource) Read(p []byte) (int, error) {
	if len(s.reads) == 0 {
		return 0, io.EOF
	}
	text, err := s.reads[0]()
	s.reads = s.reads[1:]
	return copy(p, text), err
}

// TestFinalSizeIsReserved: from the read after which the source knows its
// final size, quota and disk space for all of it are taken, once; a size that
// does not fit fails there. All of it is free again at the end.
// Task: TASK-0683 AC-01 (S-06)
func TestFinalSizeIsReserved(t *testing.T) {
	const quota = 4 << 20
	for name, tt := range map[string]struct {
		final int64
		err   error
	}{
		"fits":              {3 << 20, nil},
		"beyond the quota":  {4 << 20, ErrQuotaExceeded},
		"beyond the disk":   {1 << 20, ErrNoSpace},
		"below the content": {1, nil},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r, _ := fixture(t, Config{QuotaBytes: quota, ReservationChunkBytes: 4096})
			_, block, err := space(int(r.dir.Fd()))
			must(t, err)
			if tt.err == ErrNoSpace { //nolint:errorlint // the table's own value
				r.accounting.Lock()
				original := r.accounting.space // the account is shared with the other tests
				r.accounting.space = func(int) (int64, int64, error) { return 1 << 19, block, nil }
				r.accounting.Unlock()
				defer func() { r.accounting.Lock(); r.accounting.space = original; r.accounting.Unlock() }()
			}
			state := func() (tenant, disk int64) {
				r.accounting.Lock()
				defer r.accounting.Unlock()
				_, host := r.policy()
				account, _ := r.diskAccountLocked(host)
				return r.usageState.reserved, account.reserved
			}
			tenantBefore, diskBefore := state()
			reached := false
			src := &sizedSource{final: tt.final}
			src.reads = []func() (string, error){
				func() (string, error) { return strings.Repeat("x", 4096), nil },
				func() (string, error) { src.named = true; return "", nil },
				func() (string, error) {
					reached = true
					tenant, disk := state()
					if want := tt.final - 4096; tt.final > 4096 && (tenant-tenantBefore < want || disk-diskBefore < want || tenant-tenantBefore > tt.final+4*block) {
						t.Errorf("reserved %d of the quota and %d of the disk for %d bytes", tenant-tenantBefore, disk-diskBefore, tt.final)
					}
					return "y", nil
				},
			}
			err = r.WriteFile(ctx, "f", src, SizeUnknown, 0)
			if !errors.Is(err, tt.err) || reached != (tt.err == nil) {
				t.Fatal(err, reached)
			}
			if tenant, disk := state(); tenant != tenantBefore || disk != diskBefore {
				t.Fatalf("still reserved: %d and %d", tenant-tenantBefore, disk-diskBefore)
			}
		})
	}
}
