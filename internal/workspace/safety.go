package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/danievanzyl/pyro/internal/store"
)

// Sentinel errors emitted by the safety state machine. The HTTP layer maps
// these to the ADR-0009 error envelope rows.
var (
	// ErrPreenRefused signals that FsckPreen would need the destructive `-y`
	// variant — the host marks the Workspace needs_repair and refuses the
	// attach with next_action=request_repair, terminal=false.
	ErrPreenRefused = errors.New("workspace: fsck preen refused (destructive repair required)")

	// ErrNotNeedsRepair signals a PATCH {request_repair: true} when the
	// Workspace is not in needs_repair state. Maps to 409 / fix_input.
	ErrNotNeedsRepair = errors.New("workspace: not in needs_repair state")

	// ErrRepairFailed signals that FsckRepair refused or returned a not-OK
	// result. The Workspace stays in needs_repair with repair_reason updated
	// to RepairFailedPrefix+<reason>; subsequent attaches surface as
	// next_action=create_new_workspace, terminal=true.
	ErrRepairFailed = errors.New("workspace: repair failed")
)

// Repair-reason constants written into store.Workspace.RepairReason.
const (
	RepairReasonFsckPreenRefused = "fsck_preen_refused"
	RepairReasonIdentityMismatch = "identity_mismatch"

	// RepairFailedPrefix is prepended to a stored repair_reason after a failed
	// FsckRepair attempt. Callers detect this with IsRepairFailed to surface
	// the terminal=true ADR-0009 row.
	RepairFailedPrefix = "repair_failed:"
)

// FsckResult summarises a fsck run. OK is true when the disk is clean (preen)
// or was successfully repaired (repair). WouldNeedDestructive is set by preen
// when the disk is dirty enough to require `e2fsck -y`. Output retains the
// raw fsck stdout/stderr for logging.
type FsckResult struct {
	OK                   bool
	WouldNeedDestructive bool
	Output               string
}

// FsckRunner is the optional host-side ext4 fsck surface. DiskFormatter
// implementations may also satisfy this interface; consumers check via a
// type assertion so the non-Linux stub doesn't have to ship fsck.
type FsckRunner interface {
	// FsckPreen runs the non-destructive check (e2fsck -n -f). OK=true →
	// disk is clean. OK=false + WouldNeedDestructive=true → refuse the
	// attach, mark needs_repair. Other errors propagate.
	FsckPreen(path string) (FsckResult, error)

	// FsckRepair runs the destructive variant (e2fsck -y -f). OK=true →
	// recovered. OK=false → stays needs_repair with a repair_failed: tag.
	FsckRepair(path string) (FsckResult, error)
}

// IsRepairFailed reports whether a stored repair_reason indicates a prior
// repair attempt already failed. The sandbox-attach handler uses this to
// flip the error envelope to next_action=create_new_workspace, terminal=true
// (the "we tried, can't be saved" row from ADR-0009).
func IsRepairFailed(reason string) bool {
	return strings.HasPrefix(reason, RepairFailedPrefix)
}

// MarkNeedsRepair transitions a Workspace to needs_repair with the given
// reason. The store update is atomic; callers may invoke this from the
// sandbox-attach path (identity mismatch) or the PrepareAttach path (preen
// refusal). Returns the store error unchanged on failure.
func (m *Manager) MarkNeedsRepair(ctx context.Context, workspaceID, reason string) error {
	return m.cfg.Store.SetWorkspaceRepairState(ctx, workspaceID, store.WorkspaceStatusNeedsRepair, reason)
}

// PrepareAttach runs the pre-attach safety checks: if the previous detach
// was unclean, FsckPreen is invoked. On a clean preen (or a clean prior
// detach) PrepareAttach returns nil and the caller proceeds with the
// AcquireAttach + in-VM mount. On preen refusal the Workspace is flipped
// to needs_repair and ErrPreenRefused is returned. Preen errors propagate
// without flipping state.
func (m *Manager) PrepareAttach(ctx context.Context, workspaceID string) error {
	ws, err := m.cfg.Store.GetWorkspaceByID(ctx, workspaceID)
	if err != nil {
		return err
	}
	if ws == nil {
		return ErrNotFound
	}
	if ws.LastDetachedAt.IsZero() || ws.LastCleanDetach {
		// Fresh workspace or last detach was clean — skip fsck.
		return nil
	}
	runner, ok := m.cfg.Formatter.(FsckRunner)
	if !ok {
		// Formatter doesn't support fsck (e.g. non-Linux stub). Best we can
		// do is proceed; integration test env is Linux-only anyway.
		m.cfg.Logger.Warn("workspace: formatter lacks FsckRunner; skipping preen",
			"workspace_id", workspaceID)
		return nil
	}
	res, err := runner.FsckPreen(ws.DiskPath)
	if err != nil {
		return fmt.Errorf("fsck preen: %w", err)
	}
	if res.OK {
		return nil
	}
	// Preen refused. Mark needs_repair and surface the typed error so the
	// HTTP layer can emit the request_repair envelope.
	if err := m.MarkNeedsRepair(ctx, workspaceID, RepairReasonFsckPreenRefused); err != nil {
		return fmt.Errorf("mark needs_repair: %w", err)
	}
	m.cfg.Logger.Warn("workspace: fsck preen refused",
		"workspace_id", workspaceID, "output", res.Output)
	return ErrPreenRefused
}

// RequestRepair runs FsckRepair on a Workspace currently in needs_repair.
// Success → status flips back to ready, repair_reason cleared. Failure →
// status stays needs_repair, repair_reason rewritten with the RepairFailedPrefix
// tag so the next attach surfaces as terminal.
func (m *Manager) RequestRepair(ctx context.Context, apiKeyID, nameOrID string) error {
	ws, err := m.Resolve(ctx, apiKeyID, nameOrID)
	if err != nil {
		return err
	}
	if ws == nil {
		return ErrNotFound
	}
	if ws.Status != store.WorkspaceStatusNeedsRepair {
		return ErrNotNeedsRepair
	}
	runner, ok := m.cfg.Formatter.(FsckRunner)
	if !ok {
		return fmt.Errorf("repair not supported on this platform")
	}
	res, err := runner.FsckRepair(ws.DiskPath)
	if err != nil {
		// Record the failure mode and bail.
		_ = m.cfg.Store.SetWorkspaceRepairState(ctx, ws.ID,
			store.WorkspaceStatusNeedsRepair,
			RepairFailedPrefix+"fsck_error")
		return fmt.Errorf("fsck repair: %w", err)
	}
	if !res.OK {
		previous := ws.RepairReason
		if previous == "" {
			previous = "unknown"
		}
		if err := m.cfg.Store.SetWorkspaceRepairState(ctx, ws.ID,
			store.WorkspaceStatusNeedsRepair,
			RepairFailedPrefix+previous); err != nil {
			return fmt.Errorf("update repair_reason: %w", err)
		}
		m.cfg.Logger.Warn("workspace: repair attempt failed",
			"workspace_id", ws.ID, "output", res.Output)
		return ErrRepairFailed
	}
	// Recovered. Clear repair_reason and flip back to ready.
	if err := m.cfg.Store.SetWorkspaceRepairState(ctx, ws.ID, store.WorkspaceStatusReady, ""); err != nil {
		return fmt.Errorf("clear repair_reason: %w", err)
	}
	// Also reset last_clean_detach so the next attach doesn't immediately
	// re-run preen. Treat a successful repair as equivalent to a clean detach.
	return m.cfg.Store.ResetLastCleanDetach(ctx, ws.ID, true)
}
