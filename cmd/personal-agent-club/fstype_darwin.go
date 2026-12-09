//go:build darwin

package main

import "syscall"

// statFSType names the file system holding path (statfs(2) f_fstypename: apfs, hfs, nfs, smbfs, macfuse, ...).
func statFSType(path string) (string, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return "", err
	}
	b := make([]byte, 0, len(st.Fstypename))
	for _, c := range st.Fstypename {
		if c == 0 {
			break
		}
		b = append(b, byte(c))
	}
	return string(b), nil
}
