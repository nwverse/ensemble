//go:build !linux && !darwin

package main

import "errors"

// statFSType is not implemented on this platform.
func statFSType(string) (string, error) {
	return "", errors.New("file system type detection is only implemented on Linux and macOS")
}
