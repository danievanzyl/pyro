package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/danievanzyl/pyro/internal/store"
	"github.com/danievanzyl/pyro/internal/workspace"
	"github.com/go-chi/chi/v5"
)

// CreateWorkspaceRequest is the body for POST /workspaces.
type CreateWorkspaceRequest struct {
	Name             string `json:"name"`
	VirtualSizeBytes int64  `json:"virtual_size_bytes,omitempty"`
	TTLSeconds       int    `json:"ttl_seconds,omitempty"`
}

func (s *Server) handleCreateWorkspace(w http.ResponseWriter, r *http.Request) {
	var req CreateWorkspaceRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxRequestBody)).Decode(&req); err != nil {
		writeWorkspaceError(w, http.StatusBadRequest, "invalid JSON body", ActionFixInput, false, nil)
		return
	}

	ak := APIKeyFromContext(r.Context())
	ws, err := s.workspaceMgr.Create(r.Context(), ak.ID, workspace.CreateRequest{
		Name:             req.Name,
		VirtualSizeBytes: req.VirtualSizeBytes,
		TTLSeconds:       req.TTLSeconds,
	})
	if err != nil {
		switch {
		case errors.Is(err, workspace.ErrInvalidName):
			writeWorkspaceError(w, http.StatusBadRequest,
				"workspace name must match [a-z0-9][a-z0-9-]{0,62}",
				ActionFixInput, false, nil)
		case errors.Is(err, workspace.ErrNameConflict):
			writeWorkspaceError(w, http.StatusConflict,
				"workspace name already in use",
				ActionFixInput, false, nil)
		case errors.Is(err, workspace.ErrTTLOutOfRange):
			writeWorkspaceError(w, http.StatusBadRequest,
				"ttl_seconds must be between 3600 and 2592000",
				ActionFixInput, false, nil)
		case errors.Is(err, workspace.ErrSizeOutOfRange):
			writeWorkspaceError(w, http.StatusBadRequest,
				"virtual_size_bytes must be between 1 GiB and 100 GiB",
				ActionFixInput, false, nil)
		default:
			s.log.Error("workspace create", "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		}
		return
	}

	_ = s.store.LogAudit(r.Context(), &store.AuditEntry{
		Action:   store.AuditAction("workspace.created"),
		APIKeyID: ak.ID,
		Detail:   "id=" + ws.ID + " name=" + ws.Name,
	})
	s.publishEvent("workspace.created", map[string]any{
		"id":                 ws.ID,
		"name":               ws.Name,
		"virtual_size_bytes": ws.VirtualSizeBytes,
	})

	writeJSON(w, http.StatusCreated, ws)
}

func (s *Server) handleListWorkspaces(w http.ResponseWriter, r *http.Request) {
	ak := APIKeyFromContext(r.Context())
	status := store.WorkspaceStatus(r.URL.Query().Get("status"))
	list, err := s.workspaceMgr.List(r.Context(), ak.ID, status)
	if err != nil {
		s.log.Error("workspace list", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	if list == nil {
		list = []*store.Workspace{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleGetWorkspace(w http.ResponseWriter, r *http.Request) {
	ak := APIKeyFromContext(r.Context())
	key := chi.URLParam(r, "name_or_id")
	ws, err := s.workspaceMgr.Resolve(r.Context(), ak.ID, key)
	if err != nil {
		s.log.Error("workspace resolve", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	if ws == nil {
		writeWorkspaceError(w, http.StatusNotFound, "workspace not found",
			ActionCreateNewWorkspace, true, nil)
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

// PatchWorkspaceRequest accepts targeted PATCH operations against a Workspace.
//
// Slice 7 (issue #7) ships request_repair only. Slice 8 (issue #8) extends
// this with name + ttl_seconds. Boolean fields are pointers so we can
// distinguish "absent" from "false".
type PatchWorkspaceRequest struct {
	RequestRepair *bool `json:"request_repair,omitempty"`
}

func (s *Server) handlePatchWorkspace(w http.ResponseWriter, r *http.Request) {
	ak := APIKeyFromContext(r.Context())
	key := chi.URLParam(r, "name_or_id")

	var req PatchWorkspaceRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxRequestBody)).Decode(&req); err != nil {
		writeWorkspaceError(w, http.StatusBadRequest, "invalid JSON body", ActionFixInput, false, nil)
		return
	}
	if req.RequestRepair == nil {
		writeWorkspaceError(w, http.StatusBadRequest,
			"no supported patch fields present",
			ActionFixInput, false, nil)
		return
	}

	// Resolve up-front so 404 maps to the standard envelope before any state
	// transition runs.
	ws, err := s.workspaceMgr.Resolve(r.Context(), ak.ID, key)
	if err != nil {
		s.log.Error("workspace resolve", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	if ws == nil {
		writeWorkspaceError(w, http.StatusNotFound, "workspace not found",
			ActionCreateNewWorkspace, true, nil)
		return
	}

	if *req.RequestRepair {
		err := s.workspaceMgr.RequestRepair(r.Context(), ak.ID, key)
		switch {
		case err == nil:
			_ = s.store.LogAudit(r.Context(), &store.AuditEntry{
				Action:   store.AuditAction("workspace.repaired"),
				APIKeyID: ak.ID,
				Detail:   "id=" + ws.ID + " success=true",
			})
			s.publishEvent("workspace.repaired", map[string]any{"id": ws.ID, "success": true})
			refreshed, _ := s.workspaceMgr.Resolve(r.Context(), ak.ID, key)
			writeJSON(w, http.StatusOK, refreshed)
		case errors.Is(err, workspace.ErrNotNeedsRepair):
			writeWorkspaceError(w, http.StatusConflict,
				"workspace is not in needs_repair state",
				ActionFixInput, false, nil)
		case errors.Is(err, workspace.ErrRepairFailed):
			_ = s.store.LogAudit(r.Context(), &store.AuditEntry{
				Action:   store.AuditAction("workspace.repaired"),
				APIKeyID: ak.ID,
				Detail:   "id=" + ws.ID + " success=false",
			})
			s.publishEvent("workspace.repaired", map[string]any{"id": ws.ID, "success": false})
			writeWorkspaceError(w, http.StatusConflict,
				"repair attempt failed; workspace is not recoverable",
				ActionCreateNewWorkspace, true, nil)
		default:
			s.log.Error("workspace repair", "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		}
		return
	}
}

func (s *Server) handleDeleteWorkspace(w http.ResponseWriter, r *http.Request) {
	ak := APIKeyFromContext(r.Context())
	key := chi.URLParam(r, "name_or_id")
	err := s.workspaceMgr.Delete(r.Context(), ak.ID, key)
	switch {
	case err == nil:
		_ = s.store.LogAudit(r.Context(), &store.AuditEntry{
			Action: store.AuditAction("workspace.deleted"), APIKeyID: ak.ID, Detail: "key=" + key,
		})
		s.publishEvent("workspace.deleted", map[string]any{"key": key, "reason": "user"})
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, workspace.ErrNotFound):
		writeWorkspaceError(w, http.StatusNotFound, "workspace not found",
			ActionCreateNewWorkspace, true, nil)
	case errors.Is(err, workspace.ErrAttached):
		writeWorkspaceError(w, http.StatusConflict,
			"workspace currently attached to a sandbox",
			ActionDetachOtherSandbox, false, nil)
	default:
		s.log.Error("workspace delete", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}
