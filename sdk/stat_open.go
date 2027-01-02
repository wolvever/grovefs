//go:build darwin || linux

package packfs

import (
	"errors"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// A deferred pack read checks the same descriptor twice per file. Keep
// the stat on the stack and use the same fields as identity on each OS.
func (v *item) checkOpenFile(f *os.File) error {
	var st unix.Stat_t
	for {
		err := unix.Fstat(int(f.Fd()), &st)
		runtime.KeepAlive(f)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	dev := uint64(st.Dev)
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		dev = uint64(uint32(st.Dev))
	}
	id := [5]uint64{dev, uint64(st.Ino), uint64(st.Ctim.Sec), uint64(st.Ctim.Nsec)}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size != v.Size || st.Mtim.Nano() != v.modified ||
		id != v.identity || (st.Mode&0111 != 0) != v.Executable {
		return errors.New("source changed during scan")
	}
	return nil
}
