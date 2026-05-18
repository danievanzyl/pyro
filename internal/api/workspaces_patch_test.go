package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danievanzyl/pyro/internal/store"
	"github.com/danievanzyl/pyro/internal/workspace"
	"github.com/go-chi/chi/v5"
)

// fsckCtrlFmt is a fakeFmt that also satisfies workspace.FsckRunner so tests
// can drive RequestRepair without a real e2fsck binary.
type fsckCtrlFmt struct {
	fakeFmt
	preen        workspace.FsckResult
	preenErr     error
	repair       workspace.FsckResult
	repairErr    error
	preenCalls   int
	repairCalls  int
}

func (f *fsckCtrlFmt) FsckPreen(path string) (workspace.FsckResult, error) {
	f.preenCalls++
	return f.preen, f.preenErr
}
func (f *fsckCtrlFmt) FsckRepair(path string) (workspace.FsckResult, error) {
	f.repairCalls++
	return f.repair, f.repairErr
}

// setupPatchTestServer mirrors setupWorkspaceTestServer but wires the PATCH
// route and accepts a custom DiskFormatter so tests can control fsck
// behavior.
func setupPatchTestServer(t *testing.T, df workspace.DiskFormatter) (*Server, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.New(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	if err := st.CreateAPIKey(t.Context(), &store.APIKey{ID: "k1", Key: "pk_test", Name: "test"}); err != nil {
		t.Fatal(err)
	}

	mgr, err := workspace.New(workspace.Config{
		Store:     st,
		Formatter: df,
		DataDir:   filepath.Join(dir, "data"),
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	s := &Server{
		store:        st,
		log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		workspaceMgr: mgr,
		eventBus:     NewEventBus(),
	}
	r := chi.NewRouter()
	r.Route("/api/workspaces", func(r chi.Router) {
		r.Post("/", s.handleCreateWorkspace)
		r.Patch("/{name_or_id}", s.handlePatchWorkspace)
		r.Get("/{name_or_id}", s.handleGetWorkspace)
	})
	s.router = r
	return s, st
}

func authReqCtx(method, target, body string) *http.Request {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	ctx := context.WithValue(r.Context(), apiKeyContextKey, &store.APIKey{ID: "k1"})
	return r.WithContext(ctx)
}

func TestPatchWorkspace_RequestRepair_RejectedWhenNotNeedsRepair(t *testing.T) {
	df := &fsckCtrlFmt{}
	s, _ := setupPatchTestServer(t, df)

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReqCtx("POST", "/api/workspaces", `{"name":"demo"}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, authReqCtx("PATCH", "/api/workspaces/demo", `{"request_repair":true}`))
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionFixInput {
		t.Errorf("next_action=%s, want fix_input", env.Error.NextAction)
	}
	if df.repairCalls != 0 {
		t.Errorf("repair called %d times, want 0", df.repairCalls)
	}
}

func TestPatchWorkspace_RequestRepair_SuccessFlipsReady(t *testing.T) {
	df := &fsckCtrlFmt{repair: workspace.FsckResult{OK: true}}
	s, st := setupPatchTestServer(t, df)

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReqCtx("POST", "/api/workspaces", `{"name":"demo"}`))
	var ws store.Workspace
	_ = json.Unmarshal(w.Body.Bytes(), &ws)

	// Force needs_repair state.
	if err := st.SetWorkspaceRepairState(t.Context(), ws.ID,
		store.WorkspaceStatusNeedsRepair, workspace.RepairReasonFsckPreenRefused); err != nil {
		t.Fatal(err)
	}

	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, authReqCtx("PATCH", "/api/workspaces/demo", `{"request_repair":true}`))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	got, _ := st.GetWorkspaceByID(t.Context(), ws.ID)
	if got.Status != store.WorkspaceStatusReady {
		t.Errorf("status=%s, want ready", got.Status)
	}
	if got.RepairReason != "" {
		t.Errorf("repair_reason=%q, want empty", got.RepairReason)
	}
	if df.repairCalls != 1 {
		t.Errorf("repair calls=%d", df.repairCalls)
	}
}

func TestPatchWorkspace_RequestRepair_FailureMarksRepairFailed(t *testing.T) {
	df := &fsckCtrlFmt{repair: workspace.FsckResult{OK: false, Output: "irreparable"}}
	s, st := setupPatchTestServer(t, df)

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReqCtx("POST", "/api/workspaces", `{"name":"demo"}`))
	var ws store.Workspace
	_ = json.Unmarshal(w.Body.Bytes(), &ws)

	if err := st.SetWorkspaceRepairState(t.Context(), ws.ID,
		store.WorkspaceStatusNeedsRepair, workspace.RepairReasonFsckPreenRefused); err != nil {
		t.Fatal(err)
	}

	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, authReqCtx("PATCH", "/api/workspaces/demo", `{"request_repair":true}`))
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionCreateNewWorkspace || !env.Error.Terminal {
		t.Fatalf("envelope=%+v want create_new_workspace+terminal", env.Error)
	}
	got, _ := st.GetWorkspaceByID(t.Context(), ws.ID)
	if got.Status != store.WorkspaceStatusNeedsRepair {
		t.Errorf("status=%s, want needs_repair", got.Status)
	}
	if !workspace.IsRepairFailed(got.RepairReason) {
		t.Errorf("repair_reason=%q, want repair_failed: prefix", got.RepairReason)
	}
}

func TestPatchWorkspace_NotFound(t *testing.T) {
	s, _ := setupPatchTestServer(t, &fsckCtrlFmt{})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReqCtx("PATCH", "/api/workspaces/nope", `{"request_repair":true}`))
	if w.Code != http.StatusNotFound {
		t.Fatalf("status=%d", w.Code)
	}
}

func TestPatchWorkspace_NoOpBodyReturns400(t *testing.T) {
	s, _ := setupPatchTestServer(t, &fsckCtrlFmt{})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReqCtx("POST", "/api/workspaces", `{"name":"demo"}`))

	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, authReqCtx("PATCH", "/api/workspaces/demo", `{}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", w.Code)
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionFixInput {
		t.Errorf("envelope=%+v", env.Error)
	}
}
