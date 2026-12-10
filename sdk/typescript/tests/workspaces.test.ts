/**
 * Unit tests for the Workspaces surface — fake server via vitest `fetch` mock.
 *
 * Mirrors the ADR-0009 error envelope: 4xx Workspace + sandbox-attach errors
 * ship `{error: {message, next_action, terminal, details?}}`. The SDK must
 * map server responses to typed exceptions whose `nextAction` is a
 * `NextAction` string union and whose `terminal` is a boolean.
 */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Pyro } from "../src/client.js";
import {
  NextAction,
  WorkspaceConflictError,
  WorkspaceError,
  WorkspaceNeedsRepairError,
  WorkspaceNotFoundError,
  WorkspaceQuotaError,
  WorkspaceUnrecoverableError,
} from "../src/errors.js";
import type { Workspace } from "../src/types.js";

let fetchMock: ReturnType<typeof vi.fn>;

beforeEach(() => {
  fetchMock = vi.fn();
  globalThis.fetch = fetchMock as unknown as typeof fetch;
});

afterEach(() => {
  vi.restoreAllMocks();
});

function mkResponse(status: number, body?: unknown): Response {
  // 204 and 1xx must have null body per the Fetch spec.
  if (body === undefined || status === 204) {
    return new Response(null, { status });
  }
  return new Response(JSON.stringify(body), { status });
}

function newClient(): Pyro {
  return new Pyro({
    apiKey: "pk_test",
    baseUrl: "http://test",
    timeout: 5000,
  });
}

function wsPayload(overrides: Partial<Record<string, unknown>> = {}): Record<string, unknown> {
  return {
    id: "ws-abc",
    api_key_id: "ak-1",
    name: "demo",
    status: "ready",
    virtual_size_bytes: 10737418240,
    ttl_seconds: 604800,
    created_at: "2026-05-18T00:00:00Z",
    last_clean_detach: true,
    ...overrides,
  };
}

function errPayload(
  message: string,
  nextAction: string,
  terminal: boolean,
  details?: Record<string, unknown>,
): Record<string, unknown> {
  const inner: Record<string, unknown> = {
    message,
    next_action: nextAction,
    terminal,
  };
  if (details !== undefined) inner.details = details;
  return { error: inner };
}

function lastRequestBody(): Record<string, unknown> {
  const [, init] = fetchMock.mock.calls[fetchMock.mock.calls.length - 1];
  const body = (init as RequestInit | undefined)?.body;
  if (typeof body !== "string") return {};
  return JSON.parse(body) as Record<string, unknown>;
}

function lastRequestUrl(): string {
  const [url] = fetchMock.mock.calls[fetchMock.mock.calls.length - 1];
  return String(url);
}

function lastRequestMethod(): string {
  const [, init] = fetchMock.mock.calls[fetchMock.mock.calls.length - 1];
  return (init as RequestInit | undefined)?.method ?? "GET";
}

// ---------------------------------------------------------------------------
// create
// ---------------------------------------------------------------------------

describe("workspaces.create", () => {
  it("returns Workspace on 201", async () => {
    fetchMock.mockResolvedValueOnce(mkResponse(201, wsPayload()));
    const ws: Workspace = await newClient().workspaces.create({ name: "demo" });
    expect(ws.id).toBe("ws-abc");
    expect(ws.name).toBe("demo");
    expect(ws.status).toBe("ready");
    expect(ws.virtualSizeBytes).toBe(10737418240);
    expect(ws.ttlSeconds).toBe(604800);
  });

  it("forwards optional fields to the request body", async () => {
    fetchMock.mockResolvedValueOnce(mkResponse(201, wsPayload()));
    await newClient().workspaces.create({
      name: "demo",
      virtualSizeBytes: 1024,
      ttlSeconds: 3600,
    });
    const body = lastRequestBody();
    expect(body.name).toBe("demo");
    expect(body.virtual_size_bytes).toBe(1024);
    expect(body.ttl_seconds).toBe(3600);
  });

  it("name conflict (409) raises WorkspaceConflictError with fix_input", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(409, errPayload("workspace name already in use", "fix_input", false)),
    );
    await expect(newClient().workspaces.create({ name: "demo" })).rejects.toMatchObject({
      name: "WorkspaceConflictError",
      nextAction: NextAction.FixInput,
      terminal: false,
    });
  });

  it("invalid name (400) raises WorkspaceConflictError with fix_input", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(400, errPayload("invalid name", "fix_input", false)),
    );
    await expect(newClient().workspaces.create({ name: "FOO" })).rejects.toBeInstanceOf(
      WorkspaceConflictError,
    );
  });
});

