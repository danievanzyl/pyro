package store

import (
	"testing"
	"time"
)

func TestWorkspaceCreateAndGet(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()

	now := time.Now().UTC().Truncate(time.Second)
	ws := &Workspace{
		ID:               "ws-1",
		APIKeyID:         "key-1",
		Name:             "demo",
		Status:           WorkspaceStatusReady,
		VirtualSizeBytes: 10 << 30,
		TTLSeconds:       604800,
		DiskPath:         "/var/lib/pyro/workspaces/ws-1.ext4",
		CreatedAt:        now,
		LastDetachedAt:   now,
		LastCleanDetach:  true,
	}
	if err := s.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetWorkspaceByID(ctx, "ws-1")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Name != "demo" {
		t.Fatalf("got=%+v", got)
	}

	gotByName, err := s.GetWorkspaceByName(ctx, "key-1", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if gotByName == nil || gotByName.ID != "ws-1" {
		t.Fatalf("byName=%+v", gotByName)
	}
}

func TestWorkspaceNameUniquePerKey(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()

	ws1 := &Workspace{ID: "ws-1", APIKeyID: "key-1", Name: "demo", Status: WorkspaceStatusReady, CreatedAt: time.Now().UTC()}
	if err := s.CreateWorkspace(ctx, ws1); err != nil {
		t.Fatal(err)
	}
	ws2 := &Workspace{ID: "ws-2", APIKeyID: "key-1", Name: "demo", Status: WorkspaceStatusReady, CreatedAt: time.Now().UTC()}
	if err := s.CreateWorkspace(ctx, ws2); err == nil {
		t.Fatal("expected unique constraint failure")
	}

	// Different key, same name -> ok.
	ws3 := &Workspace{ID: "ws-3", APIKeyID: "key-2", Name: "demo", Status: WorkspaceStatusReady, CreatedAt: time.Now().UTC()}
	if err := s.CreateWorkspace(ctx, ws3); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceListScoped(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()

	for i, name := range []string{"a", "b", "c"} {
		ws := &Workspace{
			ID: "ws-" + string(rune('1'+i)), APIKeyID: "key-1", Name: name,
			Status: WorkspaceStatusReady, CreatedAt: time.Now().UTC(),
		}
		if err := s.CreateWorkspace(ctx, ws); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateWorkspace(ctx, &Workspace{ID: "ws-other", APIKeyID: "key-2", Name: "x", Status: WorkspaceStatusReady, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}

	list, err := s.ListWorkspaces(ctx, "key-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("len=%d", len(list))
	}
}

func TestWorkspaceListStatusFilter(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()

	if err := s.CreateWorkspace(ctx, &Workspace{ID: "ws-1", APIKeyID: "k", Name: "a", Status: WorkspaceStatusReady, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateWorkspace(ctx, &Workspace{ID: "ws-2", APIKeyID: "k", Name: "b", Status: WorkspaceStatusDeleting, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}

	ready, err := s.ListWorkspaces(ctx, "k", WorkspaceStatusReady)
	if err != nil {
		t.Fatal(err)
	}
	if len(ready) != 1 || ready[0].ID != "ws-1" {
		t.Fatalf("filter wrong: %+v", ready)
	}
}

func TestWorkspaceAttachLock(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()

	ws := &Workspace{ID: "ws-1", APIKeyID: "k", Name: "demo", Status: WorkspaceStatusReady, CreatedAt: time.Now().UTC()}
	if err := s.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}

	// First attach wins.
	ok, holder, err := s.AcquireWorkspaceAttachLock(ctx, "ws-1", "sb-A")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || holder != "" {
		t.Fatalf("first attach: ok=%v holder=%q", ok, holder)
	}

	// Second attach fails, returns holder.
	ok, holder, err = s.AcquireWorkspaceAttachLock(ctx, "ws-1", "sb-B")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected lock failure on second attach")
	}
	if holder != "sb-A" {
		t.Fatalf("holder=%q want sb-A", holder)
	}

	// Status reflects attached.
	got, _ := s.GetWorkspaceByID(ctx, "ws-1")
	if got.Status != WorkspaceStatusAttached {
		t.Fatalf("status=%s", got.Status)
	}
	if got.AttachedSandboxID != "sb-A" {
		t.Fatalf("attached=%q", got.AttachedSandboxID)
	}

	// Release.
	if err := s.ReleaseWorkspaceAttachLock(ctx, "ws-1", time.Now().UTC(), true); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetWorkspaceByID(ctx, "ws-1")
	if got.Status != WorkspaceStatusReady {
		t.Fatalf("after release status=%s", got.Status)
	}
	if got.AttachedSandboxID != "" {
		t.Fatalf("attached=%q", got.AttachedSandboxID)
	}
	if !got.LastCleanDetach {
		t.Fatal("expected clean detach")
	}
}

func TestWorkspaceDelete(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()

	if err := s.CreateWorkspace(ctx, &Workspace{ID: "ws-1", APIKeyID: "k", Name: "demo", Status: WorkspaceStatusReady, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteWorkspace(ctx, "ws-1"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetWorkspaceByID(ctx, "ws-1")
	if got != nil {
		t.Fatal("expected nil")
	}
}

func TestWorkspaceUpdateStatus(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()

	if err := s.CreateWorkspace(ctx, &Workspace{ID: "ws-1", APIKeyID: "k", Name: "demo", Status: WorkspaceStatusCreating, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateWorkspaceStatus(ctx, "ws-1", WorkspaceStatusReady); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetWorkspaceByID(ctx, "ws-1")
	if got.Status != WorkspaceStatusReady {
		t.Fatalf("status=%s", got.Status)
	}
}
