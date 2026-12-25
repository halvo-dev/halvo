package profile

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"time"

	"github.com/andybalholm/brotli"
	"golang.org/x/image/font/sfnt"
)

// ConsoleFontLimit is the TASK-0508 limit on the raw upload.
const ConsoleFontLimit = 1 << 20

const (
	consoleFontDeadline = 2 * time.Second
	maxDecodedFont      = 16 << 20
	woff2HeaderSize     = 48
	trueTypeSignature   = "\x00\x01\x00\x00"
)

// Bound the aggregate work even when a decoder call is still returning
// after its request has timed out.
var consoleFontDecoders = make(chan struct{}, 2)

// ConsoleFontMIME validates a single raw console font and returns its
// detected MIME type, or the empty string for invalid or timed-out input.
func ConsoleFontMIME(ctx context.Context, data []byte) string {
	return consoleFontMIME(ctx, data, detectConsoleFont)
}

func consoleFontMIME(ctx context.Context, data []byte, decode func(context.Context, []byte) string) string {
	if len(data) < 4 || len(data) > ConsoleFontLimit {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, consoleFontDeadline)
	defer cancel()
	select {
	case consoleFontDecoders <- struct{}{}:
	case <-ctx.Done():
		return ""
	}
	result := make(chan string, 1)
	go func() {
		defer func() { <-consoleFontDecoders }()
		result <- decodeSafely(ctx, data, decode)
	}()
	select {
	case mime := <-result:
		if ctx.Err() == nil {
			return mime
		}
	case <-ctx.Done():
	}
	return ""
}

// decodeSafely treats a decoder panic as an invalid font. The decoder
// runs outside the request goroutine, where net/http does not recover, so an
// untrusted upload that panics a font library would stop the whole panel.
func decodeSafely(ctx context.Context, data []byte, decode func(context.Context, []byte) string) (mime string) {
	defer func() {
		if p := recover(); p != nil {
			mime = ""
			slog.WarnContext(ctx, "console font decoder panicked", "bytes", len(data))
		}
	}()
	return decode(ctx, data)
}

func detectConsoleFont(ctx context.Context, data []byte) string {
	if ctx.Err() != nil {
		return ""
	}
	switch string(data[:4]) {
	case trueTypeSignature, "true":
		font, err := sfnt.Parse(data)
		if err == nil && font.NumGlyphs() > 0 {
			return "font/ttf"
		}
	case "wOF2":
		if validWOFF2(ctx, data) {
			return "font/woff2"
		}
	}
	return ""
}

// The WOFF2 known table tags in flag order, including their SFNT padding.
var woff2Tags = [...]string{
	"cmap", "head", "hhea", "hmtx", "maxp", "name", "OS/2", "post",
	"cvt ", "fpgm", "glyf", "loca", "prep", "CFF ", "VORG", "EBDT",
	"EBLC", "gasp", "hdmx", "kern", "LTSH", "PCLT", "VDMX", "vhea",
	"vmtx", "BASE", "GDEF", "GPOS", "GSUB", "EBSC", "JSTF", "MATH",
	"CBDT", "CBLC", "COLR", "CPAL", "SVG ", "sbix", "acnt", "avar",
	"bdat", "bloc", "bsln", "cvar", "fdsc", "feat", "fmtx", "fvar",
	"gvar", "hsty", "just", "lcar", "mort", "morx", "opbd", "prop",
	"trak", "Zapf", "Silf", "Glat", "Gloc", "Feat", "Sill",
}

type woff2Table struct {
	original, offset, length int64
	transformed              bool
}

