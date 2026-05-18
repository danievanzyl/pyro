//go:build !linux

package workspace

import "errors"

// ErrUnsupportedPlatform is returned by Ext4Formatter on non-Linux hosts.
// Workspaces require ext4 + loop mount; macOS dev builds use a stub.
var ErrUnsupportedPlatform = errors.New("ext4 DiskFormatter only supported on Linux")

// Ext4Formatter on non-Linux platforms is a stub that always errors. Used to
// keep cmd/server compiling on darwin/dev hosts.
type Ext4Formatter struct{}

// NewExt4Formatter returns a stub DiskFormatter on non-Linux.
func NewExt4Formatter() DiskFormatter { return &Ext4Formatter{} }

func (f *Ext4Formatter) Format(path string, sizeBytes int64, beacon []byte) error {
	return ErrUnsupportedPlatform
}

func (f *Ext4Formatter) AllocatedBytes(path string) (int64, error) {
	return 0, ErrUnsupportedPlatform
}

func (f *Ext4Formatter) FsckPreen(path string) (FsckResult, error) {
	return FsckResult{}, ErrUnsupportedPlatform
}

func (f *Ext4Formatter) FsckRepair(path string) (FsckResult, error) {
	return FsckResult{}, ErrUnsupportedPlatform
}
