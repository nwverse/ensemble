//go:build !unix

package main

// checkDataOwner has no POSIX owner to compare on this platform.
func checkDataOwner(string) error { return nil }
