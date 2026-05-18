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

// FsckPreen runs the non-destructive ext4 check (`e2fsck -n -f`). e2fsck exit
// codes (manpage): 0 = no errors, 1 = errors corrected, 2 = errors corrected
// but reboot recommended, 4 = errors left uncorrected, 8 = operational error,
// 16 = usage error, 32 = cancelled, 128 = shared lib error. With `-n` no
// errors are corrected, so any non-zero exit code (except 0) here means the
// disk is dirty. Code 4 specifically signals "would need destructive repair";
// we conservatively classify any non-0 exit as WouldNeedDestructive=true so
// the host marks needs_repair and surfaces request_repair.
func (f *Ext4Formatter) FsckPreen(path string) (FsckResult, error) {
	cmd := exec.Command("e2fsck", "-n", "-f", path)
	out, err := cmd.CombinedOutput()
	output := string(out)
	if err == nil {
		return FsckResult{OK: true, Output: output}, nil
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		code := exitErr.ExitCode()
		// Codes 1-7 are "filesystem issues" categories. 8+ are tool failures.
		if code >= 1 && code <= 7 {
			return FsckResult{OK: false, WouldNeedDestructive: true, Output: output}, nil
		}
		return FsckResult{Output: output}, fmt.Errorf("e2fsck preen exit=%d: %s", code, output)
	}
	return FsckResult{Output: output}, fmt.Errorf("e2fsck preen: %w", err)
}

// FsckRepair runs the destructive ext4 repair (`e2fsck -y -f`). Same exit-code
// table as FsckPreen but with -y the tool answers "yes" to every prompt. Codes
// 0-2 are success (clean or corrected); 4+ means errors left uncorrected →
// OK=false. 8+ is a tool failure → propagate as Go error.
func (f *Ext4Formatter) FsckRepair(path string) (FsckResult, error) {
	cmd := exec.Command("e2fsck", "-y", "-f", path)
	out, err := cmd.CombinedOutput()
	output := string(out)
	if err == nil {
		return FsckResult{OK: true, Output: output}, nil
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		code := exitErr.ExitCode()
		if code >= 0 && code <= 2 {
			return FsckResult{OK: true, Output: output}, nil
		}
		if code >= 3 && code <= 7 {
			return FsckResult{OK: false, Output: output}, nil
		}
		return FsckResult{Output: output}, fmt.Errorf("e2fsck repair exit=%d: %s", code, output)
	}
	return FsckResult{Output: output}, fmt.Errorf("e2fsck repair: %w", err)
}
