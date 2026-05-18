package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// migrateWorkspaces adds the workspaces table.
func (s *Store) migrateWorkspaces() error {
	schema := `
	CREATE TABLE IF NOT EXISTS workspaces (
		id                  TEXT PRIMARY KEY,
		api_key_id          TEXT NOT NULL,
		name                TEXT NOT NULL,
		status              TEXT NOT NULL DEFAULT 'creating',
		virtual_size_bytes  INTEGER NOT NULL DEFAULT 0,
		ttl_seconds         INTEGER NOT NULL DEFAULT 0,
		disk_path           TEXT NOT NULL DEFAULT '',
		attached_sandbox_id TEXT NOT NULL DEFAULT '',
		repair_reason       TEXT NOT NULL DEFAULT '',
		created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		last_detached_at    DATETIME,
		last_clean_detach   INTEGER NOT NULL DEFAULT 0,
		UNIQUE (api_key_id, name)
	);
	CREATE INDEX IF NOT EXISTS idx_workspaces_api_key_id ON workspaces(api_key_id);
	CREATE INDEX IF NOT EXISTS idx_workspaces_status ON workspaces(status);
	`
	_, err := s.db.Exec(schema)
	return err
}

// CreateWorkspace inserts a new workspace.
func (s *Store) CreateWorkspace(ctx context.Context, ws *Workspace) error {
	var lastDetached *time.Time
	if !ws.LastDetachedAt.IsZero() {
		lastDetached = &ws.LastDetachedAt
	}
	clean := 0
	if ws.LastCleanDetach {
		clean = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO workspaces
		(id, api_key_id, name, status, virtual_size_bytes, ttl_seconds, disk_path,
		 attached_sandbox_id, repair_reason, created_at, last_detached_at, last_clean_detach)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ws.ID, ws.APIKeyID, ws.Name, ws.Status, ws.VirtualSizeBytes, ws.TTLSeconds,
		ws.DiskPath, ws.AttachedSandboxID, ws.RepairReason, ws.CreatedAt, lastDetached, clean)
	return err
}

// GetWorkspaceByID retrieves a workspace by id. Returns nil if not found.
func (s *Store) GetWorkspaceByID(ctx context.Context, id string) (*Workspace, error) {
	return scanWorkspaceRow(s.db.QueryRowContext(ctx, workspaceSelect+` WHERE id = ?`, id))
}

// GetWorkspaceByName retrieves a workspace by (api_key_id, name).
func (s *Store) GetWorkspaceByName(ctx context.Context, apiKeyID, name string) (*Workspace, error) {
	return scanWorkspaceRow(s.db.QueryRowContext(ctx,
		workspaceSelect+` WHERE api_key_id = ? AND name = ?`, apiKeyID, name))
}

// ListWorkspaces returns all workspaces for an API key, optionally filtered by status.
func (s *Store) ListWorkspaces(ctx context.Context, apiKeyID string, status WorkspaceStatus) ([]*Workspace, error) {
	var rows *sql.Rows
	var err error
	if status == "" {
		rows, err = s.db.QueryContext(ctx,
			workspaceSelect+` WHERE api_key_id = ? ORDER BY created_at DESC`, apiKeyID)
	} else {
		rows, err = s.db.QueryContext(ctx,
			workspaceSelect+` WHERE api_key_id = ? AND status = ? ORDER BY created_at DESC`,
			apiKeyID, status)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Workspace
	for rows.Next() {
		ws, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ws)
	}
	return out, rows.Err()
}

// UpdateWorkspaceStatus changes a workspace's status.
func (s *Store) UpdateWorkspaceStatus(ctx context.Context, id string, status WorkspaceStatus) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE workspaces SET status = ? WHERE id = ?`, status, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("workspace %s not found", id)
	}
	return nil
}

// ResetLastCleanDetach sets the last_clean_detach flag. Used by the repair
// flow (issue #7): a successful FsckRepair counts as a "we know the disk is
// clean" event, so the next attach can skip preen.
func (s *Store) ResetLastCleanDetach(ctx context.Context, id string, clean bool) error {
	v := 0
	if clean {
		v = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE workspaces SET last_clean_detach = ? WHERE id = ?`, v, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("workspace %s not found", id)
	}
	return nil
}

