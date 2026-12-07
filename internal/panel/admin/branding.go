// Package admin is the SPEC-0010 admin module of the panel (TASK-0092):
// admin user management on top of the auth owner's services (D8, D33),
// the branding images (D17, D32) and the settings-backed client-IP
// configuration (D28, D39). It never writes an auth.* or authz.* table: user
// and role changes go through auth.Admin and authz.Roles (seam_test.go).
package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/image/webp"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/admin/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Branding images (SPEC-0010 D17, D32, D50; S-07, T-B13).
//
// An upload is read into a bounded buffer (the logo ≤ 512 KiB, the favicon
// ≤ 64 KiB). The format is detected from the bytes, never from a header:
// PNG for both assets, WebP for the logo only; SVG and everything else are
// refused (script risk). image.DecodeConfig on those bytes comes first: the
// declared width and height must be within the asset's bounds and their
// product within MaxPixels, so a decompression bomb (a small file with a
// huge declared size) is refused before any pixel buffer exists. Then the
// same bytes are decoded (never read again) under a per-upload deadline of
// DecodeDeadline and at most MaxConcurrentDecodes decodes per panel, and
// the image is encoded again as PNG: the stored bytes are the panel's
// encoding, so a payload appended to the upload is gone. A decode that
// passes the deadline answers branding_invalid; its goroutine keeps its
// semaphore slot until it ends (D50), so slow decodes never exceed the
// limit.

// Asset is a branding image.
type Asset string

// The branding assets.
const (
	AssetLogo    Asset = "logo"
	AssetFavicon Asset = "favicon"
)

// Bounds of D17, D32.
const (
	LogoMaxBytes         = 512 << 10
	FaviconMaxBytes      = 64 << 10
	LogoMaxSide          = 1024
	FaviconMaxSide       = 256
	MaxPixels            = 1 << 20
	DecodeDeadline       = 2 * time.Second
	MaxConcurrentDecodes = 2
)

// Limits returns the byte and side bounds of a; ok is false for an
// unknown asset.
func (a Asset) Limits() (maxBytes, maxSide int, ok bool) {
	switch a {
	case AssetLogo:
		return LogoMaxBytes, LogoMaxSide, true
	case AssetFavicon:
		return FaviconMaxBytes, FaviconMaxSide, true
	}
	return 0, 0, false
}

// SettingKey is the key name the asset's change records in
// admin:settings.update (D50).
func (a Asset) SettingKey() string { return "app." + string(a) }

// ErrBrandingInvalid refuses an upload that is not a bounded PNG (or WebP
// logo), or whose decode did not finish within the deadline.
var ErrBrandingInvalid = problem.New(apierrors.BrandingInvalid, "The image must be a PNG (or a WebP logo) within the size and dimension limits.")

// ErrBrandingNotFound answers an asset that is not set.
var ErrBrandingNotFound = problem.New(apierrors.NotFound, "No such branding image.")

type format int

const (
	formatUnknown format = iota
	formatPNG
	formatWebP
)

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

func sniff(b []byte) format {
	switch {
	case bytes.HasPrefix(b, pngMagic):
		return formatPNG
	case len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return formatWebP
	}
	return formatUnknown
}

// Decoder decodes and re-encodes branding uploads under the D32 bounds.
// The zero Decoder is not usable; NewDecoder builds one.
type Decoder struct {
	sem      chan struct{}
	deadline time.Duration
	// decode decodes the checked bytes (tests replace it to hold a slot).
	decode func(f format, b []byte) (image.Image, error)
}

// NewDecoder returns a decoder with MaxConcurrentDecodes slots and the
// DecodeDeadline.
func NewDecoder() *Decoder {
	return &Decoder{sem: make(chan struct{}, MaxConcurrentDecodes), deadline: DecodeDeadline, decode: decodeImage}
}

func decodeImage(f format, b []byte) (image.Image, error) {
	if f == formatWebP {
		return webp.Decode(bytes.NewReader(b))
	}
	return png.Decode(bytes.NewReader(b))
}

func decodeConfig(f format, b []byte) (image.Config, error) {
	if f == formatWebP {
		return webp.DecodeConfig(bytes.NewReader(b))
	}
	return png.DecodeConfig(bytes.NewReader(b))
}

// Encoded is a re-encoded branding image.
type Encoded struct {
	PNG           []byte
	Width, Height int
}

type decoded struct {
	png  []byte
	size image.Point
	err  error
}

