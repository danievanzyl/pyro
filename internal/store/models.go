package store

import "time"

// SandboxState represents the lifecycle state of a sandbox.
type SandboxState string

const (
	StateCreating  SandboxState = "creating"
	StateRunning   SandboxState = "running"
	StateStopping  SandboxState = "stopping"
	StateDestroyed SandboxState = "destroyed"
)

// Sandbox represents a Firecracker microVM sandbox.
type Sandbox struct {
	ID         string       `json:"id"`
	APIKeyID   string       `json:"api_key_id"`
	State      SandboxState `json:"state"`
	Image      string       `json:"image"`
	PID        int          `json:"pid"`
	SocketPath string       `json:"socket_path"`
	VsockCID   uint32       `json:"vsock_cid"`
	TapDevice  string       `json:"tap_device"`
	IP         string       `json:"ip"`
	CreatedAt  time.Time    `json:"created_at"`
	ExpiresAt  time.Time    `json:"expires_at"`
	StateDir   string       `json:"state_dir"`
}

// WorkspaceStatus represents the lifecycle state of a Workspace.
type WorkspaceStatus string

const (
	WorkspaceStatusCreating    WorkspaceStatus = "creating"
	WorkspaceStatusReady       WorkspaceStatus = "ready"
	WorkspaceStatusAttached    WorkspaceStatus = "attached"
	WorkspaceStatusNeedsRepair WorkspaceStatus = "needs_repair"
	WorkspaceStatusDeleting    WorkspaceStatus = "deleting"
)

// Workspace is a durable data disk that survives across Sandbox lifetimes.
// See docs/adr/0008-workspaces-are-a-data-disk-not-a-full-rootfs.md.
type Workspace struct {
	ID                string          `json:"id"`
	APIKeyID          string          `json:"api_key_id"`
	Name              string          `json:"name"`
	Status            WorkspaceStatus `json:"status"`
	VirtualSizeBytes  int64           `json:"virtual_size_bytes"`
	TTLSeconds        int             `json:"ttl_seconds"`
	DiskPath          string          `json:"-"`
	AttachedSandboxID string          `json:"attached_sandbox_id,omitempty"`
	RepairReason      string          `json:"repair_reason,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	LastDetachedAt    time.Time       `json:"last_detached_at,omitzero"`
	LastCleanDetach   bool            `json:"last_clean_detach"`
}

// APIKey represents an authentication key for API access.
type APIKey struct {
	ID        string    `json:"id"`
	Key       string    `json:"key"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// IsExpired returns true if the sandbox TTL has passed.
func (s *Sandbox) IsExpired() bool {
	return time.Now().After(s.ExpiresAt)
}

// RemainingTTL returns the time remaining before expiry.
func (s *Sandbox) RemainingTTL() time.Duration {
	remaining := time.Until(s.ExpiresAt)
	if remaining < 0 {
		return 0
	}
	return remaining
}
