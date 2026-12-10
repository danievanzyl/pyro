package sandbox

import (
	"encoding/json"
	"testing"
)

func TestBuildDrivesJSON(t *testing.T) {
	type drive struct {
		DriveID      string `json:"drive_id"`
		PathOnHost   string `json:"path_on_host"`
		IsRootDevice bool   `json:"is_root_device"`
		IsReadOnly   bool   `json:"is_read_only"`
	}

	cases := []struct {
		name      string
		rootfs    string
		scratch   string
		workspace string
		want      []drive
	}{
		{
			name:   "rootfs only",
			rootfs: "/p/rootfs.ext4",
			want: []drive{
				{DriveID: "rootfs", PathOnHost: "/p/rootfs.ext4", IsRootDevice: true},
			},
		},
		{
			name:    "rootfs + scratch",
			rootfs:  "/p/rootfs.ext4",
			scratch: "/p/scratch.ext4",
			want: []drive{
				{DriveID: "rootfs", PathOnHost: "/p/rootfs.ext4", IsRootDevice: true},
				{DriveID: "scratch", PathOnHost: "/p/scratch.ext4"},
			},
		},
		{
			name:      "rootfs + workspace",
			rootfs:    "/p/rootfs.ext4",
			workspace: "/var/lib/pyro/ws/abc.ext4",
			want: []drive{
				{DriveID: "rootfs", PathOnHost: "/p/rootfs.ext4", IsRootDevice: true},
				{DriveID: "workspace", PathOnHost: "/var/lib/pyro/ws/abc.ext4"},
			},
		},
		{
			name:      "rootfs + scratch + workspace",
			rootfs:    "/p/rootfs.ext4",
			scratch:   "/p/scratch.ext4",
			workspace: "/var/lib/pyro/ws/abc.ext4",
			want: []drive{
				{DriveID: "rootfs", PathOnHost: "/p/rootfs.ext4", IsRootDevice: true},
				{DriveID: "scratch", PathOnHost: "/p/scratch.ext4"},
				{DriveID: "workspace", PathOnHost: "/var/lib/pyro/ws/abc.ext4"},
			},
		},
		{
			name:      "workspace path with quote escapes safely",
			rootfs:    "/p/rootfs.ext4",
			workspace: `/var/lib/pyro/ws/"weird".ext4`,
			want: []drive{
				{DriveID: "rootfs", PathOnHost: "/p/rootfs.ext4", IsRootDevice: true},
				{DriveID: "workspace", PathOnHost: `/var/lib/pyro/ws/"weird".ext4`},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildDrivesJSON(tc.rootfs, tc.scratch, tc.workspace)
			var parsed []drive
			if err := json.Unmarshal([]byte(got), &parsed); err != nil {
				t.Fatalf("unmarshal %q: %v", got, err)
			}
			if len(parsed) != len(tc.want) {
				t.Fatalf("len = %d, want %d (got=%s)", len(parsed), len(tc.want), got)
			}
			for i, w := range tc.want {
				if parsed[i] != w {
					t.Errorf("drive[%d] = %+v, want %+v", i, parsed[i], w)
				}
			}
		})
	}
}
