package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/danievanzyl/pyro/internal/observability"
	"github.com/danievanzyl/pyro/internal/protocol"
	"github.com/danievanzyl/pyro/internal/sandbox"
	"github.com/danievanzyl/pyro/internal/sandbox/imagestate"
	"github.com/danievanzyl/pyro/internal/store"
	"github.com/danievanzyl/pyro/internal/workspace"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// validName matches safe image/resource names: alphanumeric start, then alphanumeric/dot/hyphen/underscore, max 64 chars.
var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// maxRequestBody limits JSON request body size to prevent OOM from oversized payloads.
const maxRequestBody = 1 << 20 // 1 MiB

// isReservedWorkspacePath reports whether p targets the Pyro-reserved
// /workspace/.pyro/ namespace. Used to refuse writes to the identity beacon
// and any future metadata under that prefix. Path is cleaned first so
// traversal segments can't sneak past the prefix check.
func isReservedWorkspacePath(p string) bool {
	cleaned := path.Clean("/" + strings.TrimLeft(p, "/"))
	return cleaned == "/workspace/.pyro" || strings.HasPrefix(cleaned, "/workspace/.pyro/")
}

// validateEnvKeys rejects env var keys that contain '=' or are empty.
func validateEnvKeys(env map[string]string) string {
	for k := range env {
		if k == "" {
			return "env key must not be empty"
		}
		if strings.Contains(k, "=") {
			return "env key must not contain '='"
		}
		if strings.ContainsAny(k, "\x00") {
			return "env key must not contain null bytes"
		}
	}
	return ""
}

// ServerConfig holds optional dependencies for the API server.
type ServerConfig struct {
	Metrics      *observability.Metrics
	Quota        *QuotaEnforcer
	ImageMgr     *sandbox.ImageManager
	UIFS         fs.FS // embedded SvelteKit build
	EventBus     *EventBus
	Pool         *sandbox.Pool
	WorkspaceMgr *workspace.Manager
}

// sandboxManager is the part of sandbox.Manager the handlers use. It is an
// interface so tests can run the create path without Firecracker.
type sandboxManager interface {
	ActiveCount() int
	CreateSandbox(ctx context.Context, apiKeyID, image string, ttl time.Duration, res sandbox.VMResources) (*store.Sandbox, error)
	DestroySandbox(ctx context.Context, id string) error
	DestroySandboxDetached(ctx context.Context, id string, cleanDetach bool) error
	AttachWorkspaceInVM(ctx context.Context, sandboxID, mountPoint, expectedWorkspaceID string) (*sandbox.AttachWorkspaceResult, error)
	DetachWorkspaceInVM(ctx context.Context, sandboxID, mountPoint string) error
	ExecInSandbox(ctx context.Context, id string, req *protocol.ExecRequest) (*protocol.ExecResponse, error)
	WriteFileInSandbox(ctx context.Context, id string, req *protocol.FileWriteRequest) (*protocol.FileWriteResponse, error)
	ReadFileFromSandbox(ctx context.Context, id string, req *protocol.FileReadRequest) (*protocol.FileReadResponse, error)
}

// Server is the HTTP API server.
type Server struct {
	manager      sandboxManager
	store        *store.Store
	log          *slog.Logger
	router       chi.Router
	metrics      *observability.Metrics
	quota        *QuotaEnforcer
	imageMgr     *sandbox.ImageManager
	uiFS         fs.FS
	eventBus     *EventBus
	pool         *sandbox.Pool
	workspaceMgr *workspace.Manager
}

// NewServer creates an API server.
func NewServer(manager *sandbox.Manager, st *store.Store, log *slog.Logger, cfg *ServerConfig) *Server {
	s := &Server{
		manager: manager,
		store:   st,
		log:     log,
	}
	if cfg != nil {
		s.metrics = cfg.Metrics
		s.quota = cfg.Quota
		s.imageMgr = cfg.ImageMgr
		s.uiFS = cfg.UIFS
		s.eventBus = cfg.EventBus
		s.pool = cfg.Pool
		s.workspaceMgr = cfg.WorkspaceMgr
	}
	s.setupRoutes()
	return s
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	return s.router
}

