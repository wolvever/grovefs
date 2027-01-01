package store

import (
	"errors"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// Send immutable data and directory updates to the filesystem first.
// SyncDir still requests a full device flush before returning success.
func syncBeforeFlush(f *os.File) error {
	for {
		err := unix.Fsync(int(f.Fd()))
		runtime.KeepAlive(f)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
