"""Workspaces surface for the Pyro SDK.

A Workspace is a durable ext4 data disk mounted at ``/workspace`` inside
a Sandbox. Files written under ``/workspace`` survive across Sandbox
lifetimes; the rest of the FS is always pristine from the image. See
the PRD (issue #5) and ADR-0001 for the two-disk architecture.

Errors carry the ADR-0002 envelope (``next_action`` + ``terminal``).
The SDK surfaces them as typed subclasses of :class:`WorkspaceError`.
"""

from __future__ import annotations

from typing import TYPE_CHECKING, Any

import httpx

from pyro_sdk.errors import (
    NextAction,
    PyroError,
    WorkspaceError,
    _classify_workspace_error,
)
from pyro_sdk.models import WorkspaceInfo

if TYPE_CHECKING:
    from pyro_sdk.client import Pyro


class _WorkspacesNamespace:
    """Namespace for Workspace operations: ``pyro.workspaces.create()`` etc."""

    def __init__(self, client: Pyro):
        self._client = client

    async def create(
        self,
        *,
        name: str,
        virtual_size_bytes: int | None = None,
        ttl_seconds: int | None = None,
    ) -> WorkspaceInfo:
        body: dict[str, Any] = {"name": name}
        if virtual_size_bytes is not None:
            body["virtual_size_bytes"] = virtual_size_bytes
        if ttl_seconds is not None:
            body["ttl_seconds"] = ttl_seconds
        data = await _workspace_request(
            self._client, "POST", "/workspaces", json=body
        )
        return WorkspaceInfo.from_dict(data)

    async def get(self, name_or_id: str) -> WorkspaceInfo:
        data = await _workspace_request(
            self._client, "GET", f"/workspaces/{name_or_id}"
        )
        return WorkspaceInfo.from_dict(data)

    async def list(
        self, *, status: str | None = None
    ) -> list[WorkspaceInfo]:
        params = {"status": status} if status else None
        data = await _workspace_request(
            self._client, "GET", "/workspaces", params=params
        )
        return [WorkspaceInfo.from_dict(item) for item in (data or [])]

    async def delete(self, name_or_id: str) -> None:
        await _workspace_request(
            self._client, "DELETE", f"/workspaces/{name_or_id}"
        )

    async def rename(self, name_or_id: str, new_name: str) -> WorkspaceInfo:
        return await self._patch(name_or_id, {"name": new_name})

    async def update_ttl(
        self, name_or_id: str, ttl_seconds: int
    ) -> WorkspaceInfo:
        return await self._patch(name_or_id, {"ttl_seconds": ttl_seconds})

    async def request_repair(self, name_or_id: str) -> WorkspaceInfo:
        return await self._patch(name_or_id, {"request_repair": True})

    async def _patch(
        self, name_or_id: str, body: dict[str, Any]
    ) -> WorkspaceInfo:
        data = await _workspace_request(
            self._client, "PATCH", f"/workspaces/{name_or_id}", json=body
        )
        return WorkspaceInfo.from_dict(data)


async def _workspace_request(
    client: Pyro,
    method: str,
    path: str,
    *,
    json: dict[str, Any] | None = None,
    params: dict[str, Any] | None = None,
) -> Any:
    """HTTP call that translates the ADR-0002 envelope to typed errors.

    The shared ``Pyro._request`` raises ``SandboxNotFoundError`` on 404
    and lacks the next_action/terminal semantics, so Workspace endpoints
    bypass it and decode the envelope directly.
    """
    url = f"{client._base_url}/api{path}"
    resp = await client._http.request(
        method, url, headers=client._headers(), json=json, params=params
    )
    if resp.is_success:
        if resp.status_code == 204:
            return None
        return resp.json()
    raise _envelope_to_error(resp)


def _envelope_to_error(resp: httpx.Response) -> Exception:
    """Decode the ADR-0002 error envelope into a typed exception.

    Falls back to a plain :class:`PyroError` if the body doesn't carry
    the envelope (e.g. 5xx with a string body).
    """
    try:
        body = resp.json()
    except Exception:
        return PyroError(resp.text or "request failed", status_code=resp.status_code)

    err = body.get("error") if isinstance(body, dict) else None
    if not isinstance(err, dict):
        msg = err if isinstance(err, str) else (resp.text or "request failed")
        return PyroError(msg, status_code=resp.status_code)

    message = err.get("message", "")
    next_action = NextAction.parse(err.get("next_action"))
    terminal = bool(err.get("terminal", False))
    details = err.get("details") if isinstance(err.get("details"), dict) else None

    return _classify_workspace_error(
        status=resp.status_code,
        message=message or "workspace error",
        next_action=next_action,
        terminal=terminal,
        details=details,
    )


# Exposed for use by client.sandbox.create — the sandbox attach path
# can return a Workspace error envelope and must route through the same
# classifier so callers get matching typed exceptions.
def workspace_error_from_response(resp: httpx.Response) -> Exception:
    return _envelope_to_error(resp)


__all__ = [
    "WorkspaceError",
    "WorkspaceInfo",
    "_WorkspacesNamespace",
    "workspace_error_from_response",
]
