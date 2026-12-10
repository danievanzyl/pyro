"""Unit tests for the Workspaces surface — fake server via respx.

Mirrors the ADR-0009 error envelope: 4xx Workspace + sandbox-attach errors
ship `{error: {message, next_action, terminal, details?}}`. The SDK must
map server responses to typed exceptions whose `next_action` is a
`NextAction` enum and whose `terminal` is a bool.
"""

from __future__ import annotations

import json

import pytest
import respx
from httpx import Response

from pyro_sdk import (
    NextAction,
    Pyro,
    WorkspaceConflictError,
    WorkspaceError,
    WorkspaceInfo,
    WorkspaceNeedsRepairError,
    WorkspaceNotFoundError,
    WorkspaceQuotaError,
    WorkspaceUnrecoverableError,
)


BASE = "http://test.invalid"


def _client() -> Pyro:
    return Pyro(api_key="pk_test", base_url=BASE)


def _ws_payload(**overrides) -> dict:
    base = {
        "id": "ws-abc",
        "api_key_id": "ak-1",
        "name": "demo",
        "status": "ready",
        "virtual_size_bytes": 10737418240,
        "ttl_seconds": 604800,
        "created_at": "2026-05-18T00:00:00Z",
        "last_clean_detach": True,
    }
    base.update(overrides)
    return base


def _err(message: str, next_action: str, terminal: bool, details: dict | None = None) -> dict:
    body: dict = {"error": {"message": message, "next_action": next_action, "terminal": terminal}}
    if details:
        body["error"]["details"] = details
    return body


# ---------------------------------------------------------------------------
# create
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
@respx.mock
async def test_create_returns_workspace():
    respx.post(f"{BASE}/api/workspaces").mock(
        return_value=Response(201, json=_ws_payload())
    )
    pyro = _client()
    ws = await pyro.workspaces.create(name="demo")
    assert isinstance(ws, WorkspaceInfo)
    assert ws.id == "ws-abc"
    assert ws.name == "demo"
    assert ws.status == "ready"
    assert ws.virtual_size_bytes == 10737418240
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_create_name_conflict_raises_conflict():
    respx.post(f"{BASE}/api/workspaces").mock(
        return_value=Response(
            409,
            json=_err("workspace name already in use", "fix_input", False),
        )
    )
    pyro = _client()
    with pytest.raises(WorkspaceConflictError) as exc:
        await pyro.workspaces.create(name="demo")
    assert exc.value.next_action == NextAction.FIX_INPUT
    assert exc.value.terminal is False
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_create_invalid_name_raises_conflict_fix_input():
    respx.post(f"{BASE}/api/workspaces").mock(
        return_value=Response(
            400, json=_err("invalid name", "fix_input", False)
        )
    )
    pyro = _client()
    with pytest.raises(WorkspaceConflictError) as exc:
        await pyro.workspaces.create(name="FOO")
    assert exc.value.next_action == NextAction.FIX_INPUT
    await pyro.close()


# ---------------------------------------------------------------------------
# get
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
@respx.mock
async def test_get_returns_workspace():
    respx.get(f"{BASE}/api/workspaces/demo").mock(
        return_value=Response(200, json=_ws_payload())
    )
    pyro = _client()
    ws = await pyro.workspaces.get("demo")
    assert ws.name == "demo"
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_get_missing_raises_not_found_terminal():
    respx.get(f"{BASE}/api/workspaces/missing").mock(
        return_value=Response(
            404,
            json=_err("workspace not found", "create_new_workspace", True),
        )
    )
    pyro = _client()
    with pytest.raises(WorkspaceNotFoundError) as exc:
        await pyro.workspaces.get("missing")
    assert exc.value.next_action == NextAction.CREATE_NEW_WORKSPACE
    assert exc.value.terminal is True
    await pyro.close()


# ---------------------------------------------------------------------------
# list
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
@respx.mock
async def test_list_returns_all_workspaces():
    respx.get(f"{BASE}/api/workspaces").mock(
        return_value=Response(
            200,
            json=[_ws_payload(), _ws_payload(name="other", id="ws-2")],
        )
    )
    pyro = _client()
    items = await pyro.workspaces.list()
    assert len(items) == 2
    assert {w.name for w in items} == {"demo", "other"}
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_list_with_status_filter_passes_query():
    route = respx.get(f"{BASE}/api/workspaces", params={"status": "ready"}).mock(
        return_value=Response(200, json=[_ws_payload()])
    )
    pyro = _client()
    items = await pyro.workspaces.list(status="ready")
    assert route.called
    assert len(items) == 1
    await pyro.close()


# ---------------------------------------------------------------------------
# delete
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
@respx.mock
async def test_delete_returns_none():
    respx.delete(f"{BASE}/api/workspaces/demo").mock(
        return_value=Response(204)
    )
    pyro = _client()
    result = await pyro.workspaces.delete("demo")
    assert result is None
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_delete_while_attached_raises_conflict_detach_other():
    respx.delete(f"{BASE}/api/workspaces/demo").mock(
        return_value=Response(
            409,
            json=_err(
                "workspace currently attached",
                "detach_other_sandbox",
                False,
                {"holding_sandbox_id": "sb-7"},
            ),
        )
    )
    pyro = _client()
    with pytest.raises(WorkspaceConflictError) as exc:
        await pyro.workspaces.delete("demo")
    assert exc.value.next_action == NextAction.DETACH_OTHER_SANDBOX
    assert exc.value.details.get("holding_sandbox_id") == "sb-7"
    await pyro.close()


