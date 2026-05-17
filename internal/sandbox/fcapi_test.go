package sandbox

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// fakeFcServer accepts a single Unix-socket connection and serves one HTTP
// handler. Mirrors the Firecracker API surface enough to assert the
// PATCH /drives/{id} envelope shape and response handling.
type fakeFcServer struct {
	socketPath string
	listener   net.Listener
	handler    http.HandlerFunc
	captured   struct {
		method string
		path   string
		body   []byte
		ct     string
	}
}

func newFakeFcServer(t *testing.T, handler http.HandlerFunc) *fakeFcServer {
	t.Helper()
	// macOS limits UDS paths to ~104 chars, so t.TempDir() (which embeds the
	// full test name) overflows. Use a short dir under /tmp instead.
	dir, err := os.MkdirTemp("/tmp", "pyro-fc-")
	if err != nil {
		t.Fatalf("mkdir temp: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "fc.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	s := &fakeFcServer{socketPath: sock, listener: ln}
	wrap := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.captured.method = r.Method
		s.captured.path = r.URL.Path
		s.captured.body = body
		s.captured.ct = r.Header.Get("Content-Type")
		// Restore body for the inner handler.
		r.Body = io.NopCloser(nopReader(body))
		handler(w, r)
	}
	go http.Serve(ln, http.HandlerFunc(wrap))
	t.Cleanup(func() {
		ln.Close()
		os.Remove(sock)
	})
	return s
}

type nopReader []byte

func (b nopReader) Read(p []byte) (int, error) {
	n := copy(p, b)
	if n < len(b) {
		return n, nil
	}
	return n, io.EOF
}

func TestPatchDriveSendsExpectedRequest(t *testing.T) {
	srv := newFakeFcServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	if err := PatchDrive(srv.socketPath, "workspace", "/var/lib/pyro/ws/abc.ext4"); err != nil {
		t.Fatalf("PatchDrive: %v", err)
	}

	if srv.captured.method != "PATCH" {
		t.Errorf("method = %q, want PATCH", srv.captured.method)
	}
	if srv.captured.path != "/drives/workspace" {
		t.Errorf("path = %q, want /drives/workspace", srv.captured.path)
	}
	if srv.captured.ct != "application/json" {
		t.Errorf("content-type = %q, want application/json", srv.captured.ct)
	}

	var payload map[string]any
	if err := json.Unmarshal(srv.captured.body, &payload); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, srv.captured.body)
	}
	if got, want := payload["drive_id"], "workspace"; got != want {
		t.Errorf("drive_id = %v, want %v", got, want)
	}
	if got, want := payload["path_on_host"], "/var/lib/pyro/ws/abc.ext4"; got != want {
		t.Errorf("path_on_host = %v, want %v", got, want)
	}
}

func TestPatchDrivePropagatesErrorStatus(t *testing.T) {
	srv := newFakeFcServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"fault_message":"drive_id not found"}`))
	})

	err := PatchDrive(srv.socketPath, "workspace", "/missing.ext4")
	if err == nil {
		t.Fatal("expected error on 400, got nil")
	}
}

func TestPatchDriveRejectsEmptyDriveID(t *testing.T) {
	// No server needed — should fail before any I/O.
	if err := PatchDrive("/nonexistent.sock", "", "/x.ext4"); err == nil {
		t.Fatal("expected error on empty drive_id")
	}
}

func TestPatchDriveEscapesPathInJSON(t *testing.T) {
	srv := newFakeFcServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	// Path containing a quote would break naive string concatenation.
	tricky := `/tmp/ws/"weird".ext4`
	if err := PatchDrive(srv.socketPath, "workspace", tricky); err != nil {
		t.Fatalf("PatchDrive: %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(srv.captured.body, &payload); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, srv.captured.body)
	}
	if got := payload["path_on_host"]; got != tricky {
		t.Errorf("path_on_host = %v, want %v", got, tricky)
	}
}
