package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/danievanzyl/pyro/internal/protocol"
)

// fakeConn satisfies net.Conn using paired in-memory buffers. Tests write
// requests into `in` and read agent responses out of `out`.
type fakeConn struct {
	in  *bytes.Buffer
	out *bytes.Buffer
}

func (c *fakeConn) Read(b []byte) (int, error)         { return c.in.Read(b) }
func (c *fakeConn) Write(b []byte) (int, error)        { return c.out.Write(b) }
func (c *fakeConn) Close() error                       { return nil }
func (c *fakeConn) LocalAddr() net.Addr                { return fakeAddr{} }
func (c *fakeConn) RemoteAddr() net.Addr               { return fakeAddr{} }
func (c *fakeConn) SetDeadline(t time.Time) error      { return nil }
func (c *fakeConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *fakeConn) SetWriteDeadline(t time.Time) error { return nil }

type fakeAddr struct{}

func (fakeAddr) Network() string { return "fake" }
func (fakeAddr) String() string  { return "fake" }

// stubMounts swaps in test-friendly mount/unmount functions that record
// what they're asked to do and write the beacon file when mounting.
type stubMounts struct {
	mu          sync.Mutex
	mountCalls  []string
	umountCalls []string
	mountErr    error
	umountErr   error
	onMount     func(device, mountPoint string) error
}

func (s *stubMounts) mount(device, mountPoint string) error {
	s.mu.Lock()
	s.mountCalls = append(s.mountCalls, device+"->"+mountPoint)
	s.mu.Unlock()
	if s.onMount != nil {
		if err := s.onMount(device, mountPoint); err != nil {
			return err
		}
	}
	return s.mountErr
}

func (s *stubMounts) umount(mountPoint string) error {
	s.mu.Lock()
	s.umountCalls = append(s.umountCalls, mountPoint)
	s.mu.Unlock()
	return s.umountErr
}

