package workspace

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/danievanzyl/pyro/internal/store"
)

func newMgrWithStore(t *testing.T, df DiskFormatter) (*Manager, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.New(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	mgr, err := New(Config{
		Store:        st,
		Formatter:    df,
		DataDir:      filepath.Join(dir, "data"),
		DefaultSize:  10 << 30,
		DefaultTTL:   604800,
		MinTTL:       3600,
		MaxTTL:       2592000,
		Logger:       slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return mgr, st
}

type fakeFormatter struct {
	formatCalls int
	formatErr   error
}

func (f *fakeFormatter) Format(path string, size int64, beacon []byte) error {
	f.formatCalls++
	if f.formatErr != nil {
		return f.formatErr
	}
	// Write a placeholder file so callers can stat it.
	return os.WriteFile(path, beacon, 0640)
}

func (f *fakeFormatter) AllocatedBytes(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

func TestCreateHappyPath(t *testing.T) {
	df := &fakeFormatter{}
	mgr, _ := newMgrWithStore(t, df)
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "key-1", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if ws.Name != "demo" {
		t.Fatalf("name=%s", ws.Name)
	}
	if ws.Status != "ready" {
		t.Fatalf("status=%s", ws.Status)
	}
	if ws.VirtualSizeBytes != 10<<30 {
		t.Fatalf("default size wrong: %d", ws.VirtualSizeBytes)
	}
	if df.formatCalls != 1 {
		t.Fatalf("format calls=%d", df.formatCalls)
	}
	if _, err := os.Stat(ws.DiskPath); err != nil {
		t.Fatalf("disk file: %v", err)
	}
}

func TestCreateNameValidation(t *testing.T) {
	mgr, _ := newMgrWithStore(t, &fakeFormatter{})
	ctx := t.Context()

	bad := []string{"", "FOO", "-foo", "foo bar", "foo/bar", "../etc", "a" + string(make([]byte, 80))}
	for _, n := range bad {
		_, err := mgr.Create(ctx, "key", CreateRequest{Name: n})
		if !errors.Is(err, ErrInvalidName) {
			t.Errorf("name %q: got err=%v want ErrInvalidName", n, err)
		}
	}
	good := []string{"a", "demo", "my-project", "agent01"}
	for _, n := range good {
		_, err := mgr.Create(ctx, "key", CreateRequest{Name: n})
		if err != nil {
			t.Errorf("name %q: %v", n, err)
		}
	}
}

func TestCreateDuplicateName(t *testing.T) {
	mgr, _ := newMgrWithStore(t, &fakeFormatter{})
	ctx := t.Context()

	if _, err := mgr.Create(ctx, "key", CreateRequest{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	_, err := mgr.Create(ctx, "key", CreateRequest{Name: "demo"})
	if !errors.Is(err, ErrNameConflict) {
		t.Fatalf("err=%v want ErrNameConflict", err)
	}
}

func TestCreateTTLBounds(t *testing.T) {
	mgr, _ := newMgrWithStore(t, &fakeFormatter{})
	ctx := t.Context()

	_, err := mgr.Create(ctx, "k", CreateRequest{Name: "a", TTLSeconds: 60})
	if !errors.Is(err, ErrTTLOutOfRange) {
		t.Fatalf("too low: %v", err)
	}
	_, err = mgr.Create(ctx, "k", CreateRequest{Name: "b", TTLSeconds: 999999999})
	if !errors.Is(err, ErrTTLOutOfRange) {
		t.Fatalf("too high: %v", err)
	}
	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "c", TTLSeconds: 7200})
	if err != nil {
		t.Fatal(err)
	}
	if ws.TTLSeconds != 7200 {
		t.Fatalf("ttl=%d", ws.TTLSeconds)
	}
}

func TestCreateFormatFailureRollsBackRow(t *testing.T) {
	df := &fakeFormatter{formatErr: errors.New("mkfs boom")}
	mgr, st := newMgrWithStore(t, df)
	ctx := t.Context()

	_, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err == nil {
		t.Fatal("expected error")
	}
	got, _ := st.GetWorkspaceByName(ctx, "k", "demo")
	if got != nil {
		t.Fatalf("expected workspace row cleaned up, got=%+v", got)
	}
}

func TestGetByNameOrID(t *testing.T) {
	mgr, _ := newMgrWithStore(t, &fakeFormatter{})
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}

	byName, err := mgr.Resolve(ctx, "k", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if byName == nil || byName.ID != ws.ID {
		t.Fatalf("byName=%+v", byName)
	}

	byID, err := mgr.Resolve(ctx, "k", ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if byID == nil || byID.Name != "demo" {
		t.Fatalf("byID=%+v", byID)
	}

	other, err := mgr.Resolve(ctx, "other-key", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if other != nil {
		t.Fatal("must not cross api_key scope")
	}
}

func TestDelete(t *testing.T) {
	mgr, _ := newMgrWithStore(t, &fakeFormatter{})
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Delete(ctx, "k", "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ws.DiskPath); !os.IsNotExist(err) {
		t.Fatalf("disk file not removed: %v", err)
	}
}

func TestDeleteWhileAttachedFails(t *testing.T) {
	mgr, st := newMgrWithStore(t, &fakeFormatter{})
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	ok, _, err := st.AcquireWorkspaceAttachLock(ctx, ws.ID, "sb-1")
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}

	err = mgr.Delete(ctx, "k", "demo")
	if !errors.Is(err, ErrAttached) {
		t.Fatalf("err=%v want ErrAttached", err)
	}
}

func TestAttachAlreadyAttachedReturnsHolder(t *testing.T) {
	mgr, _ := newMgrWithStore(t, &fakeFormatter{})
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.AcquireAttach(ctx, ws.ID, "sb-A"); err != nil {
		t.Fatal(err)
	}
	err = mgr.AcquireAttach(ctx, ws.ID, "sb-B")
	var ce *AttachConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("err=%v want AttachConflictError", err)
	}
	if ce.HoldingSandboxID != "sb-A" {
		t.Fatalf("holder=%s", ce.HoldingSandboxID)
	}
}
