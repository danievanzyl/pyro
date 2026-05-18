//go:build linux

package main

import "syscall"

// mountWorkspacePlatform mounts an ext4 block device at mountPoint.
func mountWorkspacePlatform(device, mountPoint string) error {
	return syscall.Mount(device, mountPoint, "ext4", 0, "")
}

// unmountWorkspacePlatform performs a plain umount. Slice 7 adds the
// sync + fstrim + EBUSY retry sequence.
func unmountWorkspacePlatform(mountPoint string) error {
	return syscall.Unmount(mountPoint, 0)
}
