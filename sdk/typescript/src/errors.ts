/** Base error for all Pyro SDK errors. */
export class PyroError extends Error {
  statusCode?: number;
  constructor(message: string, statusCode?: number) {
    super(message);
    this.name = "PyroError";
    this.statusCode = statusCode;
  }
}

/** Raised on 401 — invalid or missing API key. */
export class AuthError extends PyroError {
  constructor(message = "Invalid or missing API key") {
    super(message, 401);
    this.name = "AuthError";
  }
}

/** Raised on 429 — rate limit or max sandboxes exceeded. */
export class QuotaError extends PyroError {
  constructor(message = "Quota exceeded") {
    super(message, 429);
    this.name = "QuotaError";
  }
}

/** Raised on 404 — sandbox expired or invalid ID. */
export class SandboxNotFoundError extends PyroError {
  sandboxId: string;
  constructor(sandboxId: string) {
    super(`Sandbox not found: ${sandboxId}`, 404);
    this.name = "SandboxNotFoundError";
    this.sandboxId = sandboxId;
  }
}

/** Raised when waiting for a sandbox times out. */
export class SandboxTimeoutError extends PyroError {
  constructor(message = "Sandbox operation timed out") {
    super(message);
    this.name = "SandboxTimeoutError";
  }
}

/** Raised when a command exits with non-zero status. */
export class ExecError extends PyroError {
  exitCode: number;
  stdout: string;
  stderr: string;
  constructor(exitCode: number, stdout: string, stderr: string) {
    super(`Command exited with code ${exitCode}`);
    this.name = "ExecError";
    this.exitCode = exitCode;
    this.stdout = stdout;
    this.stderr = stderr;
  }
}

/** Raised on 500 — unexpected server error. */
export class ServerError extends PyroError {
  constructor(message = "Internal server error") {
    super(message, 500);
    this.name = "ServerError";
  }
}

/** Raised when an image operation times out. */
export class TimeoutError extends PyroError {
  constructor(message = "operation timed out") {
    super(message);
    this.name = "TimeoutError";
  }
}

/** Base error for image-management failures. */
export class ImageError extends PyroError {
  constructor(message: string, statusCode?: number) {
    super(message, statusCode);
    this.name = "ImageError";
  }
}

/** Raised when GET /images/{name} returns 404. */
export class ImageNotFoundError extends ImageError {
  imageName: string;
  constructor(name: string) {
    super(`image not found: ${name}`, 404);
    this.name = "ImageNotFoundError";
    this.imageName = name;
  }
}

/** Raised when a pull terminates in `failed` state. */
export class ImageRegistrationError extends ImageError {
  imageName: string;
  serverMessage: string;
  constructor(name: string, message: string) {
    super(`image '${name}' registration failed: ${message}`);
    this.name = "ImageRegistrationError";
    this.imageName = name;
    this.serverMessage = message;
  }
}

/** Raised when an existing image's source disagrees with the requested source.
 *
 * `ensure()` raises this rather than silently re-pulling. Pass `force: true`
 * to `create()` to replace.
 */
export class ImageConflictError extends ImageError {
  imageName: string;
  existingSource: string;
  requestedSource: string;
  constructor(name: string, existingSource: string, requestedSource: string) {
    super(
      `image '${name}' already registered with source '${existingSource}'; requested '${requestedSource}'`,
      409,
    );
    this.name = "ImageConflictError";
    this.imageName = name;
    this.existingSource = existingSource;
    this.requestedSource = requestedSource;
  }
}

// ---------------------------------------------------------------------------
// Workspaces (ADR-0002 error envelope)
// ---------------------------------------------------------------------------

/** Closed-set recovery hint shipped on Workspace + attach errors.
 *
 * New server values surface as `"unknown"` so older clients don't crash on
 * a forward-compat addition. Exposed as both a string-literal union (for
 * `--strict` typing) and a const-object companion (for runtime enumeration).
 */
export const NextAction = {
  CreateNewWorkspace: "create_new_workspace",
  RequestRepair: "request_repair",
  DetachOtherSandbox: "detach_other_sandbox",
  Wait: "wait",
  FixInput: "fix_input",
  Unknown: "unknown",
} as const;
export type NextAction = (typeof NextAction)[keyof typeof NextAction];

const KNOWN_NEXT_ACTIONS: ReadonlySet<string> = new Set(Object.values(NextAction));

/** Parse a raw `next_action` from the server. Unknown values collapse to `"unknown"`. */
export function parseNextAction(raw: unknown): NextAction {
  if (typeof raw !== "string") return NextAction.Unknown;
  return (KNOWN_NEXT_ACTIONS.has(raw) ? raw : NextAction.Unknown) as NextAction;
}

/** Base error for Workspace + sandbox-attach failures.
 *
 * Carries the structured ADR-0002 envelope. Subclasses are selected
 * primarily by `nextAction`, secondarily by HTTP status. Unknown
 * `nextAction` values fall back to the base class with
 * `nextAction === NextAction.Unknown`.
 */