func (s *Server) setupRoutes() {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	if s.metrics != nil {
		r.Use(MetricsMiddleware(s.metrics))
	}

	// All API routes under /api/ prefix.
	r.Route("/api", func(r chi.Router) {
		// Health check (unauthenticated).
		r.Get("/health", s.handleHealth)

		// Authenticated routes.
		r.Group(func(r chi.Router) {
			r.Use(AuthMiddleware(s.store))

			r.Post("/sandboxes", s.handleCreateSandbox)
			r.Get("/sandboxes", s.handleListSandboxes)
			r.Get("/sandboxes/{id}", s.handleGetSandbox)
			r.Delete("/sandboxes/{id}", s.handleDeleteSandbox)
			r.Post("/sandboxes/{id}/exec", s.handleExecInSandbox)
			r.Put("/sandboxes/{id}/files/*", s.handleFileWrite)
			r.Get("/sandboxes/{id}/files/*", s.handleFileRead)

			if s.workspaceMgr != nil {
				r.Post("/workspaces", s.handleCreateWorkspace)
				r.Get("/workspaces", s.handleListWorkspaces)
				r.Get("/workspaces/{name_or_id}", s.handleGetWorkspace)
				r.Patch("/workspaces/{name_or_id}", s.handlePatchWorkspace)
				r.Delete("/workspaces/{name_or_id}", s.handleDeleteWorkspace)
			}
		})

		// Authenticated image + audit + key routes.
		r.Group(func(r chi.Router) {
			r.Use(AuthMiddleware(s.store))
			if s.imageMgr != nil {
				SetupImageRoutes(r, s.imageMgr)
			}
			SetupAuditRoutes(r, s.store)
			SetupKeyRoutes(r, s.store)
		})

		// WebSocket routes (auth via query param, not middleware).
		SetupWebSocketRoutes(r, s.manager, s.store, s.log)

		// SSE event stream (auth via query param).
		if s.eventBus != nil {
			SetupSSERoutes(r, s.eventBus, s.store, s.log)
		}
	})

	// Backward compat: /health without /api prefix.
	r.Get("/health", s.handleHealth)

	// Prometheus metrics endpoint.
	if s.metrics != nil {
		r.Handle("/metrics", promhttp.Handler())
	}

	// Embedded UI (must be last — catch-all for SPA routing).
	if s.uiFS != nil {
		SetupUIRoutes(r, s.uiFS)
	}

	s.router = r
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{
		"status":           "ok",
		"active_sandboxes": s.manager.ActiveCount(),
	}
	if s.pool != nil {
		resp["pool_stats"] = s.pool.Stats()
	}
	writeJSON(w, http.StatusOK, resp)
}

// CreateSandboxRequest is the request body for POST /sandboxes.
type CreateSandboxRequest struct {
	TTL            int    `json:"ttl"`                        // seconds
	Image          string `json:"image"`                      // rootfs image name (default: "default")
	VCPU           int    `json:"vcpu,omitempty"`             // vCPU count (0 = image/server default)
	MemMiB         int    `json:"mem_mib,omitempty"`          // memory in MiB (0 = image/server default)
	ScratchSizeMiB int    `json:"scratch_size_mib,omitempty"` // ephemeral scratch disk in MiB (0 = none)
	Workspace      string `json:"workspace,omitempty"`        // Workspace name or UUID to attach as /workspace
}

