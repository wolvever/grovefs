//go:build !darwin

package store

import "os"

func syncBeforeFlush(f *os.File) error { return f.Sync() }
