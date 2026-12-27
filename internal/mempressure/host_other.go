//go:build !linux && !darwin

package mempressure

// Host is not implemented on this platform.
func Host() (Reading, error) { return Reading{}, ErrUnavailable }
