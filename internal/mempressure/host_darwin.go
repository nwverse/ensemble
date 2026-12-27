//go:build darwin

package mempressure

import "syscall"

// Host reads this computer's memory pressure.
func Host() (Reading, error) {
	return readNative(syscall.SysctlUint32("kern.memorystatus_vm_pressure_level"))
}