func (s *Server) handleCreateSandbox(w http.ResponseWriter, r *http.Request) {
	var req CreateSandboxRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxRequestBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	if req.TTL <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ttl must be > 0 (seconds)"})
		return
	}
	if req.TTL > 86400 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ttl must be <= 86400 (24 hours)"})
		return
	}

	image := req.Image
	if image == "" {
		image = "default"
	}
	if !validName.MatchString(image) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid image name"})
		return
	}

	// Refuse to boot against an image whose pull is still in flight or has
	// failed — the rootfs file may be missing or partial.
	if s.imageMgr != nil {
		if info := s.imageMgr.Status(image); info != nil && info.Status != imagestate.StatusReady {
			body := map[string]string{
				"error":  "image is not ready",
				"image":  image,
				"status": string(info.Status),
			}
			if info.Error != "" {
				body["reason"] = info.Error
			}
			writeJSON(w, http.StatusConflict, body)
			return
		}
	}

	ak := APIKeyFromContext(r.Context())
	ttl := time.Duration(req.TTL) * time.Second

	// Resolve Workspace early — fail fast before VM spawn if invalid/missing.
	// Lock acquisition happens after the sandbox row exists so we can record
	// the holding sandbox_id atomically. ADR-0008 covers why we keep the
	// workspace separate from the rootfs.
	var ws *store.Workspace
	if req.Workspace != "" {
		if s.workspaceMgr == nil {
			writeWorkspaceError(w, http.StatusBadRequest,
				"workspaces are not enabled on this server",
				ActionFixInput, false, nil)
			return
		}
		var err error
		ws, err = s.workspaceMgr.Resolve(r.Context(), ak.ID, req.Workspace)
		if err != nil {
			s.log.Error("workspace resolve", "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		if ws == nil {
			writeWorkspaceError(w, http.StatusNotFound,
				"workspace not found", ActionCreateNewWorkspace, true, nil)
			return
		}
		switch ws.Status {
		case store.WorkspaceStatusReady:
			// proceed
		case store.WorkspaceStatusAttached:
			writeWorkspaceError(w, http.StatusConflict,
				"workspace already attached to another sandbox",
				ActionDetachOtherSandbox, false,
				map[string]any{"holding_sandbox_id": ws.AttachedSandboxID})
			return
		case store.WorkspaceStatusNeedsRepair:
			// ADR-0009: distinguish "first time we hit this" from "we already
			// tried to repair and the disk is unrecoverable". The PATCH
			// request_repair path tags repair_reason with RepairFailedPrefix
			// after a failed FsckRepair; we flip the envelope to terminal+
			// create_new_workspace in that case so agents don't loop on
			// PATCH repair forever.
			if workspace.IsRepairFailed(ws.RepairReason) {
				writeWorkspaceError(w, http.StatusConflict,
					"workspace is unrecoverable; create a new one",
					ActionCreateNewWorkspace, true, nil)
				return
			}
			writeWorkspaceError(w, http.StatusConflict,
				"workspace needs repair",
				ActionRequestRepair, false, nil)
			return
		case store.WorkspaceStatusDeleting, store.WorkspaceStatusCreating:
			writeWorkspaceError(w, http.StatusConflict,
				"workspace not in attachable state",
				ActionWait, false, nil)
			return
		}

		// Pre-attach safety check (issue #7): if the previous detach was
		// unclean, run FsckPreen now — before the VM spawns and locks the
		// disk file. Preen refusal flips the workspace to needs_repair and
		// returns the request_repair envelope; the VM never spawns. Errors
		// other than the structured refusal are surfaced as 500.
		if err := s.workspaceMgr.PrepareAttach(r.Context(), ws.ID); err != nil {
			if errors.Is(err, workspace.ErrPreenRefused) {
				writeWorkspaceError(w, http.StatusConflict,
					"workspace needs repair",
					ActionRequestRepair, false, nil)
				return
			}
			s.log.Error("prepare attach", "id", ws.ID, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
	}

	// Quota check.
	if s.quota != nil {
		if err := s.quota.CheckCreateQuota(r.Context(), ak.ID, req.TTL); err != nil {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
			return
		}
	}

	start := time.Now()
	wsDiskPath := ""
	if ws != nil {
		wsDiskPath = ws.DiskPath
	}
	sb, err := s.manager.CreateSandbox(r.Context(), ak.ID, image, ttl, sandbox.VMResources{
		VCPU:              req.VCPU,
		MemMiB:            req.MemMiB,
		ScratchSizeMiB:    req.ScratchSizeMiB,
		WorkspaceDiskPath: wsDiskPath,
	})
	if err != nil {
		s.log.Error("create sandbox failed", "err", err)
		if s.metrics != nil {
			reason := "internal"
			if isCapacityError(err) {
				reason = "capacity"
			}
			s.metrics.RecordCreateFailed(r.Context(), image, reason)
		}
		if isCapacityError(err) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create sandbox"})
		return
	}

	// Record metrics.
	if s.metrics != nil {
		s.metrics.RecordSandboxCreated(r.Context(), image, time.Since(start))
	}

	// Acquire Workspace attach lock now that we have a sandbox ID, then
	// tell the in-VM agent to mount the data disk. Cold-boot path declares
	// the drive in the FC config (see buildDrivesJSON in internal/sandbox);
	// the vsock attach hands the agent the device + mount point so it can
	// mount + read the beacon. ADR-0008 covers the two-disk split.
	if ws != nil {
		if err := s.workspaceMgr.AcquireAttach(r.Context(), ws.ID, sb.ID); err != nil {
			// Roll back the sandbox so the caller can retry cleanly.
			_ = s.manager.DestroySandbox(r.Context(), sb.ID)
			var ce *workspace.AttachConflictError
			if errors.As(err, &ce) {
				writeWorkspaceError(w, http.StatusConflict,
					"workspace already attached to another sandbox",
					ActionDetachOtherSandbox, false,
					map[string]any{"holding_sandbox_id": ce.HoldingSandboxID})
				return
			}
			s.log.Error("workspace attach", "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}

		result, err := s.manager.AttachWorkspaceInVM(r.Context(), sb.ID, "/workspace", ws.ID)
		if err != nil {
			// VM-side mount failed — release the lock and tear down so the
			// caller can retry. The disk file is left intact; lock release
			// records this as an unclean detach (preen runs on next attach
			// once slice 7 lands).
			_ = s.workspaceMgr.ReleaseAttach(r.Context(), ws.ID, false)
			_ = s.manager.DestroySandbox(r.Context(), sb.ID)
			s.log.Error("attach workspace in vm", "id", ws.ID, "sandbox", sb.ID, "err", err)
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "attach workspace: " + err.Error()})
			return
		}
		if result.CreatedMountpoint && s.metrics != nil {
			s.metrics.RecordWorkspaceImageMissingMountpoint(r.Context(), image)
		}
		// Beacon identity check (issue #7): the agent reads
		// /workspace/.pyro/workspace.json and acks the embedded workspace_id.
		// A mismatch, or no beacon at all (every workspace gets one when it is
		// created, and an empty one means the agent mounted another disk),
		// means the host's disk file was swapped with another
		// Workspace's (file-shuffle, restore bug, manual fiddling). We
		// transition to needs_repair with identity_mismatch, tear the
		// sandbox down, and surface request_repair. The agent does NOT
		// write to the disk before this check — its only operation was
		// reading the beacon.
		if result.BeaconWorkspaceID != ws.ID {
			s.log.Warn("workspace beacon id mismatch",
				"expected", ws.ID, "got", result.BeaconWorkspaceID, "sandbox", sb.ID)
			// Best-effort unmount before tearing down the VM.
			_ = s.manager.DetachWorkspaceInVM(r.Context(), sb.ID, "/workspace")
			_ = s.workspaceMgr.ReleaseAttach(r.Context(), ws.ID, false)
			if mrErr := s.workspaceMgr.MarkNeedsRepair(r.Context(), ws.ID, workspace.RepairReasonIdentityMismatch); mrErr != nil {
				s.log.Error("mark needs_repair identity_mismatch", "id", ws.ID, "err", mrErr)
			}
			_ = s.manager.DestroySandbox(r.Context(), sb.ID)
			s.publishEvent("workspace.needs_repair", map[string]any{
				"id": ws.ID, "reason": workspace.RepairReasonIdentityMismatch,
			})
			writeWorkspaceError(w, http.StatusConflict,
				"workspace identity mismatch",
				ActionRequestRepair, false,
				map[string]any{"reason": workspace.RepairReasonIdentityMismatch})
			return
		}
		s.publishEvent("workspace.attached", map[string]any{"id": ws.ID, "sandbox_id": sb.ID})
	}

	// Audit log + SSE event.
	_ = s.store.LogAudit(r.Context(), &store.AuditEntry{
		Action:    store.AuditSandboxCreated,
		APIKeyID:  ak.ID,
		SandboxID: sb.ID,
		Detail:    fmt.Sprintf("image=%s ttl=%ds", image, req.TTL),
	})
	s.publishEvent("sandbox.created", sb)

	writeJSON(w, http.StatusCreated, sb)
}

func (s *Server) handleListSandboxes(w http.ResponseWriter, r *http.Request) {
	ak := APIKeyFromContext(r.Context())
	sandboxes, err := s.store.ListSandboxes(r.Context(), ak.ID)
	if err != nil {
		s.log.Error("list sandboxes failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list sandboxes"})
		return
	}
	if sandboxes == nil {
		sandboxes = []*store.Sandbox{}
	}
	writeJSON(w, http.StatusOK, sandboxes)
}

func (s *Server) handleGetSandbox(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	sb, err := s.store.GetSandbox(r.Context(), id)
	if err != nil {
		s.log.Error("get sandbox failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	if sb == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sandbox not found"})
		return
	}

	// Check ownership.
	ak := APIKeyFromContext(r.Context())
	if sb.APIKeyID != ak.ID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sandbox not found"})
		return
	}

	writeJSON(w, http.StatusOK, sb)
}

