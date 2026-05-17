//go:build linux

package workspace

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestExt4FormatterRoundTrip formats a sparse disk, mounts it, and verifies
// the beacon is present. Requires root + mkfs.ext4 + mount; skipped otherwise.
func TestExt4FormatterRoundTrip(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("ext4 formatter requires root for loop mount")
	}
	if _, err := exec.LookPath("mkfs.ext4"); err != nil {
		t.Skipf("mkfs.ext4 not available: %v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "ws.ext4")
	f := &Ext4Formatter{}
	beacon := []byte(`{"workspace_id":"test","schema_version":1}`)
	if err := f.Format(path, 16<<20, beacon); err != nil { // 16 MiB minimal
		t.Fatalf("Format: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("disk missing: %v", err)
	}

	mountDir := t.TempDir()
	if out, err := exec.Command("mount", "-o", "loop", path, mountDir).CombinedOutput(); err != nil {
		t.Fatalf("mount: %v: %s", err, string(out))
	}
	t.Cleanup(func() { exec.Command("umount", mountDir).Run() })

	got, err := os.ReadFile(filepath.Join(mountDir, ".pyro", "workspace.json"))
	if err != nil {
		t.Fatalf("read beacon: %v", err)
	}
	if string(got) != string(beacon) {
		t.Fatalf("beacon mismatch: got=%s", string(got))
	}

	if n, err := f.AllocatedBytes(path); err != nil || n <= 0 {
		t.Fatalf("AllocatedBytes: n=%d err=%v", n, err)
	}
}

func TestExt4FormatterStubOnNonLinux(t *testing.T) {
	// On Linux build this is a no-op test. The non-Linux build has a parallel
	// test below in ext4_other_test.go.
	_ = errors.New
}
