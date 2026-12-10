package workspace

import (
	"errors"
	"strings"
	"testing"

	"github.com/danievanzyl/pyro/internal/store"
)

// fakeSafetyFormatter implements DiskFormatter with controllable fsck results.
// Format + AllocatedBytes inherit the trivial behavior of fakeFormatter so
// existing tests share helpers.
type fakeSafetyFormatter struct {
	fakeFormatter
	preenResult  FsckResult
	preenErr     error
	repairResult FsckResult
	repairErr    error
	preenCalls   int
	repairCalls  int
}

func (f *fakeSafetyFormatter) FsckPreen(path string) (FsckResult, error) {
	f.preenCalls++
	if f.preenErr != nil {
		return FsckResult{}, f.preenErr
	}
	return f.preenResult, nil
}

func (f *fakeSafetyFormatter) FsckRepair(path string) (FsckResult, error) {
	f.repairCalls++
	if f.repairErr != nil {
		return FsckResult{}, f.repairErr
	}
	return f.repairResult, nil
}

func TestMarkNeedsRepairFlipsStatusAndReason(t *testing.T) {
	mgr, st := newMgrWithStore(t, &fakeSafetyFormatter{})
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.MarkNeedsRepair(ctx, ws.ID, RepairReasonIdentityMismatch); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetWorkspaceByID(ctx, ws.ID)
	if got.Status != store.WorkspaceStatusNeedsRepair {
		t.Errorf("status=%s, want needs_repair", got.Status)
	}
	if got.RepairReason != RepairReasonIdentityMismatch {
		t.Errorf("reason=%s", got.RepairReason)
	}
}

func TestPrepareAttachSkipsFsckOnCleanDetach(t *testing.T) {
	df := &fakeSafetyFormatter{}
	mgr, st := newMgrWithStore(t, df)
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a prior clean detach.
	if _, _, err := st.AcquireWorkspaceAttachLock(ctx, ws.ID, "sb-prev"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ReleaseAttach(ctx, ws.ID, true); err != nil {
		t.Fatal(err)
	}

	if err := mgr.PrepareAttach(ctx, ws.ID); err != nil {
		t.Fatalf("PrepareAttach: %v", err)
	}
	if df.preenCalls != 0 {
		t.Errorf("preen called %d times, want 0 (clean detach)", df.preenCalls)
	}
}

func TestPrepareAttachRunsPreenOnUncleanDetach(t *testing.T) {
	df := &fakeSafetyFormatter{preenResult: FsckResult{OK: true}}
	mgr, st := newMgrWithStore(t, df)
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AcquireWorkspaceAttachLock(ctx, ws.ID, "sb-x"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ReleaseAttach(ctx, ws.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := mgr.PrepareAttach(ctx, ws.ID); err != nil {
		t.Fatalf("PrepareAttach: %v", err)
	}
	if df.preenCalls != 1 {
		t.Errorf("preen calls = %d, want 1", df.preenCalls)
	}
}

func TestPrepareAttachPreenRefusalFlipsNeedsRepair(t *testing.T) {
	df := &fakeSafetyFormatter{preenResult: FsckResult{OK: false, WouldNeedDestructive: true}}
	mgr, st := newMgrWithStore(t, df)
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AcquireWorkspaceAttachLock(ctx, ws.ID, "sb-x"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ReleaseAttach(ctx, ws.ID, false); err != nil {
		t.Fatal(err)
	}
	err = mgr.PrepareAttach(ctx, ws.ID)
	if !errors.Is(err, ErrPreenRefused) {
		t.Fatalf("err=%v, want ErrPreenRefused", err)
	}
	got, _ := st.GetWorkspaceByID(ctx, ws.ID)
	if got.Status != store.WorkspaceStatusNeedsRepair {
		t.Errorf("status=%s, want needs_repair", got.Status)
	}
	if got.RepairReason != RepairReasonFsckPreenRefused {
		t.Errorf("reason=%s, want %s", got.RepairReason, RepairReasonFsckPreenRefused)
	}
}

func TestRequestRepairRejectedWhenNotNeedsRepair(t *testing.T) {
	mgr, _ := newMgrWithStore(t, &fakeSafetyFormatter{})
	ctx := t.Context()
	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	// fresh workspace is ready, not needs_repair.
	err = mgr.RequestRepair(ctx, "k", ws.ID)
	if !errors.Is(err, ErrNotNeedsRepair) {
		t.Fatalf("err=%v, want ErrNotNeedsRepair", err)
	}
}

func TestRequestRepairSuccessRestoresReady(t *testing.T) {
	df := &fakeSafetyFormatter{repairResult: FsckResult{OK: true}}
	mgr, st := newMgrWithStore(t, df)
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.MarkNeedsRepair(ctx, ws.ID, RepairReasonFsckPreenRefused); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RequestRepair(ctx, "k", ws.ID); err != nil {
		t.Fatalf("RequestRepair: %v", err)
	}
	if df.repairCalls != 1 {
		t.Errorf("repair calls=%d, want 1", df.repairCalls)
	}
	got, _ := st.GetWorkspaceByID(ctx, ws.ID)
	if got.Status != store.WorkspaceStatusReady {
		t.Errorf("status=%s, want ready", got.Status)
	}
	if got.RepairReason != "" {
		t.Errorf("repair_reason=%q, want empty", got.RepairReason)
	}
}

func TestRequestRepairFailureMarksRepairFailed(t *testing.T) {
	df := &fakeSafetyFormatter{repairResult: FsckResult{OK: false, Output: "still busted"}}
	mgr, st := newMgrWithStore(t, df)
	ctx := t.Context()

	ws, err := mgr.Create(ctx, "k", CreateRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.MarkNeedsRepair(ctx, ws.ID, RepairReasonFsckPreenRefused); err != nil {
		t.Fatal(err)
	}
	err = mgr.RequestRepair(ctx, "k", ws.ID)
	if !errors.Is(err, ErrRepairFailed) {
		t.Fatalf("err=%v, want ErrRepairFailed", err)
	}
	got, _ := st.GetWorkspaceByID(ctx, ws.ID)
	if got.Status != store.WorkspaceStatusNeedsRepair {
		t.Errorf("status=%s, want needs_repair", got.Status)
	}
	if !strings.HasPrefix(got.RepairReason, RepairFailedPrefix) {
		t.Errorf("reason=%q, want prefix %q", got.RepairReason, RepairFailedPrefix)
	}
}

func TestRepairFailedPrefixMarksTerminalAttach(t *testing.T) {
	// IsTerminalAttachState reports true when a previous repair attempt failed —
	// the sandbox attach path uses this to flip the next_action to
	// create_new_workspace + terminal: true (ADR-0009).
	if !IsRepairFailed("repair_failed:fsck_preen_refused") {
		t.Errorf("IsRepairFailed should match 'repair_failed:…'")
	}
	if IsRepairFailed(RepairReasonFsckPreenRefused) {
		t.Errorf("IsRepairFailed should NOT match a fresh needs_repair reason")
	}
}