// SetWorkspaceRepairState atomically updates status + repair_reason. Used by
// the safety state machine (issue #7) to transition into needs_repair, back
// to ready after a successful repair, or to overwrite repair_reason with
// repair_failed:… after a failed repair attempt.
func (s *Store) SetWorkspaceRepairState(ctx context.Context, id string, status WorkspaceStatus, reason string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE workspaces SET status = ?, repair_reason = ? WHERE id = ?`,
		status, reason, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("workspace %s not found", id)
	}
	return nil
}

// DeleteWorkspace removes a workspace row.
func (s *Store) DeleteWorkspace(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM workspaces WHERE id = ?`, id)
	return err
}

// AcquireWorkspaceAttachLock atomically sets attached_sandbox_id when null
// and transitions status ready→attached. Returns (true, "") on success;
// (false, holder) when already attached. If the workspace is in any state
// other than ready, returns (false, ""). Caller distinguishes via GetWorkspaceByID.
func (s *Store) AcquireWorkspaceAttachLock(ctx context.Context, id, sandboxID string) (bool, string, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE workspaces
		   SET attached_sandbox_id = ?, status = ?
		 WHERE id = ? AND attached_sandbox_id = '' AND status = ?`,
		sandboxID, WorkspaceStatusAttached, id, WorkspaceStatusReady)
	if err != nil {
		return false, "", err
	}
	n, _ := res.RowsAffected()
	if n == 1 {
		return true, "", nil
	}
	// Lookup current holder.
	ws, err := s.GetWorkspaceByID(ctx, id)
	if err != nil {
		return false, "", err
	}
	if ws == nil {
		return false, "", nil
	}
	return false, ws.AttachedSandboxID, nil
}

// ReleaseWorkspaceAttachLock clears the attach lock and updates detach
// bookkeeping. cleanDetach reflects whether the in-VM unmount acked.
func (s *Store) ReleaseWorkspaceAttachLock(ctx context.Context, id string, when time.Time, cleanDetach bool) error {
	clean := 0
	if cleanDetach {
		clean = 1
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE workspaces
		   SET attached_sandbox_id = '', status = ?,
		       last_detached_at = ?, last_clean_detach = ?
		 WHERE id = ?`,
		WorkspaceStatusReady, when, clean, id)
	return err
}

// GetWorkspaceBySandbox returns the workspace currently attached to a
// sandbox, or nil if no workspace is attached.
func (s *Store) GetWorkspaceBySandbox(ctx context.Context, sandboxID string) (*Workspace, error) {
	return scanWorkspaceRow(s.db.QueryRowContext(ctx,
		workspaceSelect+` WHERE attached_sandbox_id = ?`, sandboxID))
}

const workspaceSelect = `SELECT id, api_key_id, name, status, virtual_size_bytes, ttl_seconds,
		disk_path, attached_sandbox_id, repair_reason, created_at, last_detached_at, last_clean_detach
		FROM workspaces`

func scanWorkspaceRow(row *sql.Row) (*Workspace, error) {
	ws := &Workspace{}
	var lastDetached sql.NullTime
	var clean int
	err := row.Scan(&ws.ID, &ws.APIKeyID, &ws.Name, &ws.Status, &ws.VirtualSizeBytes,
		&ws.TTLSeconds, &ws.DiskPath, &ws.AttachedSandboxID, &ws.RepairReason,
		&ws.CreatedAt, &lastDetached, &clean)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if lastDetached.Valid {
		ws.LastDetachedAt = lastDetached.Time
	}
	ws.LastCleanDetach = clean != 0
	return ws, nil
}

func scanWorkspace(rows *sql.Rows) (*Workspace, error) {
	ws := &Workspace{}
	var lastDetached sql.NullTime
	var clean int
	err := rows.Scan(&ws.ID, &ws.APIKeyID, &ws.Name, &ws.Status, &ws.VirtualSizeBytes,
		&ws.TTLSeconds, &ws.DiskPath, &ws.AttachedSandboxID, &ws.RepairReason,
		&ws.CreatedAt, &lastDetached, &clean)
	if err != nil {
		return nil, err
	}
	if lastDetached.Valid {
		ws.LastDetachedAt = lastDetached.Time
	}
	ws.LastCleanDetach = clean != 0
	return ws, nil
}
