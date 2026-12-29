package archivetest

import (
	"encoding/binary"
	"hash/crc32"
	"math"
)

// The start of an archive.
const (
	Rar4Signature = "Rar!\x1a\x07\x00"
	Rar5Signature = "Rar!\x1a\x07\x01\x00"
)

// Rar5File is one file header of a rar 5 archive. The zero values describe a
// stored file.
type Rar5File struct {
	Entry
	Size        uint64 // what it claims to unpack to; the size of Data if 0
	Compression uint64 // the bits of the compression information
	Flags       uint64 // file flags beside those of Entry
	Extra       []byte // the extra area
}

// Rar5Dictionary is the compression information of a file with the fastest
// method and a dictionary of 128 KiB << n; Rar5Solid continues the file before.
func Rar5Dictionary(n uint64) uint64 { return 1<<7 | n<<10 }

// Rar5Solid is a bit of Rar5File.Compression.
const Rar5Solid = 1 << 6

// Rar5Redirect is the extra area of a link of type kind: 1 is a symbolic one
// of Unix, 4 a hard link, 5 a copy.
func Rar5Redirect(kind uint64, target string) []byte {
	b := join([]byte{5}, binary.AppendUvarint(nil, kind), []byte{0}, binary.AppendUvarint(nil, uint64(len(target))), []byte(target))
	return append(binary.AppendUvarint(nil, uint64(len(b))), b...)
}

// Rar5 writes a rar 5 archive of stored files.
func Rar5(entries ...Entry) []byte {
	files := make([]Rar5File, len(entries))
	for i, e := range entries {
		files[i] = Rar5File{Entry: e}
	}
	return Rar5Files(0, files...)
}

// Rar5Files writes a rar 5 archive; flags are those of the main header.
func Rar5Files(flags uint64, files ...Rar5File) []byte {
	b := append([]byte(Rar5Signature), Rar5Block(1, nil, nil, flags)...)
	for _, f := range files {
		const directory, checksum = 1, 4
		if f.Size == 0 {
			f.Size = uint64(len(f.Data))
		}
		if f.mode()&0xf000 == Dir {
			f.Flags |= directory
		}
		fields := binary.AppendUvarint(nil, f.Flags|checksum)
		fields = binary.AppendUvarint(fields, f.Size)
		fields = binary.AppendUvarint(fields, uint64(f.mode()))
		fields = binary.LittleEndian.AppendUint32(fields, crc32.ChecksumIEEE([]byte(f.Data)))
		fields = binary.AppendUvarint(fields, f.Compression)
		fields = append(fields, 1) // Unix
		fields = binary.AppendUvarint(fields, uint64(len(f.Name)))
		b = append(b, rar5Block(2, append(fields, f.Name...), f.Extra, []byte(f.Data))...)
	}
	return append(b, Rar5Block(5, nil, nil, 0)...)
}

// Rar5Block is a block of numbers with an extra and a data area.
func Rar5Block(kind uint64, extra, data []byte, numbers ...uint64) []byte {
	var fields []byte
	for _, n := range numbers {
		fields = binary.AppendUvarint(fields, n)
	}
	return rar5Block(kind, fields, extra, data)
}

func rar5Block(kind uint64, fields, extra, data []byte) []byte {
	const hasExtra, hasData = 1, 2
	var flags uint64
	var sizes []byte
	if extra != nil {
		flags |= hasExtra
		sizes = binary.AppendUvarint(sizes, uint64(len(extra)))
	}
	if data != nil {
		flags |= hasData
		sizes = binary.AppendUvarint(sizes, uint64(len(data)))
	}
	return Rar5Header(join(binary.AppendUvarint(nil, kind), binary.AppendUvarint(nil, flags), sizes, fields, extra), data)
}

// Rar5Header puts the length and the checksum before a header and its data
// behind it.
func Rar5Header(header, data []byte) []byte {
	b := append(binary.AppendUvarint(nil, uint64(len(header))), header...)
	return join(binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(b)), b, data)
}

// Rar4 writes a rar 4 archive of stored files.
func Rar4(entries ...Entry) []byte {
	b := append([]byte(Rar4Signature), Rar4Block(0x73, 0, make([]byte, 6), nil)...)
	for _, e := range entries {
		b = append(b, Rar4File(0, uint32(len(e.Data)&math.MaxInt32), e)...)
	}
	return append(b, Rar4Block(0x7b, 0x4000, nil, nil)...)
}

// Rar4File is the block of one file that claims to unpack to size bytes.
func Rar4File(flags uint16, size uint32, e Entry) []byte {
	flags |= 0x8000 // a data area follows
	if e.mode()&0xf000 == Dir {
		flags |= 0xe0
	}
	f := binary.LittleEndian.AppendUint32(nil, uint32(len(e.Data)&math.MaxInt32))
	f = binary.LittleEndian.AppendUint32(f, size)
	f = append(f, 3) // Unix
	f = binary.LittleEndian.AppendUint32(f, crc32.ChecksumIEEE([]byte(e.Data)))
	f = append(f, 0, 0, 0x21, 0) // time
	f = append(f, 29, 0x30)      // version 2.9, stored
	f = binary.LittleEndian.AppendUint16(f, uint16(len(e.Name)&math.MaxUint16))
	f = binary.LittleEndian.AppendUint32(f, e.mode())
	return Rar4Block(0x74, flags, append(f, e.Name...), []byte(e.Data))
}

// Rar4Block is a block with its checksum and length.
func Rar4Block(kind byte, flags uint16, fields, data []byte) []byte {
	b := binary.LittleEndian.AppendUint16([]byte{kind}, flags)
	b = binary.LittleEndian.AppendUint16(b, uint16((7+len(fields))&math.MaxUint16))
	b = append(b, fields...)
	return join(binary.LittleEndian.AppendUint16(nil, uint16(crc32.ChecksumIEEE(b)&math.MaxUint16)), b, data)
}
