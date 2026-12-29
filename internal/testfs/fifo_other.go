//go:build !unix

package testfs

func FIFO(string) bool { return false }
