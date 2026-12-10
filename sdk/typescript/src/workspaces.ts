/** Workspaces surface for the Pyro SDK.
 *
 * A Workspace is a durable ext4 data disk mounted at `/workspace` inside
 * a Sandbox. Files written under `/workspace` survive across Sandbox
 * lifetimes; the rest of the FS is always pristine from the image.
 * See the PRD (issue #5) and ADR-0008 for the two-disk architecture.
 *
 * Errors carry the ADR-0009 envelope (`next_action` + `terminal`).
 * The SDK surfaces them as typed subclasses of `WorkspaceError`.
 */
import type { Pyro } from "./client.js";
import { workspaceErrorFromResponse } from "./errors.js";
import type {
  CreateWorkspaceOptions,
  ListWorkspacesOptions,
  Workspace,
} from "./types.js";

/** Namespace for Workspace operations: `pyro.workspaces.create()` etc. */
export class WorkspacesNamespace {
  private client: Pyro;

  constructor(client: Pyro) {
    this.client = client;
  }

  /** Create a new Workspace. */
  async create(opts: CreateWorkspaceOptions): Promise<Workspace> {
    const body: Record<string, unknown> = { name: opts.name };
    if (opts.virtualSizeBytes !== undefined) {
      body.virtual_size_bytes = opts.virtualSizeBytes;
    }
    if (opts.ttlSeconds !== undefined) {
      body.ttl_seconds = opts.ttlSeconds;
    }
    const data = await workspaceRequest(this.client, "POST", "/workspaces", { body });
    return parseWorkspace(data as Record<string, unknown>);
  }

  /** Fetch a Workspace by name or ID. */
  async get(nameOrId: string): Promise<Workspace> {
    const data = await workspaceRequest(
      this.client,
      "GET",
      `/workspaces/${encodeURIComponent(nameOrId)}`,
    );
    return parseWorkspace(data as Record<string, unknown>);
  }

  /** List Workspaces. Optionally filter by status. */
  async list(opts: ListWorkspacesOptions = {}): Promise<Workspace[]> {
    let path = "/workspaces";
    if (opts.status) {
      path += `?status=${encodeURIComponent(opts.status)}`;
    }
    const data = await workspaceRequest(this.client, "GET", path);
    const arr = Array.isArray(data) ? (data as Record<string, unknown>[]) : [];
    return arr.map(parseWorkspace);
  }

  /** Delete a Workspace. Throws WorkspaceConflictError if still attached. */
  async delete(nameOrId: string): Promise<void> {
    await workspaceRequest(
      this.client,
      "DELETE",
      `/workspaces/${encodeURIComponent(nameOrId)}`,
    );
  }

  /** Rename a Workspace (`PATCH {name}`). */
  async rename(nameOrId: string, newName: string): Promise<Workspace> {
    return this.patch(nameOrId, { name: newName });
  }

  /** Update a Workspace's idle TTL (`PATCH {ttl_seconds}`). */
  async updateTtl(nameOrId: string, ttlSeconds: number): Promise<Workspace> {
    return this.patch(nameOrId, { ttl_seconds: ttlSeconds });
  }

  /** Request a repair pass on a `needs_repair` Workspace
   * (`PATCH {request_repair: true}`). */
  async requestRepair(nameOrId: string): Promise<Workspace> {
    return this.patch(nameOrId, { request_repair: true });
  }

  private async patch(
    nameOrId: string,
    body: Record<string, unknown>,
  ): Promise<Workspace> {
    const data = await workspaceRequest(
      this.client,
      "PATCH",
      `/workspaces/${encodeURIComponent(nameOrId)}`,
      { body },
    );
    return parseWorkspace(data as Record<string, unknown>);
  }
}

/** HTTP call that translates the ADR-0009 envelope to typed errors.
 *
 * The shared `Pyro.request` raises `SandboxNotFoundError` on 404 and lacks
 * the next_action/terminal semantics, so Workspace endpoints bypass it and
 * decode the envelope directly.
 */
export async function workspaceRequest(
  client: Pyro,
  method: string,
  path: string,
  opts: { body?: unknown } = {},
): Promise<unknown> {
  const url = `${client.baseUrl}/api${path}`;
  const init: RequestInit = {
    method,
    headers: client.headers(),
  };
  if (opts.body !== undefined) {
    init.body = JSON.stringify(opts.body);
  }
  const resp = await fetch(url, init);
  if (!resp.ok) {
    throw await workspaceErrorFromResponse(resp);
  }
  if (resp.status === 204) return undefined;
  return resp.json();
}

/** Parse server JSON (snake_case) into camelCase `Workspace`. */
export function parseWorkspace(data: Record<string, unknown>): Workspace {
  return {
    id: (data.id as string) ?? "",
    name: (data.name as string) ?? "",
    status: (data.status as string) ?? "",
    virtualSizeBytes: (data.virtual_size_bytes as number) ?? 0,
    allocatedBytes: (data.allocated_bytes as number) ?? 0,
    ttlSeconds: (data.ttl_seconds as number) ?? 0,
    apiKeyId: (data.api_key_id as string) ?? "",
    attachedSandboxId: (data.attached_sandbox_id as string) ?? "",
    repairReason: (data.repair_reason as string) ?? "",
    createdAt: (data.created_at as string) ?? "",
    lastDetachedAt: (data.last_detached_at as string) ?? "",
    lastCleanDetach: Boolean(data.last_clean_detach),
  };
}
