# Workspaces are a data disk, not a full rootfs

A Pyro [[Workspace]] is a separate ext4 block device mounted at `/workspace` inside the VM — not a persisted copy of the full root filesystem. The rest of the VM (root, `/usr`, `/etc`, `/home`, the agent binary, kernel modules) is always ephemeral, coming from the image's pristine rootfs via the existing warm-[[Snapshot]] Pool.

## Why

The natural-looking design — "persist the whole rootfs across Sandboxes" — is unsound when combined with the warm-Snapshot Pool. A Pool snapshot is a full Firecracker snapshot (memory + vCPU state + pristine rootfs); the guest kernel's page cache and ext4 metadata in the memory image are in lockstep with the *exact* on-disk bytes of the pristine rootfs at snapshot time. Restoring that snapshot and then swapping the rootfs file underneath the running kernel produces silent corruption: the kernel believes blocks contain the pristine image's data, but reads return the user's modified bytes.

The choices were therefore:

- **(α) Cold-boot Workspace-attached Sandboxes** (no Pool restore). Safe, but kills the "quick boot on next run" goal of the feature.
- **(β) Two-disk model.** Pool snapshots own the pristine rootfs (untouched, fast-restore preserved); a separate per-Workspace data disk is hot-attached at `/workspace` after the warm restore.
- **(γ) Per-Workspace full snapshot of size 1.** Storage cost includes the full memory image per Workspace; doesn't scale to many idle Workspaces.

We picked **(β)**. It's the only option that delivers both promises (sub-second boot *and* persistence), and as a side effect it makes Workspaces image-independent — user data on the data disk has no glibc/kernel-module/agent dependency on the image, so future image upgrades don't invalidate Workspaces.

## Consequences

- The persistence story narrows to "files under `/workspace` survive across Sandboxes; everything else is ephemeral." This must be communicated clearly; users coming from Codespaces-style "the whole machine persists" mental models will be surprised that edits to `~/.bashrc` vanish.
- Every Pyro image must ensure `/workspace` exists as a mountpoint (one-line addition to image builds; agent creates it as a fallback if missing).
- The default CWD for `exec` flips to `/workspace` when a Workspace is attached, so the common case (`pip install`, `npm install`, `git clone`) lands in the persistent area without the user passing `cwd` explicitly.
- A Workspace carries no image binding — any image can attach any Workspace. The user data on a Workspace is opaque bytes to the rest of the system.
