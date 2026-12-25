package binaries

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

func answer(code int, body io.Reader) (*http.Response, error) {
	return &http.Response{StatusCode: code, Body: io.NopCloser(body)}, nil
}

// hanging sends its first bytes and then nothing until the request ends.
func hanging(ctx context.Context) io.Reader {
	return io.MultiReader(bytes.NewReader([]byte("par")), readerFunc(func([]byte) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	}))
}

func TestDownloadRetries(t *testing.T) {
	reset := errors.New("connection reset")
	good := func(*http.Request) (*http.Response, error) { return answer(200, bytes.NewReader([]byte("archive"))) }
	status := func(code int) sender {
		return func(*http.Request) (*http.Response, error) { return answer(code, http.NoBody) }
	}
	broken := func(*http.Request) (*http.Response, error) { return nil, reset }
	stalls := func(r *http.Request) (*http.Response, error) { return answer(200, hanging(r.Context())) }
	cut := func(*http.Request) (*http.Response, error) {
		return answer(200, io.MultiReader(bytes.NewReader([]byte("arch")), readerFunc(func([]byte) (int, error) { return 0, io.ErrUnexpectedEOF })))
	}
	blocked := func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("dial: %w", safehttp.ErrBlockedAddress)
	}
	for _, tc := range []struct {
		name  string
		steps []sender
		calls int
		want  error // nil: the archive arrives
	}{
		{"first try", []sender{good}, 1, nil},
		{"connection error", []sender{broken, good}, 2, nil},
		{"cut body", []sender{cut, good}, 2, nil},
		{"stalled body", []sender{stalls, good}, 2, nil},
		{"server errors", []sender{status(503), status(429), status(500), good}, 4, nil},
		{"always broken", []sender{broken, broken, broken, broken, good}, downloadAttempts, reset},
		{"always stalled", []sender{stalls, stalls, stalls, stalls, good}, downloadAttempts, errStalled},
		{"not found", []sender{status(404), good}, 1, errPermanent},
		{"blocked address", []sender{blocked, good}, 1, safehttp.ErrBlockedAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				data, err := download(t.Context(), (func(r *http.Request) (*http.Response, error) {
					calls++
					return tc.steps[calls-1](r)
				}), "https://example.test/a.zip")
				if calls != tc.calls || !errors.Is(err, tc.want) {
					t.Fatalf("%d calls, error %v; want %d, %v", calls, err, tc.calls, tc.want)
				}
				if tc.want == nil && string(data) != "archive" {
					t.Fatalf("got %q", data)
				}
			})
		})
	}
}

// A slow transfer that keeps moving is not a stall.
func TestDownloadSlowButSteady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls, sent := 0, 0
		data, err := download(t.Context(), (func(r *http.Request) (*http.Response, error) {
			calls++
			return answer(200, readerFunc(func(p []byte) (int, error) {
				if sent == 10 {
					return 0, io.EOF
				}
				select {
				case <-r.Context().Done():
					return 0, r.Context().Err()
				case <-time.After(stallTimeout - time.Second):
				}
				sent++
				p[0] = 'x'
				return 1, nil
			}))
		}), "https://example.test/a.zip")
		if err != nil || calls != 1 || string(data) != "xxxxxxxxxx" {
			t.Fatalf("%q after %d calls: %v", data, calls, err)
		}
	})
}

func TestDownloadStopsWithContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		calls := 0
		_, err := download(ctx, (func(r *http.Request) (*http.Response, error) {
			calls++
			return answer(200, hanging(r.Context()))
		}), "https://example.test/a.zip")
		if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
			t.Fatalf("%d calls: %v", calls, err)
		}
	})
}
