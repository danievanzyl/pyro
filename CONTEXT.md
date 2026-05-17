# Pyro Domain Glossary

Terms used in the Pyro domain. Only includes language meaningful to people reasoning about the product, not implementation details.

## Sandbox

An **ephemeral** Firecracker microVM session. Has a TTL after which it is reaped. Each Sandbox runs from its own writable rootfs and is destroyed (along with that rootfs) when the TTL expires or it is explicitly deleted.

A Sandbox may optionally be attached to a [[Workspace]], in which case its rootfs is the Workspace's durable rootfs rather than a fresh copy of the image rootfs.

## Workspace

A **durable data disk** that persists across Sandbox lifetimes. Sandboxes are short-lived VM sessions; a Workspace is the long-lived "where my files live" artifact those sessions attach to.

- A Workspace is a single block device, **not** a full rootfs. It is mounted inside the VM at `/workspace`. The rest of the filesystem (root, `/usr`, `/etc`, `/home`, …) comes from the image's pristine rootfs and is ephemeral — only what the user writes under `/workspace` survives across Sandboxes.
- A Workspace has its own **idle TTL**, measured from the last time a Sandbox detached from it. Currently-attached Workspaces are not subject to TTL reaping; the attached Sandbox keeps the Workspace alive implicitly. Defaults: 7 days (min 1 hour, max 30 days).
- Only one Sandbox at a time may be attached to a given Workspace (no concurrent attach).
- A Workspace is image-independent: because it carries only user data (not glibc/kernel-modules/agent), it can be attached by Sandboxes of any image.

**Not** to be confused with [[Snapshot]] — Workspaces store data-disk state only; they do not preserve VM memory, process state, or the root filesystem.

## Snapshot

A pre-warmed Firecracker VM snapshot (memory + vCPU state + pristine rootfs) maintained in a per-image pool. Snapshots exist to make cold-boot fast (restore ≈ 50ms vs. several seconds for cold boot) — they are *not* user-visible state.

Snapshots represent a clean, just-booted image with the agent ready. They are never written to by user code; user mutations happen in the Sandbox's own rootfs copy, not the Snapshot.
