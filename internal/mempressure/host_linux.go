//go:build linux

package mempressure

import "os"

// Host reads this computer's memory pressure.
func Host() (Reading, error) { return readLinux(os.DirFS("/")) }
