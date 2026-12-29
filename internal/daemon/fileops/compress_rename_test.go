package fileops

import (
	"context"
	"errors"
	"testing"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// TestAttackCompressWhileItsFolderIsRenamed: an archive whose folder gets a
// denied name while it is written leaves no file there.
// Task: TASK-0694 AC-02 (T-R02)
func TestAttackCompressWhileItsFolderIsRenamed(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.put("a.txt", "x/other.txt")
	h.deny("/cfg/a.zip")
	ctx, renamed := context.Background(), false
	_, err := archive.Compress(ctx, h.root, []string{"a.txt"}, "x/a.zip", archive.FormatZip, archive.Limits{}, func(archive.Progress) {
		if !renamed {
			renamed = true
			if err := h.root.Rename(ctx, "x", "cfg"); err != nil {
				t.Error(err)
			}
		}
	})
	if !errors.Is(err, fs.ErrNotFound) || !renamed {
		t.Errorf("compress: %v, renamed %v", err, renamed)
	}
	if !h.exists("cfg/other.txt") || h.exists("cfg/a.zip") {
		t.Error("denied file")
	}
}
