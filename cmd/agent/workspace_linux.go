//go:build linux

package main

import (
	"os/exec"
	"syscall"
)

// mountWorkspacePlatform mounts an ext4 block device at mountPoint.
func mountWorkspacePlatform(device, mountPoint string) error {
	return syscall.Mount(device, mountPoint, "ext4", 0, "")
}

// unmountWorkspacePlatform performs a plain umount. The slice-7 sequence
// (sync + EBUSY retry with fuser -km) lives in detachSequence; this stays
// the low-level primitive so detachSequence can layer retries on top.
func unmountWorkspacePlatform(mountPoint string) error {
	return syscall.Unmount(mountPoint, 0)
}

// syncFsPlatform calls sync(2) before unmount to flush dirty pages.
func syncFsPlatform() { syscall.Sync() }

// fuserKillPlatform invokes `fuser -km <mountPoint>` to send SIGKILL to
// every process with an open fd or cwd under the mount point. fuser exits
// non-zero when no processes match; we treat all errors as advisory.
func fuserKillPlatform(mountPoint string) error {
	return exec.Command("fuser", "-km", mountPoint).Run()
}