func validWOFF2(ctx context.Context, data []byte) bool {
	if len(data) < woff2HeaderSize || int64(binary.BigEndian.Uint32(data[8:])) != int64(len(data)) ||
		binary.BigEndian.Uint16(data[14:]) != 0 {
		return false
	}
	flavor := string(data[4:8])
	if flavor != trueTypeSignature && flavor != "true" && flavor != "OTTO" {
		return false
	}
	count := int(binary.BigEndian.Uint16(data[12:]))
	declaredSize := int64(binary.BigEndian.Uint32(data[16:]))
	if count == 0 || count > 256 || declaredSize < int64(12+16*count) || declaredSize > maxDecodedFont {
		return false
	}

	pos := woff2HeaderSize
	tables := make(map[string]woff2Table, count)
	var decodedSize int64
	sfntSize := int64(12 + 16*count)
	for range count {
		tag, table, n := readWOFF2Table(data[pos:])
		if n == 0 {
			return false
		}
		if _, duplicate := tables[tag]; duplicate {
			return false
		}
		pos += n
		table.offset = decodedSize
		tables[tag] = table
		decodedSize += table.length
		sfntSize += (table.original + 3) &^ 3
		if decodedSize > declaredSize || sfntSize > maxDecodedFont {
			return false
		}
	}
	compressed := int64(binary.BigEndian.Uint32(data[20:]))
	end := int64(pos) + compressed
	if compressed == 0 || end > int64(len(data)) {
		return false
	}
	decoded := make([]byte, decodedSize)
	if !decodeWOFF2Block(ctx, data[pos:end], decoded, declaredSize) ||
		!validWOFF2Tables(flavor, tables, decoded) {
		return false
	}
	return validWOFF2ExtraBlocks(ctx, data, end)
}

func readWOFF2Table(data []byte) (string, woff2Table, int) {
	if len(data) == 0 {
		return "", woff2Table{}, 0
	}
	index := data[0] & 63
	version := data[0] >> 6
	pos := 1
	var tag string
	if index == 63 {
		if len(data) < 5 {
			return "", woff2Table{}, 0
		}
		tag, pos = string(data[1:5]), 5
	} else {
		tag = woff2Tags[index]
	}
	original, n := woff2Base128(data[pos:])
	if n == 0 {
		return "", woff2Table{}, 0
	}
	pos += n
	t := woff2Table{original: original, length: original}
	switch tag {
	case "glyf", "loca":
		if version != 0 && version != 3 {
			return "", woff2Table{}, 0
		}
		t.transformed = version == 0
	case "hmtx":
		if version > 1 {
			return "", woff2Table{}, 0
		}
		t.transformed = version == 1
	default:
		if version != 0 {
			return "", woff2Table{}, 0
		}
	}
	if t.transformed {
		t.length, n = woff2Base128(data[pos:])
		if n == 0 || (tag == "loca" && t.length != 0) {
			return "", woff2Table{}, 0
		}
		pos += n
	}
	return tag, t, pos
}

func woff2Base128(data []byte) (int64, int) {
	var value int64
	for i, b := range data[:min(5, len(data))] {
		if (i == 0 && b == 0x80) || value > 0x1ffffff {
			break
		}
		value = (value << 7) | int64(b&0x7f)
		if b&0x80 == 0 {
			return value, i + 1
		}
	}
	return 0, 0
}

