//go:build darwin

package fs

import (
	"os"

	"golang.org/x/sys/unix"
)

func (r *Root) ProjectID() (uint32, error) { return 0, nil }
func projectOf(*os.File) (uint32, error)   { return 0, nil }
func syncCopyFS(dir *os.File) error        { return dir.Sync() }
func assignProject(*os.File, uint32) error { return ErrUnsupported }
func (r *Root) projectQuotaHit(int64) bool { return false }

func openTreeFile(dir *os.File, name string, expected unix.Stat_t) (*os.File, error) {
	pre, err := openAt(int(dir.Fd()), name, unix.O_EVTONLY, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = pre.Close() }()
	var st unix.Stat_t
	if err = unix.Fstat(int(pre.Fd()), &st); err != nil {
		return nil, err
	}
	if st.Dev != expected.Dev || st.Ino != expected.Ino || (st.Mode&unix.S_IFMT != unix.S_IFREG && st.Mode&unix.S_IFMT != unix.S_IFDIR) {
		return nil, ErrBusy
	}
	f, err := openAt(int(dir.Fd()), name, unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	if err = unix.Fstat(int(f.Fd()), &st); err != nil || st.Dev != expected.Dev || st.Ino != expected.Ino {
		_ = f.Close()
		if err == nil {
			err = ErrBusy
		}
		return nil, err
	}
	return f, nil
}
