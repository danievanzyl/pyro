# pyrovm-sdk

Python SDK for [Pyro](https://github.com/danievanzyl/pyro) — the open-source sandbox platform for AI agents.

## Install

```bash
pip install pyrovm-sdk
```

## Quickstart

```python
import asyncio
from pyro_sdk import Pyro

async def main():
    pyro = Pyro(api_key="pk_...", base_url="http://localhost:8080")

    async with await pyro.sandbox.create(image="python") as sb:
        result = await sb.run("print('Hello from Pyro!')")
        print(result.stdout)  # "Hello from Pyro!\n"

asyncio.run(main())
```

## Configuration

| Env var | Description |
|---------|-------------|
| `PYRO_API_KEY` | API key (or pass `api_key=` to constructor) |
| `PYRO_BASE_URL` | Server URL (default: `http://localhost:8080`) |

## API

### `Pyro(api_key=, base_url=, timeout=)`
Create a client. Reads from env vars if not provided.

### `pyro.sandbox.create(image=, timeout=, vcpu=, mem_mib=)`
Create a sandbox. Returns a `Sandbox` object.

### `sandbox.run(code, language=)`
Run code. Auto-detects language from image name.

### `sandbox.exec(command, env=, workdir=, timeout=)`
Execute a command. Returns `ExecResult(exit_code, stdout, stderr)`.

### `sandbox.write_file(path, content)`
Write a file into the sandbox.

### `sandbox.read_file(path)`
Read a file from the sandbox. Returns `bytes`.

### `sandbox.stop()`
Destroy the sandbox. Called automatically when using `async with`.

## Images

Register a base image once (idempotent), then boot sandboxes from it:

```python
import asyncio
from pyro_sdk import Pyro

async def main():
    pyro = Pyro(api_key="pk_...", base_url="http://localhost:8080")

    # Idempotent: pulls if missing, attaches to in-flight pulls,
    # returns immediately if already ready.
    img = await pyro.images.ensure(name="py312", source="python:3.12")
    print(img.name, img.status, img.digest)

    async with await pyro.sandbox.create(image="py312") as sb:
        result = await sb.run("print('Hello from py312!')")
        print(result.stdout)

asyncio.run(main())
```

### `pyro.images.ensure(name=, source=, timeout=)`
Idempotent register. Same source → no-op. Different source → `ImageConflictError`.

### `pyro.images.create_and_wait(name=, source=, force=, timeout=)`
Block until the pull settles. Failures raise `ImageRegistrationError`.

### `pyro.images.create(name=, source=, force=)`
Kick off a pull, return a `PullOperation`. Use `await op.wait(timeout=...)` later.

### `pyro.images.get(name)`
Return current `ImageInfo`. 404 → `ImageNotFoundError`.

## Workspaces

A **Workspace** is a durable ext4 data disk mounted at `/workspace` inside a
Sandbox. Files written under `/workspace` survive across Sandbox lifetimes;
the rest of the FS is always pristine from the image. The default exec CWD
flips to `/workspace` when a Workspace is attached.

```python
import asyncio
from pyro_sdk import Pyro

async def main():
    pyro = Pyro(api_key="pk_...", base_url="http://localhost:8080")

    ws = await pyro.workspaces.create(name="my-agent-project")
    print(ws.id, ws.status, ws.virtual_size_bytes)

    # Attach by name. Subsequent sandboxes can re-attach and read the files.
    async with await pyro.sandbox.create(image="py312", workspace=ws.name) as sb:
        await sb.exec("pip install requests")  # lands in /workspace
        await sb.write_file("/workspace/seed.py", b"print('hi')")

asyncio.run(main())
```

Workspace errors carry an ADR-0002 envelope so agents can decide
algorithmically whether to retry, recover, or recreate:

```python
from pyro_sdk import NextAction, WorkspaceConflictError, WorkspaceNeedsRepairError

try:
    await pyro.sandbox.create(image="py312", workspace="my-agent-project")
except WorkspaceConflictError as e:
    if e.next_action is NextAction.DETACH_OTHER_SANDBOX:
        ...  # another sandbox holds the workspace — detach + retry
except WorkspaceNeedsRepairError:
    await pyro.workspaces.request_repair("my-agent-project")
```

### `pyro.workspaces.create(name=, virtual_size_bytes=, ttl_seconds=)`
Create a new workspace. Slug regex `[a-z0-9][a-z0-9-]{0,62}`.

### `pyro.workspaces.get(name_or_id)` / `pyro.workspaces.list(status=)`
Resolve by name or UUID; list scoped to the API key, optionally filtered by status.

### `pyro.workspaces.delete(name_or_id)`
Remove the workspace. Returns `409` / `WorkspaceConflictError` while attached.

### `pyro.workspaces.rename(name_or_id, new_name)` / `update_ttl(name_or_id, n)`
Mutate metadata via `PATCH`. Rename does **not** reset the idle TTL.

### `pyro.workspaces.request_repair(name_or_id)`
Opt into destructive `e2fsck -y` on a `needs_repair` workspace.

### Typed exceptions

| Exception | Typical cause |
|---|---|
| `WorkspaceNotFoundError` | 404 — unknown or TTL-reaped workspace |
| `WorkspaceConflictError` | 409 — already attached, name in use, transient |
| `WorkspaceNeedsRepairError` | Attach against `needs_repair`, repair not yet tried |
| `WorkspaceUnrecoverableError` | Repair already failed — recreate |
| `WorkspaceQuotaError` | 429 — per-key count or allocated-bytes cap hit |
| `WorkspaceError` (base) | Forward-compat — `next_action == NextAction.UNKNOWN` |
