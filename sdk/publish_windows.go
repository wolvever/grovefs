package packfs

import (
	"os"

	"golang.org/x/sys/windows"
)

// MoveFile refuses an existing destination and also works on volumes
// that do not support hard links. The temporary file is in the same directory.
func publishNew(temp, dst string) error {
	from, err := windows.UTF16PtrFromString(temp)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	if err := windows.MoveFile(from, to); err != nil {
		return &os.LinkError{Op: "rename", Old: temp, New: dst, Err: err}
	}
	return nil
}
