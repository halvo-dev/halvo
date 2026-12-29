// Package archivetest writes small 7z and rar archives for tests: what the
// packers write, and above all what none of them would. The content is stored
// without compression. Only tests may import it.
package archivetest

import (
	"encoding/binary"
	"hash/crc32"
	"slices"
	"unicode/utf16"
)

// Unix file types for Entry.Mode.
const (
	Dir     = 0o040000
	File    = 0o100000
	Symlink = 0o120000
	Device  = 0o020000
	Fifo    = 0o010000
)

// Entry is one entry of an archive.
type Entry struct {
	Name string
	Data string
	Mode uint32 // the Unix type and permission bits; 0 is a file with 0644
	// NoAttributes leaves Mode out of a 7z, which then says only whether the
	// entry is a directory. Apache Commons Compress writes no attributes.
	NoAttributes bool
}

func (e Entry) mode() uint32 {
	if e.Mode == 0 {
		return File | 0o644
	}
	return e.Mode
}

// Number encodes v as a 7z number.
func Number(v uint64) []byte {
	for i := range 8 {
		if v>>(7*i+7) == 0 {
			b := []byte{byte(uint(0xff00)>>i&0xff) | byte(v>>(8*i)&0xff)}
			for j := range i {
				b = append(b, byte(v>>(8*j)&0xff))
			}
			return b
		}
	}
	return binary.LittleEndian.AppendUint64([]byte{0xff}, v)
}

// Coders of a 7z, as one folder describes them: the number of coders, then
// flags with the length of the method, the method and its properties.
var Copy = []byte{1, 0x01, 0x00}

// Coder describes a folder with one coder.
func Coder(method string, properties ...byte) []byte {
	b := append([]byte{1, 0x20 | byte(len(method)&0x0f)}, method...)
	return append(append(b, byte(len(properties)&0xff)), properties...)
}

// Folder is one packed stream of a 7z with its files.
type Folder struct {
	Coder  []byte // Copy if nil
	Packed []byte // the content of Files if nil
	Size   uint64 // what it claims to unpack to; the size of Files if 0
	Files  []Entry
}

// SevenZip writes files into one folder.
func SevenZip(files ...Entry) []byte { return SevenZipFolders(Folder{Files: files}) }

// SevenZipFolders writes an archive with a plain header. An entry that is no
// file with content must be in the last folder behind those that are.
func SevenZipFolders(folders ...Folder) []byte {
	var data, packSizes, coders, unpackSizes, counts, sizes, sums []byte
	var files []Entry
	for _, f := range folders {
		var content []byte
		var size, streams uint64
		for i, e := range f.Files {
			files = append(files, e)
			if e.Data == "" {
				continue
			}
			if size += uint64(len(e.Data)); f.Packed == nil {
				content = append(content, e.Data...)
			}
			sums = binary.LittleEndian.AppendUint32(sums, crc32.ChecksumIEEE([]byte(e.Data)))
			if streams++; i+1 < len(f.Files) && f.Files[i+1].Data != "" {
				sizes = append(sizes, Number(uint64(len(e.Data)))...)
			}
		}
		if f.Coder == nil {
			f.Coder = Copy
		}
		if f.Packed == nil {
			f.Packed = content
		}
		if f.Size == 0 {
			f.Size = size
		}
		data = append(data, f.Packed...)
		packSizes = append(packSizes, Number(uint64(len(f.Packed)))...)
		coders = append(coders, f.Coder...)
		unpackSizes = append(unpackSizes, Number(f.Size)...)
		counts = append(counts, Number(streams)...)
	}
	n := Number(uint64(len(folders)))
	h := []byte{0x01, 0x04} // header, main streams
	h = join(h, []byte{0x06, 0}, n, []byte{0x09}, packSizes, []byte{0})
	h = join(h, []byte{0x07, 0x0b}, n, []byte{0}, coders, []byte{0x0c}, unpackSizes, []byte{0})
	h = join(h, []byte{0x08, 0x0d}, counts)
	if len(sizes) > 0 {
		h = join(h, []byte{0x09}, sizes)
	}
	if len(sums) > 0 {
		h = join(h, []byte{0x0a, 1}, sums)
	}
	h = join(h, []byte{0, 0}, FilesInfo(files...), []byte{0})
	return SevenZipHeader(data, h)
}

// FilesInfo is the part of a 7z header that names the files.
func FilesInfo(files ...Entry) []byte {
	names, attributes := []byte{0}, []byte{} // not in another stream
	empty, emptyFile, defined := make([]bool, len(files)), []bool{}, make([]bool, len(files))
	for i, e := range files {
		for _, u := range utf16.Encode([]rune(e.Name)) {
			names = binary.LittleEndian.AppendUint16(names, u)
		}
		names = append(names, 0, 0)
		windows := uint32(0x8000) // the upper half has the Unix mode
		if e.mode()&0xf000 == Dir {
			windows |= 0x10
		}
		if defined[i] = !e.NoAttributes; defined[i] {
			attributes = binary.LittleEndian.AppendUint32(attributes, e.mode()<<16|windows)
		}
		if empty[i] = e.Data == ""; empty[i] {
			emptyFile = append(emptyFile, e.mode()&0xf000 != Dir)
		}
	}
	h := join([]byte{0x05}, Number(uint64(len(files))))
	attributes = join([]byte{0}, bits(defined), []byte{0}, attributes) // for these, not in another stream
	for _, p := range []struct {
		id   byte
		data []byte
	}{{0x0e, bits(empty)}, {0x0f, bits(emptyFile)}, {0x11, names}, {0x15, attributes}} {
		if p.id < 0x11 && len(emptyFile) == 0 || p.id == 0x15 && !slices.Contains(defined, true) {
			continue
		}
		h = join(h, []byte{p.id}, Number(uint64(len(p.data))), p.data)
	}
	return append(h, 0)
}

// SevenZipHeader puts the start of a 7z before data and header behind it, with
// the checksums that a reader wants.
func SevenZipHeader(data, header []byte) []byte {
	start := binary.LittleEndian.AppendUint64(nil, uint64(len(data)))
	start = binary.LittleEndian.AppendUint64(start, uint64(len(header)))
	start = binary.LittleEndian.AppendUint32(start, crc32.ChecksumIEEE(header))
	return join(SevenZipStart(start), data, header)
}

// SevenZipStart is the signature and the checksum before start: the offset,
// the length and the checksum of the header.
func SevenZipStart(start []byte) []byte {
	b := append([]byte("7z\xbc\xaf\x27\x1c"), 0, 4)
	return join(binary.LittleEndian.AppendUint32(b, crc32.ChecksumIEEE(start)), start)
}

func bits(set []bool) []byte {
	b := make([]byte, (len(set)+7)/8)
	for i, s := range set {
		if s {
			b[i/8] |= 0x80 >> (i % 8)
		}
	}
	return b
}

func join(b []byte, parts ...[]byte) []byte {
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}
