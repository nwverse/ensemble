//go:build linux

package main

import (
	"fmt"
	"syscall"
)

// Linux statfs(2) f_type magic numbers (linux/magic.h and the file systems' own headers).
var linuxFSNames = map[uint32]string{
	0xEF53:     "ext4",
	0x58465342: "xfs",
	0x9123683E: "btrfs",
	0x2FC12FC1: "zfs",
	0x01021994: "tmpfs",
	0x794C7630: "overlay",
	0xF2F52010: "f2fs",
	0x3153464A: "jfs",
	0x52654973: "reiserfs",
	0x4D44:     "vfat",
	0x2011BAB0: "exfat",
	0x5346544E: "ntfs",
	0x6969:     "nfs",
	0x517B:     "smb",
	0xFF534D42: "cifs",
	0xFE534D42: "smb2",
	0x65735546: "fuse",
	0x5346414F: "afs",
	0x00C36400: "ceph",
	0x01021997: "9p",
	0x6A656A63: "virtiofs",
	0x47504653: "gpfs",
	0x0BD00BD0: "lustre",
}

// statFSType names the file system holding path.
func statFSType(path string) (string, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return "", err
	}
	// f_type is a 32-bit magic number on every architecture (int32, int64 or uint32 by GOARCH).
	magic := uint32(st.Type)
	if name, ok := linuxFSNames[magic]; ok {
		return name, nil
	}
	return fmt.Sprintf("0x%x", magic), nil
}
