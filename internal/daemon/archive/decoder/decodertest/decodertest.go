//go:build linux || darwin

// Package decodertest runs the decoder of the archive helper without its
// process, so that tests of 7z and rar run everywhere. Only tests may import
// it: the daemon never decodes these formats itself.
package decodertest

import (
	"context"
	"io"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/archive/decoder"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// InProcess is an archive.Helper in a goroutine.
type InProcess struct{}

type stream struct {
	*io.PipeReader
	done chan struct{}
}

// Decode implements archive.Helper.
func (InProcess) Decode(_ context.Context, src *fs.Reader) (io.ReadCloser, error) {
	r, w := io.Pipe()
	s := stream{r, make(chan struct{})}
	go func() {
		defer close(s.done)
		if code := decoder.Run(src, src.Stat().Size, w); code != 0 {
			_ = w.CloseWithError(archive.HelperError(code))
			return
		}
		_ = w.Close()
	}()
	return s, nil
}

func (s stream) Close() error {
	err := s.PipeReader.Close()
	<-s.done
	return err
}
