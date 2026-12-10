// Package api — structured error envelope for Workspace + sandbox-attach
// errors. See docs/adr/0009-machine-readable-recovery-hints-for-workspace-errors.md
// for the scope: only Workspace and attach errors carry next_action / terminal;
// the rest of the API keeps its existing {error: "…"} shape.
package api

import (
	"net/http"
)

// NextAction is the closed-set recovery hint shipped with Workspace errors.
// New values can be added; existing values must not change meaning.
type NextAction string

const (
	ActionCreateNewWorkspace NextAction = "create_new_workspace"
	ActionRequestRepair      NextAction = "request_repair"
	ActionDetachOtherSandbox NextAction = "detach_other_sandbox"
	ActionWait               NextAction = "wait"
	ActionFixInput           NextAction = "fix_input"
	ActionUnknown            NextAction = "unknown"
)

// WorkspaceErrorEnvelope is the JSON body for Workspace + attach 4xx responses.
type WorkspaceErrorEnvelope struct {
	Error WorkspaceErrorBody `json:"error"`
}

// WorkspaceErrorBody carries the human message and the agent-affordance fields.
type WorkspaceErrorBody struct {
	Message    string         `json:"message"`
	NextAction NextAction     `json:"next_action"`
	Terminal   bool           `json:"terminal"`
	Details    map[string]any `json:"details,omitempty"`
}

// writeWorkspaceError emits the structured envelope.
func writeWorkspaceError(w http.ResponseWriter, status int, msg string, action NextAction, terminal bool, details map[string]any) {
	writeJSON(w, status, WorkspaceErrorEnvelope{
		Error: WorkspaceErrorBody{
			Message:    msg,
			NextAction: action,
			Terminal:   terminal,
			Details:    details,
		},
	})
}