// Process checks the upload b of asset a and returns its PNG re-encoding.
// Every refusal is ErrBrandingInvalid; a canceled ctx returns its error.
func (d *Decoder) Process(ctx context.Context, a Asset, b []byte) (Encoded, error) {
	maxBytes, maxSide, ok := a.Limits()
	if !ok || len(b) == 0 || len(b) > maxBytes {
		return Encoded{}, ErrBrandingInvalid
	}
	f := sniff(b)
	if f == formatUnknown || (f == formatWebP && a != AssetLogo) {
		return Encoded{}, ErrBrandingInvalid
	}
	cfg, err := decodeConfig(f, b)
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxSide || cfg.Height > maxSide ||
		int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return Encoded{}, ErrBrandingInvalid
	}
	select {
	case d.sem <- struct{}{}:
	case <-ctx.Done():
		return Encoded{}, ctx.Err()
	}
	done := make(chan decoded, 1)
	go func() {
		// The slot is released when the decode ends, not when the caller
		// gives up (D50).
		defer func() { <-d.sem }()
		done <- encode(d.decode(f, b))
	}()
	timer := time.NewTimer(d.deadline)
	defer timer.Stop()
	var res decoded
	select {
	case res = <-done:
	case <-timer.C:
		return Encoded{}, ErrBrandingInvalid
	case <-ctx.Done():
		return Encoded{}, ctx.Err()
	}
	if errors.Is(res.err, errEncode) {
		return Encoded{}, res.err
	}
	if res.err != nil || res.png == nil || res.size.X != cfg.Width || res.size.Y != cfg.Height {
		return Encoded{}, ErrBrandingInvalid
	}
	return Encoded{PNG: res.png, Width: cfg.Width, Height: cfg.Height}, nil
}

// errEncode marks a failed PNG encode (an internal error, not the
// upload's fault).
var errEncode = errors.New("admin: encode branding")

// encode re-encodes a decoded image as PNG inside the decode goroutine, so
// the slot and the deadline cover it too (TASK-0092 review N4); Process
// refuses an image whose size differs from the checked config.
func encode(img image.Image, err error) decoded {
	if err != nil || img == nil {
		return decoded{err: ErrBrandingInvalid}
	}
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, img); err != nil {
		return decoded{err: fmt.Errorf("%w: %w", errEncode, err)}
	}
	return decoded{png: out.Bytes(), size: img.Bounds().Size()}
}

// Branding stores and serves the branding images (platform.branding).
type Branding struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Recorder genactivity.Recorder
	Decoder  *Decoder
}

// Image is a stored branding image.
type Image struct {
	PNG       []byte
	SHA256    [32]byte
	UpdatedAt time.Time
}

// Get returns the stored image of a (ErrBrandingNotFound if unset).
func (b *Branding) Get(ctx context.Context, a Asset) (Image, error) {
	if _, _, ok := a.Limits(); !ok {
		return Image{}, ErrBrandingNotFound
	}
	row, err := store.New(b.Pool).GetBranding(ctx, string(a))
	if db.IsNoRows(err) {
		return Image{}, ErrBrandingNotFound
	}
	if err != nil {
		return Image{}, fmt.Errorf("admin: branding: %w", err)
	}
	img := Image{PNG: row.Png, UpdatedAt: row.UpdatedAt}
	copy(img.SHA256[:], row.Sha256)
	return img, nil
}

// Put decodes, re-encodes and stores the upload body of a and records
// admin:settings.update with the asset's key (D50) in the same
// transaction. base carries the actor, IP and user agent.
func (b *Branding) Put(ctx context.Context, base genactivity.Event, a Asset, body []byte) (Encoded, time.Time, error) {
	enc, err := b.Decoder.Process(ctx, a, body)
	if err != nil {
		return Encoded{}, time.Time{}, err
	}
	sum := sha256.Sum256(enc.PNG)
	now := b.Clock.Now()
	err = db.InTx(ctx, b.Pool, func(tx pgx.Tx) error {
		if err := store.New(tx).UpsertBranding(ctx, store.UpsertBrandingParams{
			Asset: string(a), Png: enc.PNG, Sha256: sum[:], Width: int32(enc.Width), Height: int32(enc.Height), //nolint:gosec // ≤ 1024
			UpdatedAt: now,
		}); err != nil {
			return fmt.Errorf("admin: store branding: %w", err)
		}
		return b.record(ctx, tx, base, a)
	})
	if err != nil {
		return Encoded{}, time.Time{}, err
	}
	return enc, now, nil
}

// Delete removes the image of a; removing an unset asset changes and
// records nothing (idempotent).
func (b *Branding) Delete(ctx context.Context, base genactivity.Event, a Asset) error {
	if _, _, ok := a.Limits(); !ok {
		return ErrBrandingNotFound
	}
	return db.InTx(ctx, b.Pool, func(tx pgx.Tx) error {
		n, err := store.New(tx).DeleteBranding(ctx, string(a))
		if err != nil {
			return fmt.Errorf("admin: delete branding: %w", err)
		}
		if n == 0 {
			return nil
		}
		return b.record(ctx, tx, base, a)
	})
}

func (b *Branding) record(ctx context.Context, tx pgx.Tx, base genactivity.Event, a Asset) error {
	if b.Recorder == nil {
		return errors.New("admin: no activity recorder wired")
	}
	props, err := genactivity.AdminSettingsUpdateProperties{Changed: []string{a.SettingKey()}}.Build()
	if err != nil {
		return err
	}
	ev := base
	ev.Name, ev.Properties, ev.Subjects = genactivity.AdminSettingsUpdate, props, nil
	return b.Recorder.Record(ctx, tx, ev)
}
