# pyro-local boots a helper root and mounts the image as a read-only disk

A pyro-local sandbox boots from an OCI image pulled from a registry. The image does not become libkrun's root. libkrun's `/` is a per-run **boot root**: a virtio-fs directory that holds only the guest helper (ADR 0011) and the run's JSON. The image is cached as one flattened, uncompressed EROFS file per manifest digest and attached read-only over virtio-blk (`krun_add_disk2`). The helper mounts it as the lower layer of an overlayfs with a guest tmpfs as the upper, moves `/dev`, `/proc` and `/sys` into the result, mounts the `-v` tags, then runs chroot and `execve`. A run's writes to root go to the tmpfs and are discarded at exit, and the cached image is never written. Decided in #62, map #56.

## Why

libkrun 1.19.8 reports the command's exit code only through an ioctl on a virtio-fs `/` (`init/init.c:1171-1199`). Init opens `/` in its own process, so a chroot in the child it forks does not affect the ioctl. The boot root therefore keeps the exit code, while the image itself lives on a disk.

A directory of unpacked layers does not work as the root:

- On Linux the virtio-fs passthrough shows every file with the host user's uid, gid and mode, and it honours no ownership xattr. A guest process with a uid other than 0 or the VMM's own uid gets EPERM when it creates a file (`linux/passthrough.rs:791-817`), which breaks images with a non-root `USER`.
- Init creates `/dev`, `/proc`, `/sys`, `/init.log` and other paths on `/` (`init.c:544-611`), so a cached root shared by runs would be written to.
- On macOS a directory root sits on a case-insensitive APFS volume by default, which breaks images whose paths differ only by case.

EROFS keeps the image's own uid, gid, mode (including setuid), device nodes, hardlinks and xattrs, and it can be written by an unprivileged process. The libkrunfw 5 kernel has EROFS, overlayfs, tmpfs and virtio-blk built in on both x86_64 and aarch64.

## Considered options

- **An unpacked directory as the virtio-fs root.** Rejected for the ownership, write and case-sensitivity problems above.
- **An ext4 disk as the root (`krun_set_root_disk_remount`).** Rejected because init reports exit code 0 for a block root, so pyro-local would exit 125 on every run, and building ext4 needs the external `mkfs.ext4`.
- **squashfs as the image format.** Rejected because the x86_64 libkrunfw 5 config has `CONFIG_SQUASHFS` off.
- **One EROFS file per layer, stacked as overlay lowers.** Deferred. It shares disk space between images but needs overlay whiteouts and xattrs written into EROFS.
- **A disk-backed upper layer.** Deferred. pyro-local has no ext4 formatter, and a host directory over virtio-fs as the upper hits the same EPERM problem.

## Consequences

- Image preparation never modifies an image. The helper is embedded in pyro-local and copied into each boot root, so distroless images need nothing added.
- Root writes are bounded by the guest's memory, and a write past that limit gets ENOSPC. Data meant to outlive a run goes through `-v`.
- The guest kernel (#63) must have EROFS, overlayfs, tmpfs, virtio-blk and virtio-fs.
- pyro-local needs an EROFS writer. The only pure-Rust one found, `rust-fs-erofs`, was two months old at decision time, so the fallback is pyro-local's own uncompressed writer, checked against `fsck.erofs` in tests.
- The cache can be thrown away and rebuilt by pulling again, so its format can change without touching the CLI.
