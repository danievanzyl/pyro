# Workspaces are a data disk, not a full rootfs

A Pyro [[Workspace]] is a separate ext4 block device mounted at `/workspace` inside the VM, not a persisted copy of the full root filesystem. The rest of the VM (root, `/usr`, `/etc`, `/home`, the agent binary, kernel modules) comes from the base image's pristine rootfs on every boot. Pyro [cold-boots every sandbox](0005-pyro-cold-boots-every-sandbox.md), so the workspace is attached in the boot config and a sandbox attaches one only at create.

## Why

The natural-looking design is to keep the whole rootfs between sandboxes. We rejected it for two reasons:

- **A workspace has no tie to a base image.** A persisted rootfs is as big as its image and only boots under that image. A data disk holds user bytes with no glibc, kernel-module or agent dependency on the image, so any base image can attach any workspace and an image upgrade does not invalidate one.
- **System state outside `/workspace` is fresh on every boot.** A persisted rootfs carries old system state forward: stale packages, edited config, and whatever the last sandbox left behind. With a data disk, everything outside `/workspace` starts from the pristine image, so a sandbox behaves the same whether or not it attaches a workspace.

## Consequences

- The persistence story narrows to "files under `/workspace` survive across sandboxes; everything else is ephemeral." This must be communicated clearly: users coming from Codespaces-style "the whole machine persists" mental models will be surprised that edits to `~/.bashrc` vanish.
- Every Pyro image must ensure `/workspace` exists as a mountpoint (one-line addition to image builds; agent creates it as a fallback if missing).
- The default CWD for `exec` flips to `/workspace` when a workspace is attached, so the common case (`pip install`, `npm install`, `git clone`) lands in the persistent area without the user passing `cwd` explicitly.
- A workspace carries no image binding. The user data on a workspace is opaque bytes to the rest of the system.
