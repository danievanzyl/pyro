//go:build !linux

package main

import "errors"

var errUnsupportedPlatform = errors.New("mount not supported on this platform")

func mountWorkspacePlatform(device, mountPoint string) error {
	return errUnsupportedPlatform
}

func unmountWorkspacePlatform(mountPoint string) error {
	return errUnsupportedPlatform
}

// syncFsPlatform is a no-op on non-Linux — tests run on darwin and don't
// need the real sync(2). The agent doesn't ship for non-Linux in production.
func syncFsPlatform() {}

// fuserKillPlatform is a no-op on non-Linux. The real impl in
// workspace_linux.go invokes `fuser -km`.
func fuserKillPlatform(mountPoint string) error { return nil }
