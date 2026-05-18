# @pyrovm/sdk

TypeScript SDK for [Pyro](https://github.com/danievanzyl/pyro) — the open-source sandbox platform for AI agents.

## Install

```bash
npm install @pyrovm/sdk
```

## Quickstart

```typescript
import { Pyro } from '@pyrovm/sdk'

const pyro = new Pyro({ apiKey: 'pk_...', baseUrl: 'http://localhost:8080' })

const sandbox = await pyro.sandbox.create({ image: 'python', timeout: 300 })
const result = await sandbox.run('print("Hello from Pyro!")')
console.log(result.stdout) // "Hello from Pyro!\n"
await sandbox.stop()
```

## Configuration

| Env var | Description |
|---------|-------------|
| `PYRO_API_KEY` | API key (or pass `apiKey` to constructor) |
| `PYRO_BASE_URL` | Server URL (default: `http://localhost:8080`) |

## API

### `new Pyro(config?)`

Create a client. Config fields: `apiKey`, `baseUrl`, `timeout` (ms, default 30000).

### `pyro.sandbox.create(options?)`

Create a sandbox. Options: `image`, `timeout` (seconds), `vcpu`, `memMib`. Returns `Sandbox`.

### `pyro.sandbox.list()`

List active sandboxes. Returns `Sandbox[]`.

### `pyro.sandbox.get(id)`

Get a sandbox by ID. Returns `Sandbox`.

### `sandbox.exec(command, options?)`

Execute a command. Returns `ExecResult { exitCode, stdout, stderr }`.

### `sandbox.run(code, language?)`

Run code. Auto-detects language from image name.

### `sandbox.writeFile(path, content)`

Write a string or `Uint8Array` into the sandbox.

### `sandbox.readFile(path)`

Read a file from the sandbox. Returns `Uint8Array`.

### `sandbox.stop()`

Destroy the sandbox.

### `pyro.images.ensure(options)`

Idempotently register an image. Attaches to in-flight pulls; returns existing
on a ready match; throws `ImageConflictError` on source mismatch; never silently
forces. Options: `name`, `source` (or `dockerfile`), `timeout` (ms).

```typescript
const info = await pyro.images.ensure({ name: 'py312', source: 'python:3.12' })
console.log(info.status) // "ready"
// Second call short-circuits — no pull.
await pyro.images.ensure({ name: 'py312', source: 'python:3.12' })
```

### `pyro.images.create(options)`

Start a registration without blocking. Returns a `PullOperation`. Maps server
errors to `ImageConflictError` (409) and `ImageTooLargeError` (413).

```typescript
const op = await pyro.images.create({ name: 'py312', source: 'python:3.12' })
const info = await op.wait(180_000) // ms timeout
```

### `pyro.images.createAndWait(options)`

Convenience wrapper: `create` + `wait`. Throws `ImageRegistrationError` on
failure, `TimeoutError` on deadline.

### `pyro.images.get(name)`

Fetch current `ImageInfo`. Throws `ImageNotFoundError` on 404.

### `pyro.health()`

Check server health. Returns `{ status, active_sandboxes }`.

## Workspaces

A **Workspace** is a durable ext4 data disk mounted at `/workspace` inside a
Sandbox. Files written under `/workspace` survive across Sandbox lifetimes;
the rest of the filesystem is always pristine from the image. Use Workspaces
for caches (`pip`, `npm`, `~/.cache`), checkouts, datasets, or scratch state
that should outlive a single Sandbox.

```typescript
import { Pyro, WorkspaceNeedsRepairError, WorkspaceConflictError } from '@pyrovm/sdk'

const pyro = new Pyro({ apiKey: 'pk_...' })

// One-time setup — idempotent on the server (409 on duplicate name).
const ws = await pyro.workspaces.create({
  name: 'agent-state',
  virtualSizeBytes: 10 * 1024 ** 3, // 10 GiB sparse
  ttlSeconds: 7 * 24 * 3600,         // reaped after a week idle
})

// Attach on Sandbox creation. The Sandbox's exec CWD defaults to /workspace.
const sb = await pyro.sandbox.create({ image: 'python', workspace: 'agent-state' })
await sb.exec(['pip', 'install', '--cache-dir', '/workspace/.pip-cache', 'numpy'])
await sb.stop()

// Re-attach later; the cache is still there.
const sb2 = await pyro.sandbox.create({ image: 'python', workspace: 'agent-state' })
const r = await sb2.exec(['ls', '/workspace/.pip-cache'])
console.log(r.stdout)
await sb2.stop()
```

### Typed errors

All Workspace + sandbox-attach errors carry the ADR-0002 envelope: a
`nextAction` recovery hint and a `terminal` flag. Match by subclass to
recover algorithmically.

| Subclass | When | `nextAction` |
|---|---|---|
| `WorkspaceNotFoundError` | 404 — Workspace doesn't exist (TTL-reaped) | `create_new_workspace` (terminal) |
| `WorkspaceConflictError` | 409/400 — duplicate name, attached elsewhere | `fix_input` / `detach_other_sandbox` / `wait` |
| `WorkspaceNeedsRepairError` | Attach against `needs_repair` Workspace | `request_repair` |
| `WorkspaceUnrecoverableError` | Repair already failed (terminal) | `create_new_workspace` |
| `WorkspaceQuotaError` | 429 — per-key count or bytes quota | `fix_input` |
| `WorkspaceError` (base) | Forward-compat for unknown `next_action` | `unknown` |

```typescript
try {
  await pyro.sandbox.create({ image: 'python', workspace: 'agent-state' })
} catch (e) {
  if (e instanceof WorkspaceNeedsRepairError) {
    await pyro.workspaces.requestRepair('agent-state')
    // retry after the repair PATCH; on terminal failure, you'll catch a
    // WorkspaceUnrecoverableError on the next attempt.
  } else if (e instanceof WorkspaceConflictError) {
    // Inspect e.details.holding_sandbox_id for the attached-elsewhere case.
    throw e
  } else {
    throw e
  }
}
```

### Workspace API

| Call | Purpose |
|---|---|
| `pyro.workspaces.create({ name, virtualSizeBytes?, ttlSeconds? })` | Create a Workspace. |
| `pyro.workspaces.get(nameOrId)` | Fetch one. |
| `pyro.workspaces.list({ status? })` | List, optionally filtered. |
| `pyro.workspaces.delete(nameOrId)` | Delete; rejects while attached. |
| `pyro.workspaces.rename(nameOrId, newName)` | `PATCH {name}`. |
| `pyro.workspaces.updateTtl(nameOrId, ttlSeconds)` | `PATCH {ttl_seconds}`. |
| `pyro.workspaces.requestRepair(nameOrId)` | `PATCH {request_repair: true}`. |
| `pyro.sandbox.create({ ..., workspace })` | Attach by name or UUID. |
