// Package workspace owns the Workspace lifecycle — a durable ext4 data disk
// that survives across Sandbox lifetimes. The package is image-agnostic and
// host-side only. See docs/adr/0001-workspaces-are-a-data-disk-not-a-full-rootfs.md
// for the two-disk architecture and rationale.
package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/danievanzyl/pyro/internal/store"
	"github.com/google/uuid"
)

// Sentinel errors. Callers map these to API responses; see ADR-0002 for the
// next_action / terminal envelope.
var (
	ErrInvalidName   = errors.New("invalid workspace name")
	ErrNameConflict  = errors.New("workspace name already in use")
	ErrTTLOutOfRange = errors.New("ttl out of range")
	ErrSizeOutOfRange = errors.New("virtual_size_bytes out of range")
	ErrNotFound      = errors.New("workspace not found")
	ErrAttached      = errors.New("workspace is attached to a sandbox")
)

// AttachConflictError signals an attach attempt against an already-attached
// Workspace. HoldingSandboxID lets the caller surface the conflict.
type AttachConflictError struct {
	WorkspaceID      string
	HoldingSandboxID string
}

func (e *AttachConflictError) Error() string {
	return fmt.Sprintf("workspace %s attached to %s", e.WorkspaceID, e.HoldingSandboxID)
}

// validName encodes the strict slug regex from the PRD: [a-z0-9][a-z0-9-]{0,62}.
var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// DiskFormatter is the host-side ext4 surface. Real impl in ext4_linux.go.
type DiskFormatter interface {
	// Format truncates path to sizeBytes (sparse), runs mkfs.ext4, mounts the
	// disk on a temp dir, writes the beacon JSON at /.pyro/workspace.json,
	// and unmounts. Idempotent on success.
	Format(path string, sizeBytes int64, beacon []byte) error

	// AllocatedBytes returns the on-disk (st_blocks * 512) usage of the disk
	// file. Distinct from virtual size — sparse files only count blocks
	// actually written.
	AllocatedBytes(path string) (int64, error)
}

// Beacon is the identity record written into /workspace/.pyro/workspace.json
// at format time. The agent reads this on attach and acks it back so the host
// can detect file-shuffle bugs.
type Beacon struct {
	WorkspaceID   string `json:"workspace_id"`
	NameAtCreate  string `json:"name_at_create"`
	CreatedAt     string `json:"created_at"`
	SchemaVersion int    `json:"schema_version"`
}

// CreateRequest is the input for Manager.Create.
type CreateRequest struct {
	Name             string
	VirtualSizeBytes int64
	TTLSeconds       int
}

// Bounds.
const (
	MinSizeBytes = 1 << 30   // 1 GiB
	MaxSizeBytes = 100 << 30 // 100 GiB
)

// Config wires the Manager. Fields with zero values fall back to defaults.
type Config struct {
	Store       *store.Store
	Formatter   DiskFormatter
	DataDir     string // root for {DataDir}/{workspace-id}.ext4
	DefaultSize int64
	DefaultTTL  int
	MinTTL      int
	MaxTTL      int
	Logger      *slog.Logger
}

// Manager owns the Workspace lifecycle.
type Manager struct {
	cfg Config
}

// New constructs a Manager. Returns an error if required dependencies are
// missing.
func New(cfg Config) (*Manager, error) {
	if cfg.Store == nil {
		return nil, errors.New("workspace: store is required")
	}
	if cfg.Formatter == nil {
		return nil, errors.New("workspace: formatter is required")
	}
	if cfg.DataDir == "" {
		return nil, errors.New("workspace: data dir is required")
	}
	if cfg.DefaultSize == 0 {
		cfg.DefaultSize = 10 << 30
	}
	if cfg.DefaultTTL == 0 {
		cfg.DefaultTTL = 604800
	}
	if cfg.MinTTL == 0 {
		cfg.MinTTL = 3600
	}
	if cfg.MaxTTL == 0 {
		cfg.MaxTTL = 2592000
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, fmt.Errorf("workspace: mkdir data dir: %w", err)
	}
	return &Manager{cfg: cfg}, nil
}

