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

// setupSandboxAttachTestServer builds a minimal server with only the
// workspace manager wired so we can exercise the pre-spawn portion of
// handleCreateSandbox (workspace state checks). It does not wire a sandbox
// manager; tests must short-circuit before manager.CreateSandbox is called.
func setupSandboxAttachTestServer(t *testing.T) (*Server, *store.Store, *workspace.Manager) {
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
	r.Post("/api/sandboxes", s.handleCreateSandbox)
	s.router = r
	return s, st, mgr
}

func sandboxAuthReq(body string) *http.Request {
	r := httptest.NewRequest("POST", "/api/sandboxes", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(r.Context(), apiKeyContextKey, &store.APIKey{ID: "k1"})
	return r.WithContext(ctx)
}

func TestCreateSandbox_WorkspaceNotFound_TerminalEnvelope(t *testing.T) {
	s, _, _ := setupSandboxAttachTestServer(t)

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, sandboxAuthReq(`{"ttl":60,"workspace":"nope"}`))
	if w.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionCreateNewWorkspace || !env.Error.Terminal {
		t.Errorf("envelope=%+v want create_new_workspace+terminal", env.Error)
	}
}

func TestCreateSandbox_WorkspaceNeedsRepair_RequestRepairEnvelope(t *testing.T) {
	s, st, mgr := setupSandboxAttachTestServer(t)
	ws, err := mgr.Create(t.Context(), "k1", workspace.CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	// Mark needs_repair with a fresh (non-repair_failed) reason.
	if err := st.SetWorkspaceRepairState(t.Context(), ws.ID,
		store.WorkspaceStatusNeedsRepair, workspace.RepairReasonFsckPreenRefused); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, sandboxAuthReq(`{"ttl":60,"workspace":"demo"}`))
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionRequestRepair || env.Error.Terminal {
		t.Errorf("envelope=%+v want request_repair+!terminal", env.Error)
	}
}

func TestCreateSandbox_WorkspaceRepairFailed_TerminalCreateNew(t *testing.T) {
	s, st, mgr := setupSandboxAttachTestServer(t)
	ws, err := mgr.Create(t.Context(), "k1", workspace.CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetWorkspaceRepairState(t.Context(), ws.ID,
		store.WorkspaceStatusNeedsRepair,
		workspace.RepairFailedPrefix+workspace.RepairReasonFsckPreenRefused); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, sandboxAuthReq(`{"ttl":60,"workspace":"demo"}`))
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionCreateNewWorkspace || !env.Error.Terminal {
		t.Errorf("envelope=%+v want create_new_workspace+terminal", env.Error)
	}
}

func TestCreateSandbox_WorkspaceAlreadyAttached_DetachOther(t *testing.T) {
	s, st, mgr := setupSandboxAttachTestServer(t)
	ws, err := mgr.Create(t.Context(), "k1", workspace.CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AcquireWorkspaceAttachLock(t.Context(), ws.ID, "sb-x"); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, sandboxAuthReq(`{"ttl":60,"workspace":"demo"}`))
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionDetachOtherSandbox || env.Error.Terminal {
		t.Errorf("envelope=%+v want detach_other_sandbox", env.Error)
	}
}

func TestParseUnmountTimeout(t *testing.T) {
	cases := []struct {
		raw    string
		ok     bool
		wantMs int
	}{
		{"", true, int(defaultUnmountTimeout / 1000000)},
		{"10s", true, 10000},
		{"500ms", true, 500},
		{"31s", false, 0},
		{"0s", false, 0},
		{"-1s", false, 0},
		{"not-a-duration", false, 0},
	}
	for _, c := range cases {
		d, ok, _ := parseUnmountTimeout(c.raw)
		if ok != c.ok {
			t.Errorf("parseUnmountTimeout(%q) ok=%v, want %v", c.raw, ok, c.ok)
			continue
		}
		if ok && int(d/1000000) != c.wantMs {
			t.Errorf("parseUnmountTimeout(%q) = %v, want %dms", c.raw, d, c.wantMs)
		}
	}
}
