package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/danievanzyl/pyro/internal/protocol"
)

// beaconRelativePath is the path under the workspace mount point where the
// identity beacon JSON is written at format time (workspace.Beacon).
const beaconRelativePath = ".pyro/workspace.json"

// mountWorkspace and unmountWorkspace are indirected so tests can inject
// fakes on platforms (darwin) where the real syscalls don't exist. Real
// impls live in workspace_linux.go.
var (
	mountWorkspace   = mountWorkspacePlatform
	unmountWorkspace = unmountWorkspacePlatform
)

// attachedWorkspaceState tracks the mount point of an attached Workspace, if
// any. handleExec reads it to default cwd to /workspace per PRD #5; attach/
// detach handlers update it.
var attachedWorkspaceState struct {
	sync.RWMutex
	mountPoint string
}

func setAttachedWorkspace(mp string) {
	attachedWorkspaceState.Lock()
	attachedWorkspaceState.mountPoint = mp
	attachedWorkspaceState.Unlock()
}

func currentWorkspaceMount() string {
	attachedWorkspaceState.RLock()
	defer attachedWorkspaceState.RUnlock()
	return attachedWorkspaceState.mountPoint
}

// handleAttachWorkspace mounts the workspace data disk at the requested mount
// point, reads the beacon, and acks the embedded workspace_id so the host can
// detect file-shuffle mismatches.
//
// Mount-point fallback: if the image didn't bake the directory in, the agent
// mkdir's it. CreatedMountpoint=true is set on the response so the host can
// increment pyro_workspace_image_missing_mountpoint_total — see ADR-0001.
func handleAttachWorkspace(conn net.Conn, msg *protocol.Envelope, log *slog.Logger) {
	req, err := protocol.DecodePayload[protocol.AttachWorkspaceRequest](msg)
	if err != nil {
		sendError(conn, fmt.Sprintf("decode attach workspace request: %v", err))
		return
	}
	if req.Device == "" || req.MountPoint == "" {
		sendError(conn, "device and mount_point are required")
		return
	}

	log.Info("attach_workspace", "device", req.Device, "mount_point", req.MountPoint)

	created, err := ensureMountpoint(req.MountPoint)
	if err != nil {
		sendError(conn, fmt.Sprintf("ensure mount point: %v", err))
		return
	}

	if err := mountWorkspace(req.Device, req.MountPoint); err != nil {
		sendError(conn, fmt.Sprintf("mount workspace: %v", err))
		return
	}

	beaconID := readBeaconID(filepath.Join(req.MountPoint, beaconRelativePath))

	setAttachedWorkspace(req.MountPoint)

	resp := &protocol.Envelope{
		Type: protocol.TypeAttachWorkspaceResponse,
		Payload: &protocol.AttachWorkspaceResponse{
			BeaconWorkspaceID: beaconID,
			CreatedMountpoint: created,
		},
	}
	if err := protocol.WriteMessage(conn, resp); err != nil {
		log.Error("write attach workspace response", "err", err)
	}
}

// handleDetachWorkspace unmounts the workspace data disk.
//
// Slice 6b uses plain umount; the sync + fstrim + EBUSY-retry sequence lands
// in slice 7 (issue #7).
func handleDetachWorkspace(conn net.Conn, msg *protocol.Envelope, log *slog.Logger) {
	req, err := protocol.DecodePayload[protocol.DetachWorkspaceRequest](msg)
	if err != nil {
		sendError(conn, fmt.Sprintf("decode detach workspace request: %v", err))
		return
	}
	if req.MountPoint == "" {
		sendError(conn, "mount_point is required")
		return
	}

	log.Info("detach_workspace", "mount_point", req.MountPoint)

	if err := unmountWorkspace(req.MountPoint); err != nil {
		sendError(conn, fmt.Sprintf("unmount workspace: %v", err))
		return
	}

	setAttachedWorkspace("")

	resp := &protocol.Envelope{
		Type:    protocol.TypeDetachWorkspaceResponse,
		Payload: &protocol.DetachWorkspaceResponse{},
	}
	if err := protocol.WriteMessage(conn, resp); err != nil {
		log.Error("write detach workspace response", "err", err)
	}
}

// ensureMountpoint creates the mount-point directory when missing. Returns
// (created, err). created==true signals the image didn't bake the directory
// in; the host turns this into the image-missing-mountpoint telemetry counter.
func ensureMountpoint(path string) (bool, error) {
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return false, fmt.Errorf("%s exists but is not a directory", path)
		}
		return false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return false, err
	}
	return true, nil
}

// readBeaconID parses the beacon JSON and returns the embedded workspace_id,
// or "" if the file is missing/unreadable/malformed. Missing-beacon is not
// fatal here — the host treats a mismatch (including empty) as the
// identity-mismatch signal in slice 7.
func readBeaconID(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var b struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if err := json.Unmarshal(data, &b); err != nil {
		return ""
	}
	return b.WorkspaceID
}
