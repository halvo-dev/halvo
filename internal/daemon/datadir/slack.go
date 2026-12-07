package datadir

import (
	"os"

	"github.com/halvo/halvo/internal/daemon/resources"
	"golang.org/x/sys/unix"
)

// Filesystem magic numbers of statfs(2).
const (
	xfsMagic  = 0x58465342
	ext4Magic = 0xEF53
)

// xfsBmbtHeader is XFS_BMBT_CRC_BLOCK_LEN: the long-form btree block header
// of a v5 (CRC) filesystem; each bmbt record and each key+pointer pair is 16
// bytes.
const (
	xfsBmbtHeader = 72
	xfsBmbtEntry  = 16
	// xfsBmbtMaxLevels bounds the data-fork bmbt height (nrext64: 2^48
	// extents); a taller tree than real only enlarges the slack.
	xfsBmbtMaxLevels = 9
	// xfsMaxExtLen is XFS_MAX_BMBT_EXTLEN: the longest extent, delalloc
	// included.
	xfsMaxExtLen = 1<<21 - 1
)

// xfsWorstIndlen mirrors xfs_bmap_worst_indlen: the indirect (bmbt) blocks
// XFS reserves in the project quota for a delayed-allocation extent of len
// blocks. XFS refuses a buffered write when blocks + this reservation do
// not fit below the hard limit, so a tenant's writes stop that far below it
// (D86: XFS answers ENOSPC for project-quota exhaustion).
func xfsWorstIndlen(blocks, blockSize int64) int64 {
	maxrecs := (blockSize - xfsBmbtHeader) / xfsBmbtEntry
	if maxrecs < 2 || blocks <= 0 {
		return xfsBmbtMaxLevels
	}
	rval := int64(0)
	length := blocks
	for level := int64(0); level < xfsBmbtMaxLevels; level++ {
		length = (length + maxrecs - 1) / maxrecs
		rval += length
		if length == 1 {
			return rval + xfsBmbtMaxLevels - level - 1
		}
	}
	return rval
}

// quotaSlack is the smallest write the filesystem still accepts below a
// project hard limit (D78 refined per filesystem, D86). Usage within the
// slack of the limit is exceeded: no tenant write that the kernel accepts
// fits any more.
//   - XFS: one block plus the worst-case indirect reservation of a delalloc
//     extent spanning the quota (xfs_bmap_worst_indlen).
//   - ext4: delayed allocation reserves quota per page-cache folio, so a
//     buffered write is refused once less than its folio remains (measured
//     on Linux 7.0: a fill stops chunk − 1 block below the limit for 64 KiB
//     … 2 MiB chunks). The largest folio is the page cache's PMD size
//     (folio > 0), so the slack is that size; one block when unknown.
//   - others: one block.
func quotaSlack(magic, blockSize, limit, folio int64) int64 {
	if blockSize <= 0 || blockSize > 1<<20 {
		blockSize = 4096
	}
	switch {
	case limit <= 0:
		return blockSize
	case magic == xfsMagic:
		// One delalloc extent never exceeds XFS_MAX_BMBT_EXTLEN (2^21
		// blocks), so the slack is bounded (≈ 33 MiB at 4 KiB blocks, about
		// 1 MiB for 256 MiB). It only affects the reported state: the kernel
		// enforces the limit and no stop follows from the hard-mode state.
		blocks := min((limit+blockSize-1)/blockSize, xfsMaxExtLen)
		return blockSize * (1 + xfsWorstIndlen(blocks, blockSize))
	case magic == ext4Magic && folio > blockSize && folio <= 1<<30:
		return folio
	}
	return blockSize
}

// maxFolio reads the page cache's largest folio size (the PMD size of
// /sys/kernel/mm/transparent_hugepage/hpage_pmd_size, bounded); 0 when
// unknown.
func maxFolio() int64 {
	b, err := resources.ReadBounded(os.DirFS("/sys"), "kernel/mm/transparent_hugepage/hpage_pmd_size")
	if err != nil {
		return 0
	}
	v, ok, err := resources.ParseUintValue(b)
	if err != nil || !ok || v > 1<<30 {
		return 0
	}
	return int64(v)
}

// fsGeometry returns the statfs magic and block size of dir (0, 4096 when
// unknown).
func fsGeometry(dir string) (int64, int64) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 4096
	}
	return int64(st.Type), int64(st.Bsize) //nolint:unconvert,gosec,nolintlint // field types differ by platform
}
