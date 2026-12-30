package client

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/daemonapi"
)

const (
	mimeDirectory = "inode/directory"
	mimeSymlink   = "inode/symlink"
	mimeText      = "text/plain; charset=utf-8"
	mimeBinary    = "application/octet-stream"
	mimeGzip      = "application/gzip"
	mimeZip       = "application/zip"
)

// mimeTypes are the files that are no text, by their extension. The node does
// not look into the files of a directory to list it, and clients take the type
// to decide whether they offer to edit a file: what is not here is a text.
var mimeTypes = map[string]string{
	".zip": mimeZip, ".jar": mimeZip, ".mcpack": mimeZip, ".mcworld": mimeZip, ".mrpack": mimeZip,
	".gz": mimeGzip, ".tgz": mimeGzip, ".schem": mimeGzip, ".bz2": "application/x-bzip2", ".tbz2": "application/x-bzip2",
	".xz": "application/x-xz", ".txz": "application/x-xz", ".zst": "application/zstd", ".7z": "application/x-7z-compressed",
	".rar": "application/x-rar-compressed", ".tar": "application/x-tar",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".ico": "image/x-icon",
	".mp3": "audio/mpeg", ".ogg": "audio/ogg", ".wav": "audio/wav", ".mp4": "video/mp4", ".webm": "video/webm", ".pdf": "application/pdf",
	".bin": mimeBinary, ".class": mimeBinary, ".dat": mimeBinary, ".dat_old": mimeBinary, ".db": mimeBinary, ".dll": mimeBinary, ".exe": mimeBinary,
	".ldb": mimeBinary, ".mca": mimeBinary, ".mcr": mimeBinary, ".nbt": mimeBinary, ".o": mimeBinary, ".pak": mimeBinary, ".sav": mimeBinary,
	".so": mimeBinary, ".sqlite": mimeBinary, ".vpk": mimeBinary, ".wasm": mimeBinary, ".woff": mimeBinary, ".woff2": mimeBinary,
}

// nodeEntry is an entry as a node sends it. What the contract requires can be
// missing in it, and would otherwise look like an empty file without a name.
type nodeEntry struct {
	daemonapi.Entry
	Size *int64 `json:"size"`
}

func (e nodeEntry) whole() (daemonapi.Entry, error) {
	if e.Name == "" || !e.Type.Valid() || e.Mode == "" || e.ModifiedAt.IsZero() || e.Size == nil || *e.Size < 0 {
		return daemonapi.Entry{}, errors.New("compat: a node listed an entry that is not whole")
	}
	e.Entry.Size = *e.Size
	return e.Entry, nil
}

// fileItem is an entry of a directory as the clients show it. The node does
// not know when a file was created: that is the time of its last change.
func fileItem(e daemonapi.Entry) (compat.FileObjectItem, error) {
	bits, err := strconv.ParseUint(e.Mode, 8, 12)
	if err != nil {
		return compat.FileObjectItem{}, fmt.Errorf("compat: a node reported the mode %q", e.Mode)
	}
	mode, mime := fs.FileMode(bits)&fs.ModePerm, mimeText
	switch e.Type {
	case daemonapi.EntryTypeDirectory:
		mode, mime = mode|fs.ModeDir, mimeDirectory
	case daemonapi.EntryTypeSymlink:
		mode, mime = mode|fs.ModeSymlink, mimeSymlink
	case daemonapi.EntryTypeOther:
		mode, mime = mode|fs.ModeIrregular, mimeBinary
	default:
		if known, ok := mimeTypes[strings.ToLower(path.Ext(e.Name))]; ok {
			mime = known
		}
	}
	return compat.FileObjectItem{Attributes: compat.FileObject{
		Name: e.Name, Mode: mode.String(), ModeBits: strconv.FormatUint(uint64(mode.Perm()), 8), Size: e.Size,
		IsFile: !mode.IsDir(), IsSymlink: e.Type == daemonapi.EntryTypeSymlink, Mimetype: mime, CreatedAt: e.ModifiedAt, ModifiedAt: e.ModifiedAt,
	}}, nil
}
