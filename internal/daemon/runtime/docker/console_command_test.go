package docker

import (
	"context"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

func TestConsoleInputBytesPartialTimeoutAndFullWrite(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "full", true: "partial"}[partial], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				writer, reader := net.Pipe()
				defer func() { _ = writer.Close(); _ = reader.Close() }()
				a := &attachment{conn: writer}
				done := make(chan error, 1)
				go func() {
					if partial {
						var b [1]byte
						_, err := io.ReadFull(reader, b[:])
						done <- err
					} else {
						b := make([]byte, 5)
						_, err := io.ReadFull(reader, b)
						done <- err
					}
				}()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				n, err := a.InputBytes(ctx, "line")
				if partial {
					if n != 1 || err == nil {
						t.Fatalf("partial %d %v", n, err)
					}
				} else if n != 5 || err != nil {
					t.Fatalf("full %d %v", n, err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}