export class WorkspaceError extends PyroError {
  nextAction: NextAction;
  terminal: boolean;
  details: Record<string, unknown>;
  constructor(
    message: string,
    opts: {
      nextAction?: NextAction;
      terminal?: boolean;
      statusCode?: number;
      details?: Record<string, unknown>;
    } = {},
  ) {
    super(message, opts.statusCode);
    this.name = "WorkspaceError";
    this.nextAction = opts.nextAction ?? NextAction.Unknown;
    this.terminal = opts.terminal ?? false;
    this.details = opts.details ?? {};
  }
}

/** 404 — workspace doesn't exist (typically TTL-reaped, terminal). */
export class WorkspaceNotFoundError extends WorkspaceError {
  constructor(
    message: string,
    opts: ConstructorParameters<typeof WorkspaceError>[1] = {},
  ) {
    super(message, opts);
    this.name = "WorkspaceNotFoundError";
  }
}

/** 409/400/4xx transient conflict — caller can retry after acting. */
export class WorkspaceConflictError extends WorkspaceError {
  constructor(
    message: string,
    opts: ConstructorParameters<typeof WorkspaceError>[1] = {},
  ) {
    super(message, opts);
    this.name = "WorkspaceConflictError";
  }
}

/** Attach against a workspace in `needs_repair` — repair not yet tried. */
export class WorkspaceNeedsRepairError extends WorkspaceError {
  constructor(
    message: string,
    opts: ConstructorParameters<typeof WorkspaceError>[1] = {},
  ) {
    super(message, opts);
    this.name = "WorkspaceNeedsRepairError";
  }
}

/** Terminal failure — repair already failed; create a new workspace. */
export class WorkspaceUnrecoverableError extends WorkspaceError {
  constructor(
    message: string,
    opts: ConstructorParameters<typeof WorkspaceError>[1] = {},
  ) {
    super(message, opts);
    this.name = "WorkspaceUnrecoverableError";
  }
}

/** 429 — per-key Workspace count or allocated-bytes quota exceeded. */
export class WorkspaceQuotaError extends WorkspaceError {
  constructor(
    message: string,
    opts: ConstructorParameters<typeof WorkspaceError>[1] = {},
  ) {
    super(message, opts);
    this.name = "WorkspaceQuotaError";
  }
}

/** Pick the right subclass given (status, nextAction, terminal).
 *
 * Order matters: unknown `nextAction` always falls back to base
 * `WorkspaceError`; 404 → NotFound; 429 → Quota; `request_repair` hint →
 * NeedsRepair; `terminal=true` → Unrecoverable; remaining transient
 * actions collapse to Conflict; everything else falls back to the base.
 */
export function classifyWorkspaceError(args: {
  status: number;
  message: string;
  nextAction: NextAction;
  terminal: boolean;
  details: Record<string, unknown>;
}): WorkspaceError {
  const { status, message, nextAction, terminal, details } = args;
  const opts = { nextAction, terminal, statusCode: status, details };
  if (nextAction === NextAction.Unknown) {
    return new WorkspaceError(message, opts);
  }
  if (status === 404) return new WorkspaceNotFoundError(message, opts);
  if (status === 429) return new WorkspaceQuotaError(message, opts);
  if (nextAction === NextAction.RequestRepair) {
    return new WorkspaceNeedsRepairError(message, opts);
  }
  if (terminal) return new WorkspaceUnrecoverableError(message, opts);
  if (
    nextAction === NextAction.DetachOtherSandbox ||
    nextAction === NextAction.Wait ||
    nextAction === NextAction.FixInput ||
    nextAction === NextAction.CreateNewWorkspace
  ) {
    return new WorkspaceConflictError(message, opts);
  }
  return new WorkspaceError(message, opts);
}

/** Decode an HTTP error response into a typed WorkspaceError.
 *
 * Falls back to a plain `PyroError` if the body doesn't carry the
 * ADR-0002 envelope (e.g. 5xx with a string body).
 */
export async function workspaceErrorFromResponse(resp: Response): Promise<Error> {
  let body: unknown = null;
  try {
    body = await resp.json();
  } catch {
    return new PyroError(resp.statusText || `HTTP ${resp.status}`, resp.status);
  }
  const errField =
    body && typeof body === "object" ? (body as Record<string, unknown>).error : undefined;
  if (!errField || typeof errField !== "object") {
    const msg =
      typeof errField === "string"
        ? errField
        : resp.statusText || `HTTP ${resp.status}`;
    return new PyroError(msg, resp.status);
  }
  const env = errField as Record<string, unknown>;
  const message = (env.message as string | undefined) || "workspace error";
  const nextAction = parseNextAction(env.next_action);
  const terminal = Boolean(env.terminal);
  const detailsRaw = env.details;
  const details =
    detailsRaw && typeof detailsRaw === "object"
      ? (detailsRaw as Record<string, unknown>)
      : {};
  return classifyWorkspaceError({
    status: resp.status,
    message,
    nextAction,
    terminal,
    details,
  });
}

/** Raised on 413 — pull would exceed the server's disk cap. */
export class ImageTooLargeError extends ImageError {
  imageName: string;
  limitMb: number;
  estimatedMb: number;
  constructor(name: string, limitMb: number, estimatedMb: number) {
    super(
      `image '${name}' too large: ~${estimatedMb} MB exceeds limit ${limitMb} MB`,
      413,
    );
    this.name = "ImageTooLargeError";
    this.imageName = name;
    this.limitMb = limitMb;
    this.estimatedMb = estimatedMb;
  }
}