// ---------------------------------------------------------------------------
// get
// ---------------------------------------------------------------------------

describe("workspaces.get", () => {
  it("returns Workspace on 200", async () => {
    fetchMock.mockResolvedValueOnce(mkResponse(200, wsPayload()));
    const ws = await newClient().workspaces.get("demo");
    expect(ws.name).toBe("demo");
  });

  it("404 raises WorkspaceNotFoundError with terminal=true", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(404, errPayload("workspace not found", "create_new_workspace", true)),
    );
    const err = await newClient()
      .workspaces.get("missing")
      .catch((e) => e);
    expect(err).toBeInstanceOf(WorkspaceNotFoundError);
    expect((err as WorkspaceNotFoundError).nextAction).toBe(NextAction.CreateNewWorkspace);
    expect((err as WorkspaceNotFoundError).terminal).toBe(true);
  });
});

// ---------------------------------------------------------------------------
// list
// ---------------------------------------------------------------------------

describe("workspaces.list", () => {
  it("returns all workspaces", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(200, [wsPayload(), wsPayload({ id: "ws-2", name: "other" })]),
    );
    const items = await newClient().workspaces.list();
    expect(items.length).toBe(2);
    expect(new Set(items.map((w) => w.name))).toEqual(new Set(["demo", "other"]));
  });

  it("status filter appends query param", async () => {
    fetchMock.mockResolvedValueOnce(mkResponse(200, [wsPayload()]));
    await newClient().workspaces.list({ status: "ready" });
    expect(lastRequestUrl()).toContain("status=ready");
  });
});

// ---------------------------------------------------------------------------
// delete
// ---------------------------------------------------------------------------

describe("workspaces.delete", () => {
  it("returns void on 204", async () => {
    fetchMock.mockResolvedValueOnce(mkResponse(204));
    await expect(newClient().workspaces.delete("demo")).resolves.toBeUndefined();
  });

  it("409 with detach_other_sandbox raises WorkspaceConflictError", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(
        409,
        errPayload(
          "workspace currently attached",
          "detach_other_sandbox",
          false,
          { holding_sandbox_id: "sb-7" },
        ),
      ),
    );
    const err = await newClient()
      .workspaces.delete("demo")
      .catch((e) => e);
    expect(err).toBeInstanceOf(WorkspaceConflictError);
    expect((err as WorkspaceConflictError).nextAction).toBe(NextAction.DetachOtherSandbox);
    expect((err as WorkspaceConflictError).details?.holding_sandbox_id).toBe("sb-7");
  });
});

// ---------------------------------------------------------------------------
// rename / updateTtl / requestRepair (PATCH)
// ---------------------------------------------------------------------------

describe("workspaces PATCH variants", () => {
  it("rename sends PATCH with {name: ...}", async () => {
    fetchMock.mockResolvedValueOnce(mkResponse(200, wsPayload({ name: "renamed" })));
    const ws = await newClient().workspaces.rename("demo", "renamed");
    expect(lastRequestMethod()).toBe("PATCH");
    expect(lastRequestBody()).toEqual({ name: "renamed" });
    expect(ws.name).toBe("renamed");
  });

  it("updateTtl sends PATCH with {ttl_seconds}", async () => {
    fetchMock.mockResolvedValueOnce(mkResponse(200, wsPayload({ ttl_seconds: 7200 })));
    const ws = await newClient().workspaces.updateTtl("demo", 7200);
    expect(lastRequestMethod()).toBe("PATCH");
    expect(lastRequestBody()).toEqual({ ttl_seconds: 7200 });
    expect(ws.ttlSeconds).toBe(7200);
  });

  it("requestRepair sends PATCH with {request_repair: true}", async () => {
    fetchMock.mockResolvedValueOnce(mkResponse(200, wsPayload({ status: "ready" })));
    const ws = await newClient().workspaces.requestRepair("demo");
    expect(lastRequestMethod()).toBe("PATCH");
    expect(lastRequestBody()).toEqual({ request_repair: true });
    expect(ws.status).toBe("ready");
  });
});

