//go:build unix

// Package testfs builds filesystem fixtures for tests.
package testfs

import "golang.org/x/sys/unix"

func FIFO(name string) bool { return unix.Mkfifo(name, 0600) == nil }
