package scheduledtasks

import (
	"encoding/json"
	"fmt"

	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core/conductor"
)

// FrozenSend is the send-bundle a scheduled task replays at every firing —
// the user's SendMessage arguments frozen at task-creation time. It lives
// in the scheduled_tasks.params blob (opaque at the store level; this
// package owns the shape). Task modes that never made sense for a
// background firing (goal, E2S, review) are frozen as their zero values: a
// scheduled send is always a plain task send.
type FrozenSend struct {
	ActiveSkills     []string               `json:"active_skills,omitempty"`
	ActiveAgents     []string               `json:"active_agents,omitempty"`
	ActiveMCPServers []string               `json:"active_mcp_servers,omitempty"`
	ModelOverride    string                 `json:"model_override,omitempty"`
	ReasoningEffort  string                 `json:"reasoning_effort,omitempty"`
	Workspace        *FrozenWorkspace       `json:"workspace,omitempty"`
	WorkDirs         []FrozenWorkDir        `json:"workdirs,omitempty"`
	Attachments      []conductor.Attachment `json:"attachments,omitempty"`
	Images           []session.ImageSeed    `json:"images,omitempty"`
}

// FrozenWorkspace is the send-time workspace choice (ADR-091) as frozen at
// task creation. The dispatcher threads it ONLY into the first binding of
// the session a firing spawns; a reused dedicated session is already bound
// and never re-threads it.
type FrozenWorkspace struct {
	Branch       string `json:"branch"`
	CreateBranch bool   `json:"create_branch"`
	StartPoint   string `json:"start_point"`
}

// FrozenWorkDir is one session-scoped auxiliary working directory frozen
// with the send (inserted into the target session before dispatch).
type FrozenWorkDir struct {
	Path        string `json:"path"`
	Description string `json:"description"`
}

// ParseFrozenSend decodes the params blob; an empty blob decodes to the
// zero value — a bare message with no frozen extras.
func ParseFrozenSend(blob json.RawMessage) (FrozenSend, error) {
	if len(blob) == 0 || string(blob) == "null" {
		return FrozenSend{}, nil
	}
	var send FrozenSend
	if err := json.Unmarshal(blob, &send); err != nil {
		return FrozenSend{}, fmt.Errorf("decode frozen send: %w", err)
	}
	return send, nil
}