// ---------------------------------------------------------------------------
// Sandbox attach: envelope errors must classify through the same path.
// ---------------------------------------------------------------------------

describe("sandbox.create with workspace=", () => {
  it("forwards workspace field on the JSON body", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(201, {
        id: "sb-1",
        image: "default",
        state: "running",
        pid: 1234,
        vsock_cid: 3,
        created_at: "2026-05-18T00:00:00Z",
        expires_at: "2026-05-18T01:00:00Z",
      }),
    );
    const sb = await newClient().sandbox.create({ image: "default", workspace: "demo" });
    const body = lastRequestBody();
    expect(body.workspace).toBe("demo");
    expect(sb.id).toBe("sb-1");
  });

  it("attach conflict (409) raises WorkspaceConflictError with detach_other_sandbox", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(
        409,
        errPayload(
          "workspace already attached to another sandbox",
          "detach_other_sandbox",
          false,
          { holding_sandbox_id: "sb-other" },
        ),
      ),
    );
    const err = await newClient()
      .sandbox.create({ image: "default", workspace: "demo" })
      .catch((e) => e);
    expect(err).toBeInstanceOf(WorkspaceConflictError);
    expect((err as WorkspaceConflictError).nextAction).toBe(NextAction.DetachOtherSandbox);
    expect((err as WorkspaceConflictError).terminal).toBe(false);
  });

  it("needs_repair attach raises WorkspaceNeedsRepairError", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(409, errPayload("workspace needs repair", "request_repair", false)),
    );
    const err = await newClient()
      .sandbox.create({ image: "default", workspace: "demo" })
      .catch((e) => e);
    expect(err).toBeInstanceOf(WorkspaceNeedsRepairError);
    expect((err as WorkspaceNeedsRepairError).terminal).toBe(false);
  });

  it("unrecoverable attach (terminal=true) raises WorkspaceUnrecoverableError", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(
        409,
        errPayload("workspace cannot be repaired", "create_new_workspace", true),
      ),
    );
    const err = await newClient()
      .sandbox.create({ image: "default", workspace: "demo" })
      .catch((e) => e);
    expect(err).toBeInstanceOf(WorkspaceUnrecoverableError);
    expect((err as WorkspaceUnrecoverableError).terminal).toBe(true);
    expect((err as WorkspaceUnrecoverableError).nextAction).toBe(NextAction.CreateNewWorkspace);
  });

  it("without workspace= keeps original error path (no WorkspaceError leakage)", async () => {
    fetchMock.mockResolvedValueOnce(mkResponse(404, { error: "no such sandbox" }));
    const err = await newClient()
      .sandbox.create({ image: "default" })
      .catch((e) => e);
    // Should NOT be a WorkspaceError when no workspace was requested.
    expect(err).not.toBeInstanceOf(WorkspaceError);
  });
});

// ---------------------------------------------------------------------------
// Quota
// ---------------------------------------------------------------------------

describe("quota", () => {
  it("workspaces.create 429 raises WorkspaceQuotaError", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(429, errPayload("quota exceeded", "fix_input", false)),
    );
    const err = await newClient()
      .workspaces.create({ name: "extra" })
      .catch((e) => e);
    expect(err).toBeInstanceOf(WorkspaceQuotaError);
    expect((err as WorkspaceQuotaError).nextAction).toBe(NextAction.FixInput);
  });
});

// ---------------------------------------------------------------------------
// Forward-compat: unknown next_action surfaces as base WorkspaceError /
// NextAction.Unknown so a new server value doesn't crash older clients.
// ---------------------------------------------------------------------------

describe("forward-compat", () => {
  it("unknown next_action falls back to base WorkspaceError", async () => {
    fetchMock.mockResolvedValueOnce(
      mkResponse(418, errPayload("something new", "warp_drive", false)),
    );
    const err = await newClient()
      .workspaces.create({ name: "demo" })
      .catch((e) => e);
    expect(err).toBeInstanceOf(WorkspaceError);
    // Specifically NOT one of the typed subclasses.
    expect(err).not.toBeInstanceOf(WorkspaceConflictError);
    expect(err).not.toBeInstanceOf(WorkspaceNotFoundError);
    expect(err).not.toBeInstanceOf(WorkspaceNeedsRepairError);
    expect(err).not.toBeInstanceOf(WorkspaceUnrecoverableError);
    expect((err as WorkspaceError).nextAction).toBe(NextAction.Unknown);
  });
});
