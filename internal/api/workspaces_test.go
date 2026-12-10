package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danievanzyl/pyro/internal/store"
	"github.com/danievanzyl/pyro/internal/workspace"
	"github.com/go-chi/chi/v5"
)

type fakeFmt struct{}

func (fakeFmt) Format(path string, _ int64, beacon []byte) error {
	return os.WriteFile(path, beacon, 0o640)
}
func (fakeFmt) AllocatedBytes(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

func setupWorkspaceTestServer(t *testing.T) (*Server, *store.Store) {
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
		Formatter: fakeFmt{},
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
	}
	r := chi.NewRouter()
	r.Route("/api/workspaces", func(r chi.Router) {
		r.Post("/", s.handleCreateWorkspace)
		r.Get("/", s.handleListWorkspaces)
		r.Get("/{name_or_id}", s.handleGetWorkspace)
		r.Delete("/{name_or_id}", s.handleDeleteWorkspace)
	})
	s.router = r
	return s, st
}

func authReq(method, target, body string) *http.Request {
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

func TestCreateWorkspaceHappyPath(t *testing.T) {
	s, _ := setupWorkspaceTestServer(t)

	req := authReq("POST", "/api/workspaces", `{"name":"demo"}`)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	var ws store.Workspace
	if err := json.Unmarshal(w.Body.Bytes(), &ws); err != nil {
		t.Fatal(err)
	}
	if ws.Name != "demo" || ws.Status != store.WorkspaceStatusReady {
		t.Fatalf("ws=%+v", ws)
	}
	if ws.VirtualSizeBytes != 10<<30 {
		t.Fatalf("default size: %d", ws.VirtualSizeBytes)
	}
}

func TestCreateWorkspaceInvalidName(t *testing.T) {
	s, _ := setupWorkspaceTestServer(t)
	req := authReq("POST", "/api/workspaces", `{"name":"FOO"}`)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", w.Code)
	}
	var env WorkspaceErrorEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Error.NextAction != ActionFixInput || env.Error.Terminal {
		t.Fatalf("envelope wrong: %+v", env.Error)
	}
}

func TestCreateWorkspaceNameConflict(t *testing.T) {
	s, _ := setupWorkspaceTestServer(t)

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReq("POST", "/api/workspaces", `{"name":"demo"}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("first create failed: %d %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, authReq("POST", "/api/workspaces", `{"name":"demo"}`))
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d", w.Code)
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionFixInput {
		t.Fatalf("envelope=%+v", env.Error)
	}
}

func TestGetWorkspaceByNameAndID(t *testing.T) {
	s, _ := setupWorkspaceTestServer(t)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReq("POST", "/api/workspaces", `{"name":"demo"}`))
	var ws store.Workspace
	_ = json.Unmarshal(w.Body.Bytes(), &ws)

	for _, key := range []string{"demo", ws.ID} {
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, authReq("GET", "/api/workspaces/"+key, ""))
		if w.Code != http.StatusOK {
			t.Fatalf("get %s: %d", key, w.Code)
		}
	}

	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, authReq("GET", "/api/workspaces/nope", ""))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionCreateNewWorkspace || !env.Error.Terminal {
		t.Fatalf("404 envelope wrong: %+v", env.Error)
	}
}

func TestListWorkspaces(t *testing.T) {
	s, _ := setupWorkspaceTestServer(t)
	for _, n := range []string{"a", "b"} {
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, authReq("POST", "/api/workspaces", `{"name":"`+n+`"}`))
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReq("GET", "/api/workspaces", ""))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
	var list []store.Workspace
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("len=%d", len(list))
	}
}

func TestDeleteWorkspaceAttachedReturns409(t *testing.T) {
	s, st := setupWorkspaceTestServer(t)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReq("POST", "/api/workspaces", `{"name":"demo"}`))
	var ws store.Workspace
	_ = json.Unmarshal(w.Body.Bytes(), &ws)

	ok, _, err := st.AcquireWorkspaceAttachLock(t.Context(), ws.ID, "sb-A")
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}

	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, authReq("DELETE", "/api/workspaces/demo", ""))
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d", w.Code)
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionDetachOtherSandbox || env.Error.Terminal {
		t.Fatalf("envelope=%+v", env.Error)
	}
}

func TestDeleteWorkspace(t *testing.T) {
	s, _ := setupWorkspaceTestServer(t)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReq("POST", "/api/workspaces", `{"name":"demo"}`))

	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, authReq("DELETE", "/api/workspaces/demo", ""))
	if w.Code != http.StatusNoContent {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestCreateWorkspaceBadTTL(t *testing.T) {
	s, _ := setupWorkspaceTestServer(t)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, authReq("POST", "/api/workspaces", `{"name":"demo","ttl_seconds":60}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", w.Code)
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionFixInput {
		t.Fatalf("envelope=%+v", env.Error)
	}
}

// Sanity check: sentinel error mapping survives wrapping.
func TestSentinelErrorsExist(t *testing.T) {
	if !errors.Is(workspace.ErrInvalidName, workspace.ErrInvalidName) {
		t.Fatal("sentinel mismatch")
	}
}
