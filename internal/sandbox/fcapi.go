package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
)

// firecrackerAPICall makes an HTTP request to a Firecracker instance's
// Unix socket API. Used for operations like pause, snapshot, etc.
func firecrackerAPICall(socketPath, method, path, body string) error {
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return net.Dial("unix", socketPath)
			},
		},
	}

	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}

	req, err := http.NewRequest(method, "http://localhost"+path, bodyReader)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s %s returned %d: %s", method, path, resp.StatusCode, respBody)
	}

	return nil
}

// PatchDrive hot-attaches (or swaps the backing file of) a virtio-blk drive
// on a running Firecracker VM via PATCH /drives/{drive_id}. Used by the
// Workspace attach path to point the pre-declared "workspace" drive at the
// caller's data disk after warm-restore (ADR-0001).
//
// driveID must match a drive_id declared in the VM's boot config (or
// snapshot base config). path must be the absolute host path to the
// backing file. The Firecracker API returns 204 on success; any other
// status is surfaced as an error.
func PatchDrive(socketPath, driveID, path string) error {
	if driveID == "" {
		return fmt.Errorf("drive_id is required")
	}
	body, err := json.Marshal(map[string]string{
		"drive_id":     driveID,
		"path_on_host": path,
	})
	if err != nil {
		return fmt.Errorf("marshal drive patch: %w", err)
	}
	return firecrackerAPICall(socketPath, "PATCH", "/drives/"+driveID, string(body))
}

// buildDrivesJSON builds the Firecracker "drives" config array.
// rootfsPath is always present as /dev/vda (root). scratchPath, when non-empty,
// becomes the next drive. workspacePath, when non-empty, attaches the
// Workspace data disk (ADR-0001 two-disk architecture) as the next drive.
// Drive IDs match what the in-VM agent expects.
func buildDrivesJSON(rootfsPath, scratchPath, workspacePath string) string {
	type drive struct {
		DriveID      string `json:"drive_id"`
		PathOnHost   string `json:"path_on_host"`
		IsRootDevice bool   `json:"is_root_device"`
		IsReadOnly   bool   `json:"is_read_only"`
	}
	drives := []drive{{
		DriveID:      "rootfs",
		PathOnHost:   rootfsPath,
		IsRootDevice: true,
	}}
	if scratchPath != "" {
		drives = append(drives, drive{DriveID: "scratch", PathOnHost: scratchPath})
	}
	if workspacePath != "" {
		drives = append(drives, drive{DriveID: "workspace", PathOnHost: workspacePath})
	}
	b, _ := json.Marshal(drives)
	return string(b)
}

// newFirecrackerCmd creates an exec.Cmd for starting Firecracker.
func newFirecrackerCmd(ctx context.Context, bin, socketPath, configPath, workDir string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin,
		"--api-sock", socketPath,
		"--config-file", configPath,
	)
	cmd.Dir = workDir
	return cmd
}
