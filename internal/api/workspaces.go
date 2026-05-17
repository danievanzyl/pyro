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