// defaultUnmountTimeout is the slice-7 default for the workspace detach ack
// deadline. Callers can override per request via ?unmount_timeout=, bounded
// by maxUnmountTimeout. See issue #7 acceptance criteria.
const (
	defaultUnmountTimeout = 3 * time.Second
	maxUnmountTimeout     = 30 * time.Second
)

// parseUnmountTimeout reads ?unmount_timeout=Xs (Go duration string) and
// validates against [1ms, maxUnmountTimeout]. Empty string returns the
// default. Returns (0, false, _) on invalid input so the caller can emit the
// fix_input envelope.
func parseUnmountTimeout(raw string) (time.Duration, bool, error) {
	if raw == "" {
		return defaultUnmountTimeout, true, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, false, err
	}
	if d <= 0 || d > maxUnmountTimeout {
		return 0, false, fmt.Errorf("unmount_timeout must be in (0s, %s]", maxUnmountTimeout)
	}
	return d, true, nil
}

func (s *Server) handleDeleteSandbox(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	// Parse unmount_timeout up-front so an invalid value returns 400 before
	// we touch the manager / VM.
	unmountTimeout, ok, err := parseUnmountTimeout(r.URL.Query().Get("unmount_timeout"))
	if !ok {
		writeWorkspaceError(w, http.StatusBadRequest,
			"invalid unmount_timeout: "+err.Error(),
			ActionFixInput, false, nil)
		return
	}

	// Check existence and ownership.
	sb, err := s.store.GetSandbox(r.Context(), id)
	if err != nil {
		s.log.Error("get sandbox failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	if sb == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sandbox not found"})
		return
	}

	ak := APIKeyFromContext(r.Context())
	if sb.APIKeyID != ak.ID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sandbox not found"})
		return
	}

	// In-VM detach BEFORE we kill the VM so the agent can sync + umount
	// cleanly. We bound the wait by unmountTimeout so a hung agent doesn't
	// stall the destroy path forever. Timeout → cleanDetach=false; the next
	// attach will run FsckPreen.
	var attachedWS *store.Workspace
	cleanDetach := false
	if s.workspaceMgr != nil {
		attachedWS, _ = s.store.GetWorkspaceBySandbox(r.Context(), id)
		if attachedWS != nil {
			detachCtx, cancel := context.WithTimeout(r.Context(), unmountTimeout)
			if err := s.manager.DetachWorkspaceInVM(detachCtx, id, "/workspace"); err != nil {
				s.log.Warn("workspace detach in vm", "id", attachedWS.ID, "sandbox", id, "err", err)
			} else {
				cleanDetach = true
			}
			cancel()
		}
	}

	// DestroySandboxDetached releases the attach lock once the VM is gone and
	// records `cleanDetach` so the next attach knows whether to run FsckPreen.
	if err := s.manager.DestroySandboxDetached(r.Context(), id, cleanDetach); err != nil {
		s.log.Error("destroy sandbox failed", "id", id, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to destroy sandbox"})
		return
	}
	if attachedWS != nil {
		s.publishEvent("workspace.detached", map[string]any{
			"id": attachedWS.ID, "sandbox_id": id, "clean": cleanDetach,
		})
	}

	if s.metrics != nil {
		s.metrics.RecordSandboxDestroyed(r.Context(), "manual", sb.RemainingTTL())
	}
	_ = s.store.LogAudit(r.Context(), &store.AuditEntry{
		Action: store.AuditSandboxDestroyed, APIKeyID: ak.ID, SandboxID: id, Detail: "reason=manual",
	})
	s.publishEvent("sandbox.destroyed", map[string]string{"id": id, "reason": "manual"})

	w.WriteHeader(http.StatusNoContent)
}

