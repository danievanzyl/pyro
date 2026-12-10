"""Error types for the Pyro SDK."""

from __future__ import annotations

from enum import Enum
from typing import Any


class NextAction(str, Enum):
    """Closed-set recovery hint shipped on Workspace + attach errors.

    See ADR-0009. New server values surface as ``UNKNOWN`` so older clients
    don't crash on a forward-compat addition.
    """

    CREATE_NEW_WORKSPACE = "create_new_workspace"
    REQUEST_REPAIR = "request_repair"
    DETACH_OTHER_SANDBOX = "detach_other_sandbox"
    WAIT = "wait"
    FIX_INPUT = "fix_input"
    UNKNOWN = "unknown"

    @classmethod
    def parse(cls, raw: str | None) -> "NextAction":
        if raw is None:
            return cls.UNKNOWN
        try:
            return cls(raw)
        except ValueError:
            return cls.UNKNOWN


class PyroError(Exception):
    """Base error for all Pyro SDK errors."""

    def __init__(self, message: str, status_code: int | None = None):
        super().__init__(message)
        self.status_code = status_code


class AuthError(PyroError):
    """Raised on 401 — invalid or missing API key."""

    def __init__(self, message: str = "Invalid or missing API key"):
        super().__init__(message, status_code=401)


class QuotaError(PyroError):
    """Raised on 429 — rate limit or max sandboxes exceeded."""

    def __init__(self, message: str = "Quota exceeded"):
        super().__init__(message, status_code=429)


class SandboxNotFoundError(PyroError):
    """Raised on 404 — sandbox expired or invalid ID."""

    def __init__(self, sandbox_id: str):
        super().__init__(f"Sandbox not found: {sandbox_id}", status_code=404)
        self.sandbox_id = sandbox_id


class SandboxTimeoutError(PyroError):
    """Raised when waiting for a sandbox times out."""

    def __init__(self, message: str = "Sandbox operation timed out"):
        super().__init__(message)


class ExecError(PyroError):
    """Raised when a command exits with non-zero status."""

    def __init__(self, exit_code: int, stdout: str, stderr: str):
        super().__init__(f"Command exited with code {exit_code}")
        self.exit_code = exit_code
        self.stdout = stdout
        self.stderr = stderr


class ServerError(PyroError):
    """Raised on 500 — unexpected server error."""

    def __init__(self, message: str = "Internal server error"):
        super().__init__(message, status_code=500)


class ImageError(PyroError):
    """Base error for image-management failures."""


class ImageNotFoundError(ImageError):
    """Raised when GET /images/{name} returns 404."""

    def __init__(self, name: str):
        super().__init__(f"image not found: {name}", status_code=404)
        self.image_name = name


class ImageRegistrationError(ImageError):
    """Raised when a pull terminates in `failed` state."""

    def __init__(self, name: str, message: str):
        super().__init__(f"image {name!r} registration failed: {message}")
        self.image_name = name
        self.server_message = message


class ImageConflictError(ImageError):
    """Raised when an existing image's source disagrees with the requested source.

    `ensure()` raises this rather than silently re-pulling. Pass `force=True`
    to `create()` to replace.
    """

    def __init__(
        self, name: str, existing_source: str, requested_source: str
    ):
        super().__init__(
            f"image {name!r} already registered with source "
            f"{existing_source!r}; requested {requested_source!r}",
            status_code=409,
        )
        self.image_name = name
        self.existing_source = existing_source
        self.requested_source = requested_source


class WorkspaceError(PyroError):
    """Base for Workspace + sandbox-attach errors.

    Carries the structured ADR-0009 envelope. Subclasses are selected
    primarily by ``next_action``, secondarily by HTTP status. Unknown
    ``next_action`` values fall back to the base class with
    ``next_action == NextAction.UNKNOWN``.
    """

    def __init__(
        self,
        message: str,
        *,
        next_action: NextAction = NextAction.UNKNOWN,
        terminal: bool = False,
        status_code: int | None = None,
        details: dict[str, Any] | None = None,
    ):
        super().__init__(message, status_code=status_code)
        self.next_action = next_action
        self.terminal = terminal
        self.details = details or {}


class WorkspaceNotFoundError(WorkspaceError):
    """404 — workspace doesn't exist (typically TTL-reaped, terminal)."""


class WorkspaceConflictError(WorkspaceError):
    """409/400/4xx transient conflict — caller can retry after acting."""


class WorkspaceNeedsRepairError(WorkspaceError):
    """Attach against a workspace in ``needs_repair`` — repair not yet tried."""


class WorkspaceUnrecoverableError(WorkspaceError):
    """Terminal failure — repair already failed; create a new workspace."""


class WorkspaceQuotaError(WorkspaceError):
    """429 — per-key Workspace count or allocated-bytes quota exceeded."""


def _classify_workspace_error(
    status: int,
    message: str,
    next_action: NextAction,
    terminal: bool,
    details: dict[str, Any] | None,
) -> WorkspaceError:
    """Pick the right subclass given (status, next_action, terminal).

    Order matters: 404 is always NotFound; 429 is always Quota; the
    request_repair hint always means NeedsRepair (regardless of status);
    terminal flag picks Unrecoverable next; the remaining transient
    actions collapse to Conflict; everything else falls back to the
    base WorkspaceError.
    """
    kwargs: dict[str, Any] = dict(
        next_action=next_action,
        terminal=terminal,
        status_code=status,
        details=details,
    )
    if next_action == NextAction.UNKNOWN:
        return WorkspaceError(message, **kwargs)
    if status == 404:
        return WorkspaceNotFoundError(message, **kwargs)
    if status == 429:
        return WorkspaceQuotaError(message, **kwargs)
    if next_action == NextAction.REQUEST_REPAIR:
        return WorkspaceNeedsRepairError(message, **kwargs)
    if terminal:
        return WorkspaceUnrecoverableError(message, **kwargs)
    if next_action in (
        NextAction.DETACH_OTHER_SANDBOX,
        NextAction.WAIT,
        NextAction.FIX_INPUT,
        NextAction.CREATE_NEW_WORKSPACE,
    ):
        return WorkspaceConflictError(message, **kwargs)
    return WorkspaceError(message, **kwargs)


class ImageTooLargeError(ImageError):
    """Raised on 413 — pull would exceed the server's disk cap."""

    def __init__(self, name: str, limit_mb: int, estimated_mb: int):
        super().__init__(
            f"image {name!r} too large: "
            f"~{estimated_mb} MB exceeds limit {limit_mb} MB",
            status_code=413,
        )
        self.image_name = name
        self.limit_mb = limit_mb
        self.estimated_mb = estimated_mb
