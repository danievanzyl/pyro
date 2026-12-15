# pyro-local runs a guest helper before the command

pyro-local copies a small static helper into every run's boot root, the per-run virtio-fs directory libkrun uses as `/` (ADR 0012). libkrun's init starts it as the workload through `KRUN_INIT`. The helper mounts the `-v` virtio-fs tags (read-only through `krun_add_virtiofs3` when `:ro` is given), reads argv, env and workdir as JSON from a virtio-fs tag, changes to the workdir (creating it if missing), and calls `execve` on the command. libkrun's init still waits for the command and reports its exit code. The helper has no channel to the host and is gone after `exec`, so it is not a guest agent: the "no guest agent" decision of #60 stands. Decided in #65, map #56.

## Why

libkrun 1.19.8 cannot deliver the CLI contract on its own:

- `krun_start_enter` puts the exec argv and env on the kernel command line. `collapse_str_array` wraps each item in `"` with no escaping, and the exec path and workdir are not quoted at all. An argument containing `"`, or a workdir containing a space, does not reach the guest intact.
- The guest init mounts no virtio-fs tag except the root, so `-v HOST:GUEST` needs something in the guest to call `mount`.

## Considered options

- **A shell wrapper** (`sh -c 'mount …; exec "$@"'`). Rejected because it needs `sh` and `mount` in every image, and distroless images have neither.
- **`/.krun_config.json`** written into the root. Rejected because it carries argv but not mounts, and writing it into a cached root that runs share races between runs.
- **Forking libkrun's `init.c`.** Rejected because it means maintaining a fork of libkrun.
- **No `-v` in the first ship.** Rejected because mounting a host directory is the main reason an agent runs pyro-local.

## Consequences

- The helper is embedded in pyro-local and copied into each boot root, so image preparation never modifies an image (#62, ADR 0012). The helper must be built for the guest architecture.
- Argv, env and workdir reach the guest exactly as given, without the kernel command-line size limit.
- The exit code still travels through libkrun's init, which reports it only for a virtio-fs root. pyro-local exits 125 and never reports 0 when no code arrives.
