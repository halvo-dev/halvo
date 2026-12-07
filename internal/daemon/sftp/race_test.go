//go:build linux || darwin

package sftp

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pkg/sftp"
)

// slowGet serves every read handle with a ReaderAt that sleeps, so the
// eight pkg/sftp read/write workers are busy.
type slowGet struct{}

type slowReader struct{}

func (slowReader) ReadAt(p []byte, off int64) (int, error) {
	time.Sleep(30 * time.Millisecond) //nolint:forbidigo // the bubble's fake clock keeps a pkg/sftp worker busy; synctest.Sleep's Wait is not allowed there
	if off > 0 {
		return 0, io.EOF
	}
	return copy(p, "x"), io.EOF
}

func (slowGet) Fileread(*sftp.Request) (io.ReaderAt, error) { return slowReader{}, nil }

// TASK-0022 review B1 (run with -race): a READ for the next, predictable
// handle sent BEFORE the OPEN that creates it, while the rw workers are
// busy, must not race with pkg/sftp's setup of that handle. The framer
// delivers an OPEN only after every earlier packet was answered and holds
// every later packet until the OPEN is answered.
func TestReadBeforeOpenDoesNotRace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		id := func(n uint32) []byte { return binary.BigEndian.AppendUint32(nil, n) }
		str := func(s string) []byte { return append(binary.BigEndian.AppendUint32(nil, uint32(len(s))), s...) } //nolint:gosec // short
		open := func(n uint32, p string) []byte {
			b := append(id(n), str(p)...)
			return frame(3, append(b, 0, 0, 0, 1, 0, 0, 0, 0)) // READ, no attrs
		}
		read := func(n uint32, handle string) []byte {
			b := append(id(n), str(handle)...)
			b = binary.BigEndian.AppendUint64(b, 0)
			return frame(5, binary.BigEndian.AppendUint32(b, 16))
		}
		for i := 0; i < 20; i++ {
			var in bytes.Buffer
			in.Write(frame(1, []byte{0, 0, 0, 3}))
			in.Write(open(1, "/slow")) // handle "1"
			for k := uint32(0); k < 9; k++ {
				in.Write(read(10+k, "1")) // keep every rw worker busy
			}
			in.Write(read(30, "2")) // the handle the next OPEN will get
			in.Write(open(31, "/x"))
			ss := testSession(t, h.srv, h)
			ch := &memChannel{r: &in}
			rs := sftp.NewRequestServer(newFramer(ss, ch), sftp.Handlers{FileGet: slowGet{}, FilePut: &handlers{ss}, FileCmd: &handlers{ss}, FileList: &handlers{ss}})
			_ = rs.Serve()
			ss.close(errClientClosed)
		}
	})
}