func withStubMounts(t *testing.T, s *stubMounts) {
	t.Helper()
	prevM, prevU := mountWorkspace, unmountWorkspace
	mountWorkspace = s.mount
	unmountWorkspace = s.umount
	t.Cleanup(func() {
		mountWorkspace = prevM
		unmountWorkspace = prevU
	})
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// driveConn writes an envelope into the fake conn's input buffer and returns
// the agent's response envelope.
func driveConn(t *testing.T, fn func(net.Conn, *protocol.Envelope, *slog.Logger), env *protocol.Envelope) *protocol.Envelope {
	t.Helper()
	var in, out bytes.Buffer
	if err := protocol.WriteMessage(&in, env); err != nil {
		t.Fatal(err)
	}
	conn := &fakeConn{in: &in, out: &out}
	// Re-read what we wrote into `in` so handler gets the envelope.
	msg, err := protocol.ReadMessage(&in)
	if err != nil {
		t.Fatal(err)
	}
	fn(conn, msg, discardLogger())
	resp, err := protocol.ReadMessage(&out)
	if err != nil {
		t.Fatalf("read agent response: %v", err)
	}
	return resp
}

func TestAttachWorkspace_ExistingMountpoint_BeaconRead(t *testing.T) {
	mountDir := t.TempDir()
	beaconID := "ws-1234"

	stub := &stubMounts{
		onMount: func(_, mp string) error {
			if mp != mountDir {
				t.Errorf("mount called with %q, want %q", mp, mountDir)
			}
			// Simulate the disk being mounted by dropping a beacon file
			// into the (already-existing) mount-point directory.
			if err := os.MkdirAll(filepath.Join(mp, ".pyro"), 0o755); err != nil {
				return err
			}
			data, _ := json.Marshal(map[string]any{"workspace_id": beaconID})
			return os.WriteFile(filepath.Join(mp, beaconRelativePath), data, 0o644)
		},
	}
	withStubMounts(t, stub)

	resp := driveConn(t, handleAttachWorkspace, &protocol.Envelope{
		Type: protocol.TypeAttachWorkspaceRequest,
		Payload: &protocol.AttachWorkspaceRequest{
			Device: "/dev/vdb", MountPoint: mountDir, ExpectedWorkspaceID: beaconID,
		},
	})

	if resp.Type != protocol.TypeAttachWorkspaceResponse {
		t.Fatalf("type=%q, want %q", resp.Type, protocol.TypeAttachWorkspaceResponse)
	}
	out, err := protocol.DecodePayload[protocol.AttachWorkspaceResponse](resp)
	if err != nil {
		t.Fatal(err)
	}
	if out.BeaconWorkspaceID != beaconID {
		t.Errorf("beacon = %q, want %q", out.BeaconWorkspaceID, beaconID)
	}
	if out.CreatedMountpoint {
		t.Errorf("CreatedMountpoint=true, want false (directory pre-existed)")
	}
	if len(stub.mountCalls) != 1 {
		t.Errorf("mount calls=%d, want 1", len(stub.mountCalls))
	}
}

func TestAttachWorkspace_MissingMountpointTriggersFallback(t *testing.T) {
	parent := t.TempDir()
	mountDir := filepath.Join(parent, "workspace") // doesn't exist yet

	stub := &stubMounts{
		onMount: func(_, mp string) error {
			data, _ := json.Marshal(map[string]any{"workspace_id": "ws-X"})
			_ = os.MkdirAll(filepath.Join(mp, ".pyro"), 0o755)
			return os.WriteFile(filepath.Join(mp, beaconRelativePath), data, 0o644)
		},
	}
	withStubMounts(t, stub)

	resp := driveConn(t, handleAttachWorkspace, &protocol.Envelope{
		Type: protocol.TypeAttachWorkspaceRequest,
		Payload: &protocol.AttachWorkspaceRequest{
			Device: "/dev/vdb", MountPoint: mountDir, ExpectedWorkspaceID: "ws-X",
		},
	})

	out, err := protocol.DecodePayload[protocol.AttachWorkspaceResponse](resp)
	if err != nil {
		t.Fatalf("decode: %v (type=%s)", err, resp.Type)
	}
	if !out.CreatedMountpoint {
		t.Errorf("CreatedMountpoint=false, want true (mkdir fallback fired)")
	}
	if out.BeaconWorkspaceID != "ws-X" {
		t.Errorf("beacon = %q, want ws-X", out.BeaconWorkspaceID)
	}
	if _, err := os.Stat(mountDir); err != nil {
		t.Errorf("mount dir not created: %v", err)
	}
}

func TestAttachWorkspace_MissingBeaconReturnsEmptyID(t *testing.T) {
	mountDir := t.TempDir()
	// No beacon file written — simulates a disk swap or stale fs.
	stub := &stubMounts{}
	withStubMounts(t, stub)

	resp := driveConn(t, handleAttachWorkspace, &protocol.Envelope{
		Type: protocol.TypeAttachWorkspaceRequest,
		Payload: &protocol.AttachWorkspaceRequest{
			Device: "/dev/vdb", MountPoint: mountDir, ExpectedWorkspaceID: "ws-A",
		},
	})

	if resp.Type != protocol.TypeAttachWorkspaceResponse {
		t.Fatalf("type=%q, want %q", resp.Type, protocol.TypeAttachWorkspaceResponse)
	}
	out, _ := protocol.DecodePayload[protocol.AttachWorkspaceResponse](resp)
	if out.BeaconWorkspaceID != "" {
		t.Errorf("beacon = %q, want empty (file missing)", out.BeaconWorkspaceID)
	}
}

func TestAttachWorkspace_MountFailureReturnsError(t *testing.T) {
	mountDir := t.TempDir()
	stub := &stubMounts{mountErr: errStub("mount kaboom")}
	withStubMounts(t, stub)

	resp := driveConn(t, handleAttachWorkspace, &protocol.Envelope{
		Type: protocol.TypeAttachWorkspaceRequest,
		Payload: &protocol.AttachWorkspaceRequest{
			Device: "/dev/vdb", MountPoint: mountDir, ExpectedWorkspaceID: "ws",
		},
	})

	if resp.Type != protocol.TypeError {
		t.Fatalf("type=%q, want %q", resp.Type, protocol.TypeError)
	}
}

func TestAttachWorkspace_MissingFields(t *testing.T) {
	stub := &stubMounts{}
	withStubMounts(t, stub)

	resp := driveConn(t, handleAttachWorkspace, &protocol.Envelope{
		Type:    protocol.TypeAttachWorkspaceRequest,
		Payload: &protocol.AttachWorkspaceRequest{}, // both fields blank
	})

	if resp.Type != protocol.TypeError {
		t.Fatalf("type=%q, want error", resp.Type)
	}
	if len(stub.mountCalls) != 0 {
		t.Errorf("mount was called despite invalid request")
	}
}

func TestDetachWorkspace_Success(t *testing.T) {
	stub := &stubMounts{}
	withStubMounts(t, stub)

	resp := driveConn(t, handleDetachWorkspace, &protocol.Envelope{
		Type:    protocol.TypeDetachWorkspaceRequest,
		Payload: &protocol.DetachWorkspaceRequest{MountPoint: "/workspace"},
	})

	if resp.Type != protocol.TypeDetachWorkspaceResponse {
		t.Fatalf("type=%q, want %q", resp.Type, protocol.TypeDetachWorkspaceResponse)
	}
	if len(stub.umountCalls) != 1 || stub.umountCalls[0] != "/workspace" {
		t.Errorf("umount calls = %v", stub.umountCalls)
	}
}

func TestDetachWorkspace_UmountFailureReturnsError(t *testing.T) {
	stub := &stubMounts{umountErr: errStub("EBUSY")}
	withStubMounts(t, stub)

	resp := driveConn(t, handleDetachWorkspace, &protocol.Envelope{
		Type:    protocol.TypeDetachWorkspaceRequest,
		Payload: &protocol.DetachWorkspaceRequest{MountPoint: "/workspace"},
	})

	if resp.Type != protocol.TypeError {
		t.Fatalf("type=%q, want error", resp.Type)
	}
}

func TestDetachWorkspace_MissingMountpoint(t *testing.T) {
	stub := &stubMounts{}
	withStubMounts(t, stub)

	resp := driveConn(t, handleDetachWorkspace, &protocol.Envelope{
		Type:    protocol.TypeDetachWorkspaceRequest,
		Payload: &protocol.DetachWorkspaceRequest{},
	})

	if resp.Type != protocol.TypeError {
		t.Fatalf("type=%q, want error", resp.Type)
	}
	if len(stub.umountCalls) != 0 {
		t.Errorf("umount called despite invalid request")
	}
}

func TestEnsureMountpoint_FileBlocksMkdir(t *testing.T) {
	dir := t.TempDir()
	// Create a regular file where the mount point should be.
	regular := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(regular, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureMountpoint(regular); err == nil {
		t.Fatal("ensureMountpoint should refuse non-directory existing path")
	}
}

// errStub is a stable error for table tests.
type errStub string

func (e errStub) Error() string { return string(e) }

// resetWorkspaceState wipes the attached-workspace state between tests so
// state leaks from one test can't influence another.
func resetWorkspaceState(t *testing.T) {
	t.Helper()
	prev := currentWorkspaceMount()
	setAttachedWorkspace("")
	t.Cleanup(func() { setAttachedWorkspace(prev) })
}

func TestAttachWorkspace_SetsAttachedMount(t *testing.T) {
	resetWorkspaceState(t)
	mountDir := t.TempDir()

	stub := &stubMounts{
		onMount: func(_, mp string) error {
			data, _ := json.Marshal(map[string]any{"workspace_id": "ws-mount"})
			_ = os.MkdirAll(filepath.Join(mp, ".pyro"), 0o755)
			return os.WriteFile(filepath.Join(mp, beaconRelativePath), data, 0o644)
		},
	}
	withStubMounts(t, stub)

	if got := currentWorkspaceMount(); got != "" {
		t.Fatalf("pre-attach mount = %q, want empty", got)
	}

	driveConn(t, handleAttachWorkspace, &protocol.Envelope{
		Type: protocol.TypeAttachWorkspaceRequest,
		Payload: &protocol.AttachWorkspaceRequest{
			Device: "/dev/vdb", MountPoint: mountDir, ExpectedWorkspaceID: "ws-mount",
		},
	})

	if got := currentWorkspaceMount(); got != mountDir {
		t.Errorf("post-attach mount = %q, want %q", got, mountDir)
	}
}

func TestAttachWorkspace_MountFailLeavesStateEmpty(t *testing.T) {
	resetWorkspaceState(t)
	stub := &stubMounts{mountErr: errStub("mount kaboom")}
	withStubMounts(t, stub)

	driveConn(t, handleAttachWorkspace, &protocol.Envelope{
		Type: protocol.TypeAttachWorkspaceRequest,
		Payload: &protocol.AttachWorkspaceRequest{
			Device: "/dev/vdb", MountPoint: t.TempDir(), ExpectedWorkspaceID: "ws",
		},
	})

	if got := currentWorkspaceMount(); got != "" {
		t.Errorf("mount failed yet state = %q, want empty (no flip on failure)", got)
	}
}

func TestDetachWorkspace_ClearsAttachedMount(t *testing.T) {
	resetWorkspaceState(t)
	setAttachedWorkspace("/workspace")
	stub := &stubMounts{}
	withStubMounts(t, stub)

	driveConn(t, handleDetachWorkspace, &protocol.Envelope{
		Type:    protocol.TypeDetachWorkspaceRequest,
		Payload: &protocol.DetachWorkspaceRequest{MountPoint: "/workspace"},
	})

	if got := currentWorkspaceMount(); got != "" {
		t.Errorf("post-detach mount = %q, want empty", got)
	}
}

func TestDetachWorkspace_UmountFailLeavesStateIntact(t *testing.T) {
	resetWorkspaceState(t)
	setAttachedWorkspace("/workspace")
	stub := &stubMounts{umountErr: errStub("EBUSY")}
	withStubMounts(t, stub)

	driveConn(t, handleDetachWorkspace, &protocol.Envelope{
		Type:    protocol.TypeDetachWorkspaceRequest,
		Payload: &protocol.DetachWorkspaceRequest{MountPoint: "/workspace"},
	})

	if got := currentWorkspaceMount(); got != "/workspace" {
		t.Errorf("umount failed yet state cleared: got %q, want /workspace", got)
	}
}

// withDetachStubs swaps in fakes for the new slice-7 detach surface: syncFs,
// fuserKill, and unmountWorkspace. Restored on t.Cleanup.
func withDetachStubs(t *testing.T, sync func(), kill func(string) error, umount func(string) error) {
	t.Helper()
	prevS, prevK, prevU := syncFs, fuserKill, unmountWorkspace
	if sync != nil {
		syncFs = sync
	}
	if kill != nil {
		fuserKill = kill
	}
	if umount != nil {
		unmountWorkspace = umount
	}
	t.Cleanup(func() {
		syncFs = prevS
		fuserKill = prevK
		unmountWorkspace = prevU
	})
}

func TestDetachSequence_CallsSyncBeforeUnmount(t *testing.T) {
	calls := []string{}
	withDetachStubs(t,
		func() { calls = append(calls, "sync") },
		nil,
		func(mp string) error { calls = append(calls, "umount:"+mp); return nil },
	)

	if err := detachSequence("/workspace", discardLogger()); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] != "sync" || calls[1] != "umount:/workspace" {
		t.Errorf("call order = %v, want [sync umount:/workspace]", calls)
	}
}

func TestDetachSequence_EBUSYTriggersFuserKillAndRetry(t *testing.T) {
	umountCalls := 0
	killCalls := 0
	withDetachStubs(t,
		func() {},
		func(mp string) error { killCalls++; return nil },
		func(mp string) error {
			umountCalls++
			if umountCalls == 1 {
				return syscall.EBUSY
			}
			return nil
		},
	)

	if err := detachSequence("/workspace", discardLogger()); err != nil {
		t.Fatalf("detachSequence: %v", err)
	}
	if umountCalls != 2 {
		t.Errorf("umount calls = %d, want 2 (initial + retry)", umountCalls)
	}
	if killCalls != 1 {
		t.Errorf("fuser kill calls = %d, want 1", killCalls)
	}
}

func TestDetachSequence_EBUSYRetryStillFailsReturnsError(t *testing.T) {
	withDetachStubs(t,
		func() {},
		func(mp string) error { return nil },
		func(mp string) error { return syscall.EBUSY },
	)

	if err := detachSequence("/workspace", discardLogger()); err == nil {
		t.Fatal("expected error when retry also returns EBUSY")
	}
}

func TestDetachSequence_NonBusyErrorPropagatesWithoutRetry(t *testing.T) {
	umountCalls := 0
	killCalls := 0
	withDetachStubs(t,
		func() {},
		func(mp string) error { killCalls++; return nil },
		func(mp string) error {
			umountCalls++
			return errStub("not EBUSY")
		},
	)

	if err := detachSequence("/workspace", discardLogger()); err == nil {
		t.Fatal("expected error")
	}
	if umountCalls != 1 {
		t.Errorf("umount calls = %d, want 1 (no retry for non-EBUSY)", umountCalls)
	}
	if killCalls != 0 {
		t.Errorf("fuser called = %d, want 0 (non-EBUSY skips fuser)", killCalls)
	}
}

func TestDetachSequence_FuserFailureDoesNotBlockRetry(t *testing.T) {
	umountCalls := 0
	withDetachStubs(t,
		func() {},
		func(mp string) error { return errStub("fuser not installed") },
		func(mp string) error {
			umountCalls++
			if umountCalls == 1 {
				return syscall.EBUSY
			}
			return nil
		},
	)

	if err := detachSequence("/workspace", discardLogger()); err != nil {
		t.Fatalf("detachSequence should ignore fuser failure: %v", err)
	}
	if umountCalls != 2 {
		t.Errorf("umount calls = %d, want 2", umountCalls)
	}
}
