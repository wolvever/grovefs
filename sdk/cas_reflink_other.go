//go:build !darwin && !linux

package packfs

func reflinkFile(src, dst string) bool {
	return false
}
