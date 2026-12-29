//go:build darwin

package packfs

import "golang.org/x/sys/unix"

func reflinkFile(src, dst string) bool {
	return unix.Clonefile(src, dst, 0) == nil
}
