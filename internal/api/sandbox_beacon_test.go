package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/danievanzyl/pyro/internal/protocol"
	"github.com/danievanzyl/pyro/internal/sandbox"
	"github.com/danievanzyl/pyro/internal/store"
	"github.com/danievanzyl/pyro/internal/workspace"
)

// fakeSandboxManager stands in for sandbox.Manager so handleCreateSandbox can
// run past the VM spawn without Firecracker.
type fakeSandboxManager struct {
	beaconID  string
	destroyed []string
}

func (f *fakeSandboxManager) ActiveCount() int { return 0 }

func (f *fakeSandboxManager) CreateSandbox(_ context.Context, apiKeyID, image string, _ time.Duration, _ sandbox.VMResources) (*store.Sandbox, error) {
	return &store.Sandbox{ID: "sb-new", APIKeyID: apiKeyID, Image: image}, nil
}

func (f *fakeSandboxManager) AttachWorkspaceInVM(context.Context, string, string, string) (*sandbox.AttachWorkspaceResult, error) {
	return &sandbox.AttachWorkspaceResult{BeaconWorkspaceID: f.beaconID}, nil
}

func (f *fakeSandboxManager) DetachWorkspaceInVM(context.Context, string, string) error { return nil }

func (f *fakeSandboxManager) DestroySandbox(_ context.Context, id string) error {
	f.destroyed = append(f.destroyed, id)
	return nil
}

func (f *fakeSandboxManager) DestroySandboxDetached(ctx context.Context, id string, _ bool) error {
	return f.DestroySandbox(ctx, id)
}

func (f *fakeSandboxManager) ExecInSandbox(context.Context, string, *protocol.ExecRequest) (*protocol.ExecResponse, error) {
	return nil, nil
}

func (f *fakeSandboxManager) WriteFileInSandbox(context.Context, string, *protocol.FileWriteRequest) (*protocol.FileWriteResponse, error) {
	return nil, nil
}

func (f *fakeSandboxManager) ReadFileFromSandbox(context.Context, string, *protocol.FileReadRequest) (*protocol.FileReadResponse, error) {
	return nil, nil
}

func TestCreateSandbox_AgentReportsNoBeacon_IdentityMismatch(t *testing.T) {
	s, st, wsMgr := setupSandboxAttachTestServer(t)
	fake := &fakeSandboxManager{beaconID: ""}
	s.manager = fake
	ws, err := wsMgr.Create(t.Context(), "k1", workspace.CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, sandboxAuthReq(`{"ttl":60,"workspace":"demo","scratch_size_mib":64}`))

	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var env WorkspaceErrorEnvelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.NextAction != ActionRequestRepair || env.Error.Details["reason"] != workspace.RepairReasonIdentityMismatch {
		t.Errorf("envelope=%+v want request_repair + reason identity_mismatch", env.Error)
	}
	if len(fake.destroyed) != 1 || fake.destroyed[0] != "sb-new" {
		t.Errorf("destroyed=%v, want [sb-new]", fake.destroyed)
	}
	got, _ := st.GetWorkspaceByID(t.Context(), ws.ID)
	if got.Status != store.WorkspaceStatusNeedsRepair || got.RepairReason != workspace.RepairReasonIdentityMismatch {
		t.Errorf("workspace status=%s reason=%s, want needs_repair/identity_mismatch", got.Status, got.RepairReason)
	}
}