// Create makes a Workspace. The row is inserted in 'creating', the disk is
// formatted with the beacon, then the row flips to 'ready'. On format
// failure the row is removed so the caller can retry with the same name.
func (m *Manager) Create(ctx context.Context, apiKeyID string, req CreateRequest) (*store.Workspace, error) {
	if !validName.MatchString(req.Name) {
		return nil, ErrInvalidName
	}
	size, err := m.resolveSize(req.VirtualSizeBytes)
	if err != nil {
		return nil, err
	}
	ttl, err := m.resolveTTL(req.TTLSeconds)
	if err != nil {
		return nil, err
	}

	id := uuid.NewString()
	diskPath := filepath.Join(m.cfg.DataDir, id+".ext4")
	now := time.Now().UTC()

	ws := &store.Workspace{
		ID:               id,
		APIKeyID:         apiKeyID,
		Name:             req.Name,
		Status:           store.WorkspaceStatusCreating,
		VirtualSizeBytes: size,
		TTLSeconds:       ttl,
		DiskPath:         diskPath,
		CreatedAt:        now,
	}
	if err := m.cfg.Store.CreateWorkspace(ctx, ws); err != nil {
		if isUniqueViolation(err) {
			return nil, ErrNameConflict
		}
		return nil, fmt.Errorf("store create: %w", err)
	}

	beacon := Beacon{
		WorkspaceID:   id,
		NameAtCreate:  req.Name,
		CreatedAt:     now.Format(time.RFC3339),
		SchemaVersion: 1,
	}
	beaconJSON, _ := json.Marshal(beacon)

	if err := m.cfg.Formatter.Format(diskPath, size, beaconJSON); err != nil {
		_ = m.cfg.Store.DeleteWorkspace(ctx, id)
		_ = os.Remove(diskPath)
		return nil, fmt.Errorf("format disk: %w", err)
	}

	if err := m.cfg.Store.UpdateWorkspaceStatus(ctx, id, store.WorkspaceStatusReady); err != nil {
		return nil, fmt.Errorf("flip to ready: %w", err)
	}
	ws.Status = store.WorkspaceStatusReady
	return ws, nil
}

// Resolve looks up a workspace by name or UUID, scoped to apiKeyID. Returns
// nil if not found.
func (m *Manager) Resolve(ctx context.Context, apiKeyID, nameOrID string) (*store.Workspace, error) {
	if looksLikeUUID(nameOrID) {
		ws, err := m.cfg.Store.GetWorkspaceByID(ctx, nameOrID)
		if err != nil || ws == nil {
			return ws, err
		}
		if ws.APIKeyID != apiKeyID {
			return nil, nil
		}
		return ws, nil
	}
	return m.cfg.Store.GetWorkspaceByName(ctx, apiKeyID, nameOrID)
}

// List returns workspaces owned by apiKeyID. Empty status means all.
func (m *Manager) List(ctx context.Context, apiKeyID string, status store.WorkspaceStatus) ([]*store.Workspace, error) {
	return m.cfg.Store.ListWorkspaces(ctx, apiKeyID, status)
}

// Delete removes a workspace and its disk file. Refuses when the workspace
// is currently attached (returns ErrAttached).
func (m *Manager) Delete(ctx context.Context, apiKeyID, nameOrID string) error {
	ws, err := m.Resolve(ctx, apiKeyID, nameOrID)
	if err != nil {
		return err
	}
	if ws == nil {
		return ErrNotFound
	}
	if ws.AttachedSandboxID != "" {
		return ErrAttached
	}
	if err := m.cfg.Store.UpdateWorkspaceStatus(ctx, ws.ID, store.WorkspaceStatusDeleting); err != nil {
		return err
	}
	if ws.DiskPath != "" {
		_ = os.Remove(ws.DiskPath)
	}
	return m.cfg.Store.DeleteWorkspace(ctx, ws.ID)
}

// AcquireAttach claims the workspace's attach slot for sandboxID. Returns
// AttachConflictError when another sandbox already holds it, or
// ErrNotFound / ErrAttached for transient state mismatches.
func (m *Manager) AcquireAttach(ctx context.Context, workspaceID, sandboxID string) error {
	ok, holder, err := m.cfg.Store.AcquireWorkspaceAttachLock(ctx, workspaceID, sandboxID)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	if holder != "" {
		return &AttachConflictError{WorkspaceID: workspaceID, HoldingSandboxID: holder}
	}
	// No row updated and no holder → workspace not in ready state.
	ws, err := m.cfg.Store.GetWorkspaceByID(ctx, workspaceID)
	if err != nil {
		return err
	}
	if ws == nil {
		return ErrNotFound
	}
	return fmt.Errorf("workspace in state %s, not attachable", ws.Status)
}

// ReleaseAttach clears the attach lock. `clean` records whether the in-VM
// agent acknowledged the unmount.
func (m *Manager) ReleaseAttach(ctx context.Context, workspaceID string, clean bool) error {
	return m.cfg.Store.ReleaseWorkspaceAttachLock(ctx, workspaceID, time.Now().UTC(), clean)
}

func (m *Manager) resolveSize(req int64) (int64, error) {
	if req == 0 {
		return m.cfg.DefaultSize, nil
	}
	if req < MinSizeBytes || req > MaxSizeBytes {
		return 0, ErrSizeOutOfRange
	}
	return req, nil
}

func (m *Manager) resolveTTL(req int) (int, error) {
	if req == 0 {
		return m.cfg.DefaultTTL, nil
	}
	if req < m.cfg.MinTTL || req > m.cfg.MaxTTL {
		return 0, ErrTTLOutOfRange
	}
	return req, nil
}

func looksLikeUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

// isUniqueViolation detects the modernc sqlite UNIQUE constraint error.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed")
}
