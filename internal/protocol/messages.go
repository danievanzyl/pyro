// Package protocol defines the vsock wire protocol between host API server
// and in-VM agent. Messages are JSON-encoded with a 4-byte big-endian
// length prefix.
//
// Message flow:
//
//	Host                          Guest Agent
//	  │                               │
//	  │──── PingRequest ─────────────▶│
//	  │◀─── PingResponse ────────────│
//	  │                               │
//	  │──── ExecRequest ─────────────▶│
//	  │◀─── ExecResponse ────────────│
//	  │                               │
//	  │──── FileWriteRequest ────────▶│
//	  │◀─── FileWriteResponse ───────│
//	  │                               │
//	  │──── FileReadRequest ─────────▶│
//	  │◀─── FileReadResponse ────────│
package protocol

// MessageType identifies the kind of vsock message.
type MessageType string

const (
	TypePingRequest  MessageType = "ping_request"
	TypePingResponse MessageType = "ping_response"
	TypeExecRequest  MessageType = "exec_request"
	TypeExecResponse      MessageType = "exec_response"
	TypeFileWriteRequest  MessageType = "file_write_request"
	TypeFileWriteResponse MessageType = "file_write_response"
	TypeFileReadRequest   MessageType = "file_read_request"
	TypeFileReadResponse  MessageType = "file_read_response"
	TypeAttachWorkspaceRequest  MessageType = "attach_workspace_request"
	TypeAttachWorkspaceResponse MessageType = "attach_workspace_response"
	TypeDetachWorkspaceRequest  MessageType = "detach_workspace_request"
	TypeDetachWorkspaceResponse MessageType = "detach_workspace_response"
	TypeError             MessageType = "error"
)

// Envelope wraps every vsock message with a type discriminator.
type Envelope struct {
	Type    MessageType `json:"type"`
	Payload any         `json:"payload"`
}

// PingRequest is a health check from host to agent.
type PingRequest struct{}

// PingResponse confirms the agent is alive.
type PingResponse struct {
	Version string `json:"version"`
}

// ExecRequest asks the agent to run a command.
type ExecRequest struct {
	Command []string          `json:"command"`
	Env     map[string]string `json:"env,omitempty"`
	WorkDir string            `json:"workdir,omitempty"`
	Timeout int               `json:"timeout,omitempty"` // seconds, 0 = no timeout
}

// ExecResponse returns the result of a command execution.
type ExecResponse struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

// FileWriteRequest asks the agent to write a file inside the VM.
type FileWriteRequest struct {
	Path    string `json:"path"`
	Content string `json:"content"` // base64-encoded for binary, raw for text
	Mode    int    `json:"mode"`    // file permissions (e.g., 0644)
	Binary  bool   `json:"binary"`  // if true, Content is base64-encoded
}

// FileWriteResponse confirms the file was written.
type FileWriteResponse struct {
	BytesWritten int `json:"bytes_written"`
}

// FileReadRequest asks the agent to read a file from the VM.
type FileReadRequest struct {
	Path string `json:"path"`
}

// FileReadResponse returns the file contents.
type FileReadResponse struct {
	Content string `json:"content"` // base64-encoded
	Size    int64  `json:"size"`
	Mode    int    `json:"mode"`
}

// ErrorResponse is returned when the agent encounters an error.
type ErrorResponse struct {
	Message string `json:"message"`
}

// AttachWorkspaceRequest asks the agent to mount the workspace data disk.
//
// Host populates Device (e.g. "/dev/vdb") and MountPoint ("/workspace").
// ExpectedWorkspaceID is the ID the host believes is on the disk; the agent
// reads the beacon at MountPoint/.pyro/workspace.json and ack's whatever ID
// it finds so the host can detect file-shuffle mismatches.
type AttachWorkspaceRequest struct {
	Device              string `json:"device"`
	MountPoint          string `json:"mount_point"`
	ExpectedWorkspaceID string `json:"expected_workspace_id"`
}

// AttachWorkspaceResponse acks a successful mount.
//
// BeaconWorkspaceID is whatever the on-disk beacon claims — empty if the
// beacon was missing/unreadable. CreatedMountpoint signals the agent had to
// mkdir the mount point because the image didn't bake it in; host increments
// pyro_workspace_image_missing_mountpoint_total when set.
type AttachWorkspaceResponse struct {
	BeaconWorkspaceID string `json:"beacon_workspace_id"`
	CreatedMountpoint bool   `json:"created_mountpoint"`
}

// DetachWorkspaceRequest asks the agent to unmount the workspace.
//
// MountPoint is the path to unmount (e.g. "/workspace").
type DetachWorkspaceRequest struct {
	MountPoint string `json:"mount_point"`
}

// DetachWorkspaceResponse acks a successful unmount.
type DetachWorkspaceResponse struct{}
