package sandbox

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/danievanzyl/pyro/internal/store"
)

// seedAttached inserts a running sandbox and a workspace attached to it,
// the state left behind by a successful create with a workspace.
func seedAttached(t *testing.T, st *store.Store, sbID string, expiresAt time.Time) *store.Workspace {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateSandbox(ctx, &store.Sandbox{
		ID: sbID, APIKeyID: "k", State: store.StateRunning, Image: "default",
		CreatedAt: time.Now().UTC().Add(-time.Hour), ExpiresAt: expiresAt.UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	ws := &store.Workspace{
		ID: "ws-" + sbID, APIKeyID: "k", Name: "demo", Status: store.WorkspaceStatusReady,
		CreatedAt: time.Now(), LastCleanDetach: true,
	}
	if err := st.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := st.AcquireWorkspaceAttachLock(ctx, ws.ID, sbID); err != nil || !ok {
		t.Fatalf("acquire attach lock: ok=%v err=%v", ok, err)
	}
	return ws
}

func newTestManager(t *testing.T) (*Manager, *store.Store) {
	t.Helper()
	st, err := store.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m, err := New(Config{StateDir: t.TempDir()}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return m, st
}

// assertReleasedUnclean checks the workspace is attachable again and that
// the end of the attachment was recorded as unclean.
func assertReleasedUnclean(t *testing.T, st *store.Store, wsID string) {
	t.Helper()
	ctx := context.Background()
	got, err := st.GetWorkspaceByID(ctx, wsID)
	if err != nil || got == nil {
		t.Fatalf("get workspace: %v %v", got, err)
	}
	if got.Status != store.WorkspaceStatusReady || got.AttachedSandboxID != "" {
		t.Errorf("status=%s attached_to=%q, want ready and unattached", got.Status, got.AttachedSandboxID)
	}
	if got.LastCleanDetach {
		t.Error("last_clean_detach = true, want false (unclean)")
	}
	if ok, holder, err := st.AcquireWorkspaceAttachLock(ctx, wsID, "sb-next"); err != nil || !ok {
		t.Errorf("re-attach: ok=%v holder=%q err=%v", ok, holder, err)
	}
}

func TestReaperTickReleasesWorkspace(t *testing.T) {
	m, st := newTestManager(t)
	ws := seedAttached(t, st, "sb-reaped", time.Now().Add(-time.Minute))

	NewReaper(m, time.Hour, m.log).tick(context.Background())

	assertReleasedUnclean(t, st, ws.ID)
}

func TestShutdownReleasesWorkspace(t *testing.T) {
	m, st := newTestManager(t)
	ws := seedAttached(t, st, "sb-shutdown", time.Now().Add(time.Hour))
	sb, _ := st.GetSandbox(context.Background(), "sb-shutdown")
	m.active[sb.ID] = &vmHandle{sandbox: sb, cancel: func() {}}

	m.Shutdown(context.Background())

	assertReleasedUnclean(t, st, ws.ID)
}

func TestReconcileReleasesWorkspaceOfDeadSandbox(t *testing.T) {
	cases := map[string]time.Time{
		"expired orphan": time.Now().Add(-time.Minute),
		"dead orphan":    time.Now().Add(time.Hour),
	}
	for name, expiresAt := range cases {
		t.Run(name, func(t *testing.T) {
			m, st := newTestManager(t)
			ws := seedAttached(t, st, "sb-dead", expiresAt)

			if err := m.Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}

			assertReleasedUnclean(t, st, ws.ID)
		})
	}
}
