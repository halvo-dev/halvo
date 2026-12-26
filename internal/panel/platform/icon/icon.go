// Package icon turns an uploaded or fetched picture into the PNG the panel
// stores and serves as a server or egg icon (F2-UI-01, TASK-0571; S-07).
//
// The bytes come from a user. Their format is detected from the bytes, never
// from a header: PNG, JPEG, GIF (first frame) and WebP; SVG and everything
// else are refused (script risk). The declared width and height are checked
// before any pixel buffer exists, so a decompression bomb (a small file with
// a huge declared size) is refused. Then the same bytes are decoded, scaled
// down to fit MaxSide and encoded again as an 8-bit PNG without metadata: the
// stored bytes are always the panel's own encoding.
package icon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"runtime/debug"
	"time"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Bounds of the contract (uploadServerIcon, IconInfo).
const (
	// MaxSourceBytes bounds an upload and a fetched body.
	MaxSourceBytes = 1 << 20
	// MaxStoredBytes bounds the stored PNG.
	MaxStoredBytes  = 1 << 20
	MinSourceSide   = 16
	MaxSourceSide   = 4096
	MaxSourcePixels = 4194304
	// MaxSide is the largest width and height of a stored icon.
	MaxSide              = 512
	DecodeDeadline       = 2 * time.Second
	MaxConcurrentDecodes = 2
	// SlotWait bounds the wait for one of the decode slots.
	SlotWait = 5 * time.Second
)

// ErrInvalid refuses a picture that is not a bounded PNG, JPEG, GIF or WebP,
// or whose decoding did not finish within the deadline.
var ErrInvalid = problem.New(apierrors.IconInvalid, "The image must be a PNG, JPEG, GIF or WebP within the size and dimension limits.")

// Icon is a stored icon.
type Icon struct {
	PNG           []byte
	SHA256        [sha256.Size]byte
	Width, Height int
	UpdatedAt     time.Time
}

// codec decodes one format.
type codec struct {
	config func(io.Reader) (image.Config, error)
	// decode gets the config of the same bytes.
	decode func(io.Reader, image.Config) (image.Image, error)
}

func sniff(b []byte) (codec, bool) {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return codec{png.DecodeConfig, func(r io.Reader, _ image.Config) (image.Image, error) { return png.Decode(r) }}, true
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return codec{jpeg.DecodeConfig, func(r io.Reader, _ image.Config) (image.Image, error) { return jpeg.Decode(r) }}, true
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return codec{gif.DecodeConfig, firstFrame}, true
	case len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return codec{webp.DecodeConfig, func(r io.Reader, _ image.Config) (image.Image, error) { return webp.Decode(r) }}, true
	}
	return codec{}, false
}

// firstFrame decodes the first frame of a GIF. A frame can cover a part of
// the picture only; the rest is transparent.
func firstFrame(r io.Reader, cfg image.Config) (image.Image, error) {
	frame, err := gif.Decode(r)
	if err != nil {
		return nil, err
	}
	screen := image.Rect(0, 0, cfg.Width, cfg.Height)
	if frame.Bounds() == screen {
		return frame, nil
	}
	out := image.NewNRGBA(screen)
	draw.Draw(out, frame.Bounds(), frame, frame.Bounds().Min, draw.Src)
	return out, nil
}

// Processor checks and re-encodes pictures. One Processor serves the whole
// panel, so that MaxConcurrentDecodes holds panel-wide. The zero value is
// not usable; NewProcessor builds one.
type Processor struct {
	sem      chan struct{}
	deadline time.Duration
	// decode decodes the checked bytes (tests replace it to hold a slot).
	decode func(c codec, r io.Reader, cfg image.Config) (image.Image, error)
	logger *slog.Logger
}

// chunk bounds what a decoder gets from one read.
const chunk = 512

// untilDone reads from r until ctx ends. A decoder has no deadline of its
// own, and the pixel limit does not bound its work: a progressive JPEG can
// walk over the whole picture again for every 18 bytes of input. The small
// reads keep the work between two looks at ctx short.
type untilDone struct {
	ctx context.Context //nolint:containedctx // it lives for one decode
	r   io.Reader
}

func (u untilDone) Read(p []byte) (int, error) {
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.r.Read(p[:min(len(p), chunk)])
}

