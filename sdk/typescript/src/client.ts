import {
  AuthError,
  PyroError,
  QuotaError,
  SandboxNotFoundError,
  ServerError,
  workspaceErrorFromResponse,
} from "./errors.js";
import {
  ImagesNamespace,
  imageGetRequest,
  imagePostRequest,
  sseImageEventsImpl,
} from "./images.js";
import type { ImageEvent } from "./images.js";
import { Sandbox, parseSandboxInfo } from "./sandbox.js";
import type {
  CreateSandboxOptions,
  ImageInfo,
  PyroConfig,
} from "./types.js";
import { WorkspacesNamespace } from "./workspaces.js";

class SandboxNamespace {
  private client: Pyro;
  constructor(client: Pyro) {
    this.client = client;
  }

  /** Create a new sandbox. */
  async create(options?: CreateSandboxOptions): Promise<Sandbox> {
    const body: Record<string, unknown> = {
      ttl: options?.timeout ?? 3600,
      image: options?.image ?? "default",
    };
    if (options?.vcpu && options.vcpu > 0) body.vcpu = options.vcpu;
    if (options?.memMib && options.memMib > 0) body.mem_mib = options.memMib;
    if (options?.scratchSizeMib && options.scratchSizeMib > 0) body.scratch_size_mib = options.scratchSizeMib;
    if (options?.workspace !== undefined) body.workspace = options.workspace;

    // Workspace-attach errors carry the ADR-0002 envelope; route them through
    // the workspace classifier so callers can catch typed exceptions. Calls
    // without a workspace= keep the original error path (no behavior change
    // for existing users).
    const hasWorkspace = options?.workspace !== undefined;
    const data = await this.client.requestSandboxCreate(body, hasWorkspace);
    return new Sandbox(this.client, parseSandboxInfo(data));
  }

  /** List all active sandboxes. */
  async list(): Promise<Sandbox[]> {
    const data = await this.client.request<Record<string, unknown>[]>(
      "GET",
      "/sandboxes",
    );
    return data.map(
      (sb) => new Sandbox(this.client, parseSandboxInfo(sb)),
    );
  }

  /** Get a sandbox by ID. */
  async get(sandboxId: string): Promise<Sandbox> {
    const data = await this.client.request<Record<string, unknown>>(
      "GET",
      `/sandboxes/${sandboxId}`,
    );
    return new Sandbox(this.client, parseSandboxInfo(data));
  }
}

/**
 * Pyro SDK client.
 *
 * @example
 * ```typescript
 * import { Pyro } from '@pyrovm/sdk'
 *
 * const pyro = new Pyro({ apiKey: 'pk_...', baseUrl: 'http://localhost:8080' })
 * const sandbox = await pyro.sandbox.create({ image: 'python' })
 * const result = await sandbox.run('print("hello")')
 * console.log(result.stdout)
 * await sandbox.stop()
 * ```
 */
export class Pyro {
  readonly baseUrl: string;
  readonly sandbox: SandboxNamespace;
  readonly images: ImagesNamespace;
  readonly workspaces: WorkspacesNamespace;
  private apiKey: string;
  private timeout: number;

  constructor(config?: PyroConfig) {
    this.apiKey =
      config?.apiKey ?? process.env.PYRO_API_KEY ?? "";
    this.baseUrl = (
      config?.baseUrl ??
      process.env.PYRO_BASE_URL ??
      "http://localhost:8080"
    ).replace(/\/+$/, "");
    this.timeout = config?.timeout ?? 30_000;
    this.sandbox = new SandboxNamespace(this);
    this.images = new ImagesNamespace(this);
    this.workspaces = new WorkspacesNamespace(this);
  }

  /** @internal */
  headers(): Record<string, string> {
    return {
      Authorization: `Bearer ${this.apiKey}`,
      "Content-Type": "application/json",
    };
  }

  /** @internal — exposed for SSE which can't set Authorization header. */
  get apiKeyForSse(): string {
    return this.apiKey;
  }

  /** @internal */
  async request<T = unknown>(
    method: string,
    path: string,
    body?: unknown,
  ): Promise<T> {
    const url = `${this.baseUrl}/api${path}`;
    const init: RequestInit = {
      method,
      headers: this.headers(),
      signal: AbortSignal.timeout(this.timeout),
    };
    if (body !== undefined) {
      init.body = JSON.stringify(body);
    }

    const resp = await fetch(url, init);
    this.checkResponse(resp);
    if (resp.status === 204) return undefined as T;
    return resp.json() as Promise<T>;
  }

  /** @internal — POST /sandboxes with optional workspace-aware error routing.
   *
   * When `routeWorkspaceErrors` is true (i.e. caller passed `workspace=`),
   * 4xx responses are decoded via the ADR-0002 envelope and surface as
   * typed `WorkspaceError` subclasses. Otherwise the shared mapping is used.
   */
  async requestSandboxCreate(
    body: Record<string, unknown>,
    routeWorkspaceErrors: boolean,
  ): Promise<Record<string, unknown>> {
    const url = `${this.baseUrl}/api/sandboxes`;
    const resp = await fetch(url, {
      method: "POST",
      headers: this.headers(),
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(this.timeout),
    });
    if (!resp.ok) {
      if (routeWorkspaceErrors) {
        throw await workspaceErrorFromResponse(resp);
      }
      this.checkResponse(resp);
    }
    return resp.json() as Promise<Record<string, unknown>>;
  }

  /** @internal */
  checkResponse(resp: Response): void {
    if (resp.ok) return;

    const status = resp.status;
    // We can't await resp.json() here synchronously, so use statusText
    const message = resp.statusText || `HTTP ${status}`;

    if (status === 401) throw new AuthError(message);
    if (status === 404) throw new SandboxNotFoundError(message);
    if (status === 429) throw new QuotaError(message);
    if (status >= 500) throw new ServerError(message);
    throw new PyroError(message, status);
  }

  /** @internal — overridable for tests. */
  imageGet(name: string): Promise<ImageInfo> {
    return imageGetRequest(this, name);
  }

  /** @internal — overridable for tests. */
  imagePost(body: Record<string, unknown>): Promise<Record<string, unknown>> {
    return imagePostRequest(this, body);
  }

  /** @internal — overridable for tests; default streams SSE from /events. */
  sseImageEvents(name: string, timeoutMs?: number): AsyncIterable<ImageEvent> {
    return sseImageEventsImpl(this, name, timeoutMs);
  }

  /** Check server health. */
  async health(): Promise<Record<string, unknown>> {
    const resp = await fetch(`${this.baseUrl}/api/health`);
    return resp.json() as Promise<Record<string, unknown>>;
  }
}
