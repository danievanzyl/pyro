# pyro-local filters egress in its own network stack, not TSI

pyro-local gives a sandbox public addresses only by default. It denies host loopback, RFC1918, CGNAT, link-local (including 169.254.169.254), IPv6 ULA and multicast. `--net none` and `--net host` are the only opt-outs. It enforces this in a userspace TCP/UDP stack compiled into the binary (smoltcp). The stack runs in the parent process behind libkrun's `krun_add_net_unixstream`, checks every new flow against the policy, and opens the real host socket itself. The guest's DNS server is the stack's gateway address, and the stack forwards queries to the host's resolver even when that resolver sits on loopback. pyro-local does not use TSI (Transparent Socket Impersonation), libkrun's built-in networking. Decided in #64, map #56.

## Why

TSI makes the VMM process call `connect`/`sendto`/`send` with whatever address the guest supplies, and libkrun 1.19 has no egress filter API (#57). No other mechanism restricts host-side destinations by address without root or an external binary:

- Landlock network rules match ports only.
- An unprivileged network namespace reaches the outside only through slirp4netns or pasta.
- macOS sandbox profiles accept only `*` or `localhost` as a remote host, so "public only" cannot be expressed.
- seccomp user notification is Linux-only, and `seccomp_unotify(2)` says it "must not be used to make security policy decisions".
- passt and gvproxy are external binaries, which the map rules out.

The default is public-only because code an agent writes would otherwise reach every unauthenticated service on the developer's loopback and LAN. Tightening a default later breaks scripts that relied on that reach, so the default starts tight.

## Considered options

- **Unfiltered TSI with the risk documented.** Rejected for the reach above.
- **Default `none`.** Rejected because the map requires outbound network.
- **A per-domain allowlist.** Deferred. It needs SNI or DNS inspection, and `msb`'s allowlist broke HTTPS. It can be added later as a layer on this stack.

## Consequences

- The guest kernel needs no TSI patches, so the kernel choice (#63) is free of libkrunfw's patch set.
- The guest needs an IP configuration for its virtio-net interface, either from the stack or from pyro-local at boot.
- The network stack is the largest component of the binary. microsandbox's equivalent is about 55k lines, but it also does DNS interception, secrets handling and ICMP relay.
- The first build ships `--net none` only. A second build adds the stack and makes `public` the default, so the default only ever opens up.
- Going back to TSI means a patched guest kernel again, and it means giving up address filtering.
