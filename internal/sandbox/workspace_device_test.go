package sandbox

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/danievanzyl/pyro/internal/protocol"
	"github.com/danievanzyl/pyro/internal/store"
)

// attachDeviceSeenByAgent runs AttachWorkspaceInVM against a fake agent behind
// the sandbox's vsock UDS and returns the device the agent was told to mount.
func attachDeviceSeenByAgent(t *testing.T, withScratch bool) string {
	t.Helper()
	m, _ := newTestManager(t)
	// Unix socket paths are short on Linux and macOS, so avoid t.TempDir().
	dir, err := os.MkdirTemp("/tmp", "pyro-dev-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if withScratch {
		if err := os.WriteFile(filepath.Join(dir, "scratch.ext4"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "vsock.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	seen := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 64)
		conn.Read(buf) // "CONNECT <port>\n"
		conn.Write([]byte("OK 1\n"))
		env, err := protocol.ReadMessage(conn)
		if err != nil {
			return
		}
		req, _ := protocol.DecodePayload[protocol.AttachWorkspaceRequest](env)
		seen <- req.Device
		protocol.WriteMessage(conn, &protocol.Envelope{
			Type:    protocol.TypeAttachWorkspaceResponse,
			Payload: &protocol.AttachWorkspaceResponse{BeaconWorkspaceID: "ws-1"},
		})
	}()

	m.active["sb-1"] = &vmHandle{sandbox: &store.Sandbox{ID: "sb-1", VsockCID: 7, StateDir: dir}, cancel: func() {}}
	if _, err := m.AttachWorkspaceInVM(t.Context(), "sb-1", "/workspace", "ws-1"); err != nil {
		t.Fatalf("AttachWorkspaceInVM: %v", err)
	}
	return <-seen
}

func TestAttachWorkspaceMountsWorkspaceDriveNotScratch(t *testing.T) {
	// Drive order is rootfs, scratch, workspace (buildDrivesJSON).
	if got := attachDeviceSeenByAgent(t, true); got != "/dev/vdc" {
		t.Errorf("with scratch: device = %q, want /dev/vdc (/dev/vdb is scratch)", got)
	}
	if got := attachDeviceSeenByAgent(t, false); got != "/dev/vdb" {
		t.Errorf("without scratch: device = %q, want /dev/vdb", got)
	}
}
