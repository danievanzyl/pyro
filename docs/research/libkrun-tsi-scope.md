# libkrun 1.19 TSI scope

Ticket: https://github.com/danievanzyl/pyro/issues/57 (map #56). Date: 2026-12-10.
Pinned: libkrun `stable-1.19.x` @ 9624b41 (crate 1.19.8); libkrunfw `main` @ 0197bbc (v6.0.0); microsandbox @ 8afa97a; boxlite @ ed98e33.
Tags: **P** = primary (source/docs of the owner), **S** = secondary.

## Answers

1. **TSI needs a patched guest kernel. Confirmed.**
   - libkrun README: TSI "Requires a custom kernel (like the one bundled in libkrunfw)". [P](https://github.com/containers/libkrun/blob/stable-1.19.x/README.md)
   - libkrunfw v5.0.0 (kernel linux-6.12.44, ABI 5) carries `0003`-`0008` (vsock dgram) plus `0009-Transparent-Socket-Impersonation-implementation.patch` and `0010-tsi-allow-hijacking-sockets-tsi_hijack.patch` in `patches/`. [P](https://github.com/containers/libkrunfw/tree/v5.0.0/patches)
   - **Correction:** libkrunfw `main` is v6.0.0, ABI 6, kernel 7.3.6. It has no `patches/` dir. Its Makefile fetches `github.com/libkrun/linux` branch `libkrunfw-linux-7.3.x`. [P](https://github.com/containers/libkrunfw/blob/v6.0.0/Makefile)
   - Whether the 6.x/7.3 fork still has TSI is not checked in the fork's commits. The branch `wip/tsiv4-7.3` also exists. [P](https://github.com/libkrun/linux)

2. **Reachable destinations: no restriction in libkrun. Confirmed.**
   - `TcpProxy::connect` in `src/devices/src/virtio/vsock/tsi_stream.rs` (~504-507) calls `connect(fd, &req.addr)` on a host socket with the guest-supplied address. A grep of `vsock/*.rs` for loopback, 127., 169.254, allowlist, egress, filter finds nothing. [P](https://github.com/containers/libkrun/blob/stable-1.19.x/src/devices/src/virtio/vsock/tsi_stream.rs)
   - So host loopback, the LAN and 169.254.169.254 are reachable, subject only to what the VMM process itself can reach. This is inferred from the code, not tested at runtime.
   - README says to treat the VMM as being in the guest's network context and to "apply on the VMM whatever restrictions you want to apply on the guest". [P](https://github.com/containers/libkrun/blob/stable-1.19.x/README.md)

3. **Egress filter API: none. Confirmed.**
   - `include/libkrun.h` has no allow/deny/egress/firewall symbol. Network-related calls: `krun_set_port_map` (inbound ports), `krun_add_vsock(ctx, tsi_features)`, `krun_disable_implicit_vsock`, `krun_add_net_unixstream/unixgram/tap` and deprecated `krun_set_gvproxy_path`/passt. [P](https://github.com/containers/libkrun/blob/stable-1.19.x/include/libkrun.h)
   - Adding any virtio-net interface disables TSI for AF_INET/INET6 (README "Enabling TSI"). Filtering therefore means replacing TSI with virtio-net plus an external proxy, or sandboxing the VMM process (seccomp, netns, firewall). [P](https://github.com/containers/libkrun/blob/stable-1.19.x/README.md)

4. **libkrunfw loading. Prior claim mostly right; open question settled.**
   - `src/libkrun/src/lib.rs:81` sets `KRUNFW_NAME = "libkrunfw.so.5"` (`-sev.so.5`, `-tdx.so.5`, `libkrunfw.5.dylib`). Line 118-119 is a `LazyLock` calling `libloading::Library::new(KRUNFW_NAME)`: a bare soname, so it uses the normal dlopen search (LD_LIBRARY_PATH, ld.so.cache). No path API. [P](https://github.com/containers/libkrun/blob/stable-1.19.x/src/libkrun/src/lib.rs)
   - **Settled:** `krun_create_ctx` (line ~549-553) always calls `KrunfwBindings::new()`, so dlopen is attempted at context creation even if `krun_set_kernel` is called later. Failure is silent (`.ok()`, `Option`). `krun_start_enter` (~2940-2955) only needs it when `external_kernel`, `kernel_bundle` and `firmware_config` are all unset; otherwise it errors `Couldn't find or load libkrunfw.so.5`. So with `krun_set_kernel` the library is not required, but is still probed.
   - `krun_set_kernel(ctx, path, format, initramfs, cmdline)` (~2228) takes a file path (formats raw/ELF/PE-gz/Image bz2/gz/zstd). On x86_64 format 0 mmaps the file as a bundled kernel. It returns `-EOPNOTSUPP` with the `tee` feature. The kernel must itself carry the TSI patches. [P](https://github.com/containers/libkrun/blob/stable-1.19.x/src/libkrun/src/lib.rs)
   - **New finding:** libkrun 1.19.8 wants ABI 5, but libkrunfw `main` builds ABI 6 (`libkrunfw.so.6`). The two do not match by soname. Latest 5.x tag seen: v5.6.4. [P](https://github.com/containers/libkrunfw/blob/v6.0.0/Makefile)
   - Embedding libkrunfw statically is not offered; the only embedder-side choices are `LD_LIBRARY_PATH`/rpath for the dlopen, or `krun_set_kernel`.

5. **Other runtimes. Both confirmed, with detail.**
   - microsandbox: `crates/network/lib/engine/netstack/backend.rs` implements msb_krun's `NetBackend` and bridges to a smoltcp poll thread. Uses forks `msb_krun` 0.1.47 / `superradcompany/libkrun` rev 39d0e41. Policy model: ordered rules, `default_egress`/`default_ingress` default Deny, categories incl. Loopback, Private, LinkLocal and Metadata (169.254.169.254). No TSI references in network code. [P](https://github.com/superradcompany/microsandbox/blob/main/crates/network/lib/model/policy/types.rs)
   - BoxLite: calls `krun_add_net_unixstream` and bridges to gvproxy (`src/boxlite/src/vmm/krun/context.rs`). `allow_net_filter.go` matches IP, CIDR, exact host and `*.` wildcard host. Host rules use SNI/Host inspection (TCP only; UDP denies hostname-only lists). Empty allowlist means no filtering. Docs: `docs/guides/networking.md`. [P](https://github.com/boxlite-ai/boxlite/blob/main/src/deps/libgvproxy-sys/gvproxy-bridge/allow_net_filter.go)

## Not verified

- Runtime reachability of loopback/LAN/metadata through TSI (no VM booted).
- Whether the libkrunfw 7.3 fork or any 5.x release matches libkrun 1.19.8's TSI protocol.
- Whether BoxLite filters inbound or non-IPv4 traffic (the Go matcher stores IPv4 only).
