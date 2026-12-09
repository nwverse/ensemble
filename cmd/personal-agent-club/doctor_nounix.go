//go:build !unix

package main

import "os"

// lstatOwner has no POSIX owner on this platform.
func lstatOwner(path string) (os.FileInfo, uint32, bool, error) {
	fi, err := os.Lstat(path)
	return fi, 0, false, err
}

func currentEUID() (uint32, bool) { return 0, false }