// NewProcessor returns a processor with MaxConcurrentDecodes slots and the
// DecodeDeadline.
func NewProcessor(logger *slog.Logger) *Processor {
	return &Processor{logger: logger, sem: make(chan struct{}, MaxConcurrentDecodes), deadline: DecodeDeadline,
		decode: func(c codec, r io.Reader, cfg image.Config) (image.Image, error) { return c.decode(r, cfg) }}
}

type result struct {
	icon Icon
	err  error
}

// Process returns the icon made from the picture b, without UpdatedAt. Every
// refusal of the picture is ErrInvalid; a canceled ctx returns its error. It
// is rate_limited when no slot gets free within SlotWait.
func (p *Processor) Process(ctx context.Context, b []byte) (Icon, error) {
	c, ok := sniff(b)
	if !ok || len(b) > MaxSourceBytes {
		return Icon{}, ErrInvalid
	}
	cfg, err := c.config(bytes.NewReader(b))
	if err != nil || cfg.Width < MinSourceSide || cfg.Height < MinSourceSide || cfg.Width > MaxSourceSide || cfg.Height > MaxSourceSide ||
		cfg.Width*cfg.Height > MaxSourcePixels {
		return Icon{}, ErrInvalid
	}
	wait := time.NewTimer(SlotWait)
	defer wait.Stop()
	select {
	case p.sem <- struct{}{}:
	case <-wait.C:
		return Icon{}, problem.RateLimited(SlotWait)
	case <-ctx.Done():
		return Icon{}, ctx.Err()
	}
	work, cancel := context.WithTimeout(ctx, p.deadline)
	done := make(chan result, 1)
	go func() {
		defer cancel()
		// The slot is free when the work ends, not when the caller gives up:
		// slow pictures never run more than MaxConcurrentDecodes at a time.
		// untilDone ends the work soon after the deadline.
		defer func() { <-p.sem }()
		// The HTTP server's recover does not cover this goroutine: without
		// this one, a bug in a decoder would end the panel.
		defer func() {
			if r := recover(); r != nil {
				// Not r itself: it could quote the picture.
				p.logger.ErrorContext(ctx, "icon decoder panicked", "bytes", len(b), "stack", string(debug.Stack()))
				done <- result{err: ErrInvalid}
			}
		}()
		img, err := p.decode(c, untilDone{work, bytes.NewReader(b)}, cfg)
		if err != nil || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
			done <- result{err: ErrInvalid}
			return
		}
		icon, err := encode(img)
		done <- result{icon, err}
	}()
	return await(ctx, work, done)
}

// await returns the result of the work. The work sends its result before it
// ends its context, so both can be ready at once: a result that is there
// wins over the end of the work.
func await(ctx, work context.Context, done <-chan result) (Icon, error) {
	r := result{err: ErrInvalid} // past the deadline
	select {
	case r = <-done:
	case <-work.Done():
		select {
		case r = <-done:
		default:
		}
	}
	if err := ctx.Err(); err != nil {
		return Icon{}, err
	}
	return r.icon, r.err
}

// fit returns the size of a w × h picture that fits MaxSide with its aspect
// ratio. It never enlarges.
func fit(w, h int) (int, int) {
	long := max(w, h)
	if long <= MaxSide {
		return w, h
	}
	return max(1, (w*MaxSide+long/2)/long), max(1, (h*MaxSide+long/2)/long)
}

func encode(img image.Image) (Icon, error) {
	src := img.Bounds()
	w, h := fit(src.Dx(), src.Dy())
	var dst draw.Image
	if w == src.Dx() && h == src.Dy() {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
		draw.Draw(dst, dst.Bounds(), img, src.Min, draw.Src)
	} else {
		dst = image.NewRGBA(image.Rect(0, 0, w, h)) // the only type draw scales fast
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, src, draw.Src, nil)
	}
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, dst); err != nil {
		return Icon{}, fmt.Errorf("icon: encode: %w", err)
	}
	if out.Len() > MaxStoredBytes {
		return Icon{}, ErrInvalid
	}
	return Icon{PNG: out.Bytes(), SHA256: sha256.Sum256(out.Bytes()), Width: w, Height: h}, nil
}

// errNotWired is the internal error of a panel part without its icons.
var errNotWired = errors.New("icon: not wired")
