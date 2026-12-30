//go:build !windows

package packfs

import "os"

// Link fails if another writer created dst during the download.
func publishNew(temp, dst string) error {
	return os.Link(temp, dst)
}
