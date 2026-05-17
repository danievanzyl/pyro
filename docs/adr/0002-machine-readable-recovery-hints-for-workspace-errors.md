# Machine-readable recovery hints for Workspace errors

Workspace-related 4xx responses (and `POST /sandboxes` attach errors) carry two structured fields beyond the standard HTTP status + message: a closed-enum `next_action` (`create_new_workspace` | `request_repair` | `detach_other_sandbox` | `wait` | `fix_input` | `unknown`) and a boolean `terminal` indicating whether the referenced Workspace is recoverable.

## Why

Pyro's primary client is AI agents, which can't reliably parse prose error messages — they'll hallucinate the intended remediation. Without structured signals, an agent encountering a transient state (`needs_repair` that could be recovered with a `PATCH`) will either give up too easily (discard the Workspace) or retry forever. Both are bad.

We considered three levels of investment:

- **(I) Documented status codes only.** Each SDK maps codes to actions in its own way; drift inevitable.
- **(II) `next_action` + `terminal` on the small set of relevant errors.** What we picked.
- **(III) Standardize a full error envelope across the entire API.** Right end state, much larger PR, would couple this feature to an API-wide refactor.

We picked **(II)** because it's the smallest change that solves the agent-affordance problem, scoped to where it matters (Workspace state + attach conflicts). The full-envelope refactor of (III) can happen later without breaking this contract — `next_action` and `terminal` just become fields on the new envelope.

## Consequences

- The `next_action` enum is a **closed set**, versioned with the API. New values can only be added; existing values can't change meaning. Agents and SDKs `switch` over it safely; `unknown` is the explicit fallback.
- Python and TypeScript SDKs surface `next_action` and `terminal` as typed fields on the raised exception. Adding new enum values is a minor SDK release; removing them is a breaking change.
- The "should I abandon this Workspace?" decision becomes algorithmic for clients: `terminal=true` → discard handle + recreate; `terminal=false` → take `next_action` and retry.
- TTL-reaped Workspaces return `404` (not `410`), but the `next_action: create_new_workspace, terminal: true` fields carry the "this is gone for good" meaning. Trading semantic precision for SDK consistency.
- Errors outside the Workspace surface (auth, image errors, generic 5xx) don't get the new fields in v1. A future API-wide error envelope can extend them — see [[ADR superseding when we do the full envelope]].