// ExecRequest is the request body for POST /sandboxes/:id/exec.
type ExecRequest struct {
	Command []string          `json:"command"`
	Env     map[string]string `json:"env,omitempty"`
	WorkDir string            `json:"workdir,omitempty"`
	Timeout int               `json:"timeout,omitempty"` // seconds
}

func (s *Server) handleExecInSandbox(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	// Check ownership.
	sb, err := s.store.GetSandbox(r.Context(), id)
	if err != nil {
		s.log.Error("get sandbox failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	if sb == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sandbox not found"})
		return
	}
	ak := APIKeyFromContext(r.Context())
	if sb.APIKeyID != ak.ID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sandbox not found"})
		return
	}
	if sb.IsExpired() {
		writeJSON(w, http.StatusGone, map[string]string{"error": "sandbox has expired"})
		return
	}
	if sb.State != store.StateRunning {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "sandbox is not running"})
		return
	}

	var req ExecRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxRequestBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if len(req.Command) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "command is required"})
		return
	}
	if msg := validateEnvKeys(req.Env); msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}

	protoReq := &protocol.ExecRequest{
		Command: req.Command,
		Env:     req.Env,
		WorkDir: req.WorkDir,
		Timeout: req.Timeout,
	}

	start := time.Now()
	resp, err := s.manager.ExecInSandbox(r.Context(), id, protoReq)
	if err != nil {
		s.log.Error("exec failed", "id", id, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "exec failed: " + err.Error()})
		return
	}

	if s.metrics != nil {
		s.metrics.RecordExec(r.Context(), time.Since(start), resp.ExitCode)
	}
	_ = s.store.LogAudit(r.Context(), &store.AuditEntry{
		Action: store.AuditSandboxExec, APIKeyID: ak.ID, SandboxID: id,
		Detail: fmt.Sprintf("cmd=%s exit=%d", strings.Join(req.Command, " "), resp.ExitCode),
	})
	s.publishEvent("sandbox.exec", map[string]any{"sandbox_id": id, "exit_code": resp.ExitCode})

	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleFileWrite(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	filePath := "/" + chi.URLParam(r, "*")

	if isReservedWorkspacePath(filePath) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "path is reserved by pyro: " + filePath})
		return
	}

	if ok := s.requireRunningSandbox(w, r, id); !ok {
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 50*1024*1024)) // 50MB max
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "read body: " + err.Error()})
		return
	}

	contentType := r.Header.Get("Content-Type")
	binary := contentType != "" && !strings.HasPrefix(contentType, "text/")

	var content string
	if binary {
		content = base64.StdEncoding.EncodeToString(body)
	} else {
		content = string(body)
	}

	protoReq := &protocol.FileWriteRequest{
		Path:    filePath,
		Content: content,
		Mode:    0644,
		Binary:  binary,
	}

	resp, err := s.manager.WriteFileInSandbox(r.Context(), id, protoReq)
	if err != nil {
		s.log.Error("file write failed", "id", id, "path", filePath, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "file write failed: " + err.Error()})
		return
	}

	ak := APIKeyFromContext(r.Context())
	_ = s.store.LogAudit(r.Context(), &store.AuditEntry{
		Action: store.AuditSandboxFileWrite, APIKeyID: ak.ID, SandboxID: id,
		Detail: fmt.Sprintf("path=%s bytes=%d", filePath, resp.BytesWritten),
	})

	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleFileRead(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	filePath := "/" + chi.URLParam(r, "*")

	if ok := s.requireRunningSandbox(w, r, id); !ok {
		return
	}

	protoReq := &protocol.FileReadRequest{Path: filePath}
	resp, err := s.manager.ReadFileFromSandbox(r.Context(), id, protoReq)
	if err != nil {
		s.log.Error("file read failed", "id", id, "path", filePath, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "file read failed: " + err.Error()})
		return
	}

	data, err := base64.StdEncoding.DecodeString(resp.Content)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "decode content"})
		return
	}

	ak := APIKeyFromContext(r.Context())
	_ = s.store.LogAudit(r.Context(), &store.AuditEntry{
		Action: store.AuditSandboxFileRead, APIKeyID: ak.ID, SandboxID: id,
		Detail: fmt.Sprintf("path=%s size=%d", filePath, resp.Size),
	})

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-File-Mode", fmt.Sprintf("%o", resp.Mode))
	w.Header().Set("X-File-Size", fmt.Sprintf("%d", resp.Size))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// requireRunningSandbox validates ownership and state, writes error response if invalid.
func (s *Server) requireRunningSandbox(w http.ResponseWriter, r *http.Request, id string) bool {
	sb, err := s.store.GetSandbox(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return false
	}
	if sb == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sandbox not found"})
		return false
	}
	ak := APIKeyFromContext(r.Context())
	if sb.APIKeyID != ak.ID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sandbox not found"})
		return false
	}
	if sb.IsExpired() {
		writeJSON(w, http.StatusGone, map[string]string{"error": "sandbox has expired"})
		return false
	}
	if sb.State != store.StateRunning {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "sandbox is not running"})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func isCapacityError(err error) bool {
	return errors.Is(err, sandbox.ErrAtCapacity)
}

func (s *Server) publishEvent(eventType string, data any) {
	if s.eventBus != nil {
		s.eventBus.Publish(eventType, data)
	}
}