func validWOFF2Tables(flavor string, tables map[string]woff2Table, data []byte) bool {
	head, hhea, maxp := tables["head"], tables["hhea"], tables["maxp"]
	hmtx := tables["hmtx"]
	if head.length < 54 || hhea.length < 36 || maxp.length < 6 ||
		tables["cmap"].length < 4 || tables["name"].length < 6 || tables["post"].length < 32 ||
		binary.BigEndian.Uint32(data[head.offset+12:]) != 0x5f0f3cf5 {
		return false
	}
	glyphs := int64(binary.BigEndian.Uint16(data[maxp.offset+4:]))
	metrics := int64(binary.BigEndian.Uint16(data[hhea.offset+34:]))
	if glyphs == 0 || metrics == 0 || metrics > glyphs || hmtx.original != 2*(metrics+glyphs) {
		return false
	}
	glyf, hasGlyf := tables["glyf"]
	loca, hasLoca := tables["loca"]
	if flavor == "OTTO" {
		return !hasGlyf && !hasLoca && !hmtx.transformed &&
			(tables["CFF "].length >= 4 || tables["CFF2"].length >= 5)
	}
	indexFormat := binary.BigEndian.Uint16(data[head.offset+50:])
	if !hasGlyf || !hasLoca || glyf.transformed != loca.transformed ||
		indexFormat > 1 || loca.original != (glyphs+1)*(2<<indexFormat) {
		return false
	}
	if hmtx.transformed {
		if hmtx.length < 1 {
			return false
		}
		flags := data[hmtx.offset]
		want := 1 + 2*metrics
		if flags&1 == 0 {
			want += 2 * metrics
		}
		if flags&2 == 0 {
			want += 2 * (glyphs - metrics)
		}
		if flags == 0 || flags > 3 || hmtx.length != want {
			return false
		}
	}
	if !glyf.transformed {
		return true
	}
	if glyf.length < 36 {
		return false
	}
	transform := data[glyf.offset : glyf.offset+glyf.length]
	flags := binary.BigEndian.Uint16(transform[2:])
	if binary.BigEndian.Uint16(transform) != 0 || flags > 1 ||
		int64(binary.BigEndian.Uint16(transform[4:])) != glyphs ||
		binary.BigEndian.Uint16(transform[6:]) != indexFormat ||
		int64(binary.BigEndian.Uint32(transform[8:])) != glyphs*2 {
		return false
	}
	total := int64(36)
	for offset := 8; offset < 36; offset += 4 {
		total += int64(binary.BigEndian.Uint32(transform[offset:]))
	}
	if flags == 1 {
		total += (glyphs + 7) / 8
	}
	return total == glyf.length
}

func validWOFF2ExtraBlocks(ctx context.Context, data []byte, end int64) bool {
	metaOffset := int64(binary.BigEndian.Uint32(data[28:]))
	metaSize := int64(binary.BigEndian.Uint32(data[32:]))
	metaDecoded := int64(binary.BigEndian.Uint32(data[36:]))
	privOffset := int64(binary.BigEndian.Uint32(data[40:]))
	privSize := int64(binary.BigEndian.Uint32(data[44:]))
	size := int64(len(data))
	checkPadding := func(next int64) bool {
		return next >= end && next <= size && next-end <= 3 && !bytes.ContainsFunc(data[end:next], func(b rune) bool { return b != 0 })
	}
	if metaOffset != 0 {
		if metaOffset%4 != 0 || !checkPadding(metaOffset) || metaSize == 0 || metaOffset+metaSize > size ||
			metaDecoded == 0 || metaDecoded > ConsoleFontLimit {
			return false
		}
		if !decodeWOFF2Block(ctx, data[metaOffset:metaOffset+metaSize], make([]byte, metaDecoded), metaDecoded) {
			return false
		}
		end = metaOffset + metaSize
	} else if metaSize != 0 || metaDecoded != 0 {
		return false
	}
	if privOffset != 0 {
		return privOffset%4 == 0 && checkPadding(privOffset) && privSize > 0 && privOffset+privSize == size
	}
	return privSize == 0 && checkPadding(size)
}

func decodeWOFF2Block(ctx context.Context, compressed, out []byte, limit int64) bool {
	if int64(len(out)) > limit || limit > maxDecodedFont {
		return false
	}
	input := bytes.NewReader(compressed)
	decoder := brotli.NewReader(checkedFontReader{ctx, input})
	// Allow one byte past the cap to detect overflow instead of silently
	// accepting a truncated stream. The directory can impose a smaller size.
	reader := io.LimitReader(checkedFontReader{ctx, decoder}, limit+1)
	for len(out) > 0 {
		n, err := reader.Read(out)
		out = out[n:]
		if err != nil {
			return err == io.EOF && len(out) == 0 && input.Len() == 0 && ctx.Err() == nil
		}
	}
	var extra [1]byte
	n, err := reader.Read(extra[:])
	return n == 0 && err == io.EOF && input.Len() == 0 && ctx.Err() == nil
}

type checkedFontReader struct {
	ctx context.Context
	r   io.Reader
}

func (r checkedFontReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p[:min(len(p), 32<<10)])
}
