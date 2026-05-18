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
