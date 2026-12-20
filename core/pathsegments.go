package core

// SkillsRelativePath is the project-relative path to the project-local agent
// skills directory, shared across layers. See specs/decisions/021-subagents.md.
const SkillsRelativePath = ".agents/skills"

// AgentsRelativePath is the project-relative Subagent Profiles directory
// (AGENT.md files), mirroring SkillsRelativePath. See specs/decisions/021-subagents.md.
const AgentsRelativePath = ".agents/agents"

// WorktreesRelativePath is the repo-relative legacy session-worktree container
// (<repo>/.worktrees/<name>, ADR-080), shared across layers. See specs/domains/session-worktrees.md.
const WorktreesRelativePath = ".worktrees"

// ProjectWorktreesSegment is the directory name of the project-scoped managed
// worktree container (<base>/<projectID>/worktrees/<name>) — deliberately
// distinct from the legacy checkout-local ".worktrees": the project-id segment
// anchors ownership of a DURABLE recorded path independently of the mutable
// repository marker file. See specs/domains/session-worktrees.md.
const ProjectWorktreesSegment = "worktrees"

// GitSafeHooksRelativePath is the agent-dir-relative empty directory every git
// invocation points at via "-c core.hooksPath=<dir>" (internal/sysproc.GitCmd),
// so repository hooks never execute; internal/sysproc keeps a test-pinned
// duplicate (import cycle). See specs/decisions/033-git-subprocess-hardening.md.
const GitSafeHooksRelativePath = "git/safe-hooks"
