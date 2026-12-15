package core

import (
	"context"

	"github.com/v0lka/c0wrk/core/conductor"
)

// persistTaskAgentMentions records the subagents the task's latest request
// /-mentioned, replacing any earlier set, so Resume can re-apply the
// "Requested Subagents" directive (specs/domains/orchestration/delegation.md).
// Fail-soft: the directive is advisory state, so a storage error is logged and
// the request proceeds; only a later resume loses the mention.
func (o *Orchestrator) persistTaskAgentMentions(ctx context.Context, bb conductor.Blackboard, names []string) {
	taskID := persistentTaskID(bb)
	if o.taskStore == nil || taskID == "" {
		return
	}
	if err := o.taskStore.PersistAgentMentions(ctx, taskID, names); err != nil {
		o.logWarn("failed to persist requested subagents; a resume will not re-request them", "task_id", taskID, "error", err)
	}
}

// loadTaskAgentMentions returns the task's persisted requested subagents; nil
// without a store, without a persistent task id, or on a storage error.
func (o *Orchestrator) loadTaskAgentMentions(ctx context.Context, bb conductor.Blackboard) []string {
	taskID := persistentTaskID(bb)
	if o.taskStore == nil || taskID == "" {
		return nil
	}
	names, err := o.taskStore.LoadAgentMentions(ctx, taskID)
	if err != nil {
		o.logWarn("failed to load requested subagents; resuming without them", "task_id", taskID, "error", err)
		return nil
	}
	return names
}

func persistentTaskID(bb conductor.Blackboard) string {
	if pbb, ok := bb.(PersistableBlackboard); ok {
		return pbb.TaskID()
	}
	return ""
}
