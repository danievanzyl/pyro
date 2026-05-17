//go:build linux

package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// Ext4Formatter is the host-side ext4 DiskFormatter. Requires the
// `mkfs.ext4` and `mount`/`umount` utilities and CAP_SYS_ADMIN.
type Ext4Formatter struct{}

// NewExt4Formatter returns a real ext4-backed DiskFormatter.
func NewExt4Formatter() DiskFormatter { return &Ext4Formatter{} }

// Format creates a sparse file, formats it ext4, loop-mounts it, writes the
// reserved /.pyro/workspace.json beacon, and unmounts.
func (f *Ext4Formatter) Format(path string, sizeBytes int64, beacon []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("mkdir parent: %w", err)
	}

	fh, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create disk file: %w", err)
	}
	if err := fh.Truncate(sizeBytes); err != nil {
		fh.Close()
		os.Remove(path)
		return fmt.Errorf("truncate: %w", err)
	}
	fh.Close()

	if out, err := exec.Command("mkfs.ext4", "-q", "-F", "-m", "0", path).CombinedOutput(); err != nil {
		os.Remove(path)
		return fmt.Errorf("mkfs.ext4: %w: %s", err, string(out))
	}

	mountDir, err := os.MkdirTemp("", "pyro-ws-format-")
	if err != nil {
		os.Remove(path)
		return fmt.Errorf("mount tempdir: %w", err)
	}
	defer os.RemoveAll(mountDir)

	if out, err := exec.Command("mount", "-o", "loop", path, mountDir).CombinedOutput(); err != nil {
		os.Remove(path)
		return fmt.Errorf("mount: %w: %s", err, string(out))
	}
	beaconDir := filepath.Join(mountDir, ".pyro")
	if err := os.MkdirAll(beaconDir, 0o755); err != nil {
		exec.Command("umount", mountDir).Run()
		os.Remove(path)
		return fmt.Errorf("mkdir beacon: %w", err)
	}
	beaconPath := filepath.Join(beaconDir, "workspace.json")
	if err := os.WriteFile(beaconPath, beacon, 0o444); err != nil {
		exec.Command("umount", mountDir).Run()
		os.Remove(path)
		return fmt.Errorf("write beacon: %w", err)
	}
	if out, err := exec.Command("umount", mountDir).CombinedOutput(); err != nil {
		os.Remove(path)
		return fmt.Errorf("umount: %w: %s", err, string(out))
	}
	return nil
}

// AllocatedBytes reads st_blocks for the disk file. Sparse-aware.
func (f *Ext4Formatter) AllocatedBytes(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Blocks * 512, nil
	}
	return fi.Size(), nil
}