# ---------------------------------------------------------------------------
# rename / update_ttl / request_repair (PATCH variants)
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
@respx.mock
async def test_rename_sends_patch_with_name():
    route = respx.patch(f"{BASE}/api/workspaces/demo").mock(
        return_value=Response(200, json=_ws_payload(name="renamed"))
    )
    pyro = _client()
    ws = await pyro.workspaces.rename("demo", "renamed")
    assert route.called
    assert json.loads(route.calls.last.request.read()) == {"name": "renamed"}
    assert ws.name == "renamed"
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_update_ttl_sends_patch_with_ttl():
    route = respx.patch(f"{BASE}/api/workspaces/demo").mock(
        return_value=Response(200, json=_ws_payload(ttl_seconds=7200))
    )
    pyro = _client()
    ws = await pyro.workspaces.update_ttl("demo", 7200)
    assert route.called
    assert json.loads(route.calls.last.request.read()) == {"ttl_seconds": 7200}
    assert ws.ttl_seconds == 7200
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_request_repair_sends_patch_with_flag():
    route = respx.patch(f"{BASE}/api/workspaces/demo").mock(
        return_value=Response(200, json=_ws_payload(status="ready"))
    )
    pyro = _client()
    ws = await pyro.workspaces.request_repair("demo")
    assert route.called
    assert json.loads(route.calls.last.request.read()) == {"request_repair": True}
    assert ws.status == "ready"
    await pyro.close()


# ---------------------------------------------------------------------------
# Sandbox attach errors carry the envelope too.
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
@respx.mock
async def test_sandbox_create_forwards_workspace_field():
    route = respx.post(f"{BASE}/api/sandboxes").mock(
        return_value=Response(
            201,
            json={
                "id": "sb-1",
                "image": "default",
                "state": "running",
                "pid": 1234,
                "vsock_cid": 3,
                "created_at": "2026-05-18T00:00:00Z",
                "expires_at": "2026-05-18T01:00:00Z",
            },
        )
    )
    pyro = _client()
    sb = await pyro.sandbox.create(image="default", workspace="demo")
    assert route.called
    body = json.loads(route.calls.last.request.read())
    assert body.get("workspace") == "demo"
    assert sb.info.id == "sb-1"
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_sandbox_create_attach_conflict_raises_workspace_conflict():
    respx.post(f"{BASE}/api/sandboxes").mock(
        return_value=Response(
            409,
            json=_err(
                "workspace already attached to another sandbox",
                "detach_other_sandbox",
                False,
                {"holding_sandbox_id": "sb-other"},
            ),
        )
    )
    pyro = _client()
    with pytest.raises(WorkspaceConflictError) as exc:
        await pyro.sandbox.create(image="default", workspace="demo")
    assert exc.value.next_action == NextAction.DETACH_OTHER_SANDBOX
    assert exc.value.terminal is False
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_sandbox_create_needs_repair_raises():
    respx.post(f"{BASE}/api/sandboxes").mock(
        return_value=Response(
            409,
            json=_err("workspace needs repair", "request_repair", False),
        )
    )
    pyro = _client()
    with pytest.raises(WorkspaceNeedsRepairError) as exc:
        await pyro.sandbox.create(image="default", workspace="demo")
    assert exc.value.next_action == NextAction.REQUEST_REPAIR
    assert exc.value.terminal is False
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_sandbox_create_unrecoverable_terminal_raises():
    respx.post(f"{BASE}/api/sandboxes").mock(
        return_value=Response(
            409,
            json=_err(
                "workspace cannot be repaired",
                "create_new_workspace",
                True,
            ),
        )
    )
    pyro = _client()
    with pytest.raises(WorkspaceUnrecoverableError) as exc:
        await pyro.sandbox.create(image="default", workspace="demo")
    assert exc.value.terminal is True
    assert exc.value.next_action == NextAction.CREATE_NEW_WORKSPACE
    await pyro.close()


@pytest.mark.asyncio
@respx.mock
async def test_quota_exhaustion_raises_quota_error():
    respx.post(f"{BASE}/api/workspaces").mock(
        return_value=Response(
            429,
            json=_err("quota exceeded", "fix_input", False),
        )
    )
    pyro = _client()
    with pytest.raises(WorkspaceQuotaError) as exc:
        await pyro.workspaces.create(name="extra")
    assert exc.value.next_action == NextAction.FIX_INPUT
    await pyro.close()


# ---------------------------------------------------------------------------
# Forward-compat: unknown next_action surfaces as base WorkspaceError /
# NextAction.UNKNOWN so a new server value doesn't crash older clients.
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
@respx.mock
async def test_unknown_next_action_falls_back_to_base_error():
    respx.post(f"{BASE}/api/workspaces").mock(
        return_value=Response(
            418,
            json=_err("something new", "warp_drive", False),
        )
    )
    pyro = _client()
    with pytest.raises(WorkspaceError) as exc:
        await pyro.workspaces.create(name="demo")
    # Specifically NOT one of the typed subclasses.
    assert type(exc.value) is WorkspaceError
    assert exc.value.next_action == NextAction.UNKNOWN
    await pyro.close()
