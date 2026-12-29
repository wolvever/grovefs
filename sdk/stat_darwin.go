//go:build darwin

package packfs

import (
	"os"
	"syscall"
)

func identity(info os.FileInfo) (out [5]uint64) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return
	}
	out[0] = uint64(uint32(st.Dev))
	out[1] = st.Ino
	out[2] = uint64(st.Ctimespec.Sec)
	out[3] = uint64(st.Ctimespec.Nsec)
	return
}
